package runtime

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

func TestConfigSchemaAcceptsRuntimeDefaultSentinels(t *testing.T) {
	document := map[string]any{
		"rtsp":    map[string]any{"rtp_port_range": []any{}},
		"webrtc":  map[string]any{"udp_port_range": []any{}},
		"gb28181": map[string]any{"rtp_port_range": []any{}},
		"sip":     map[string]any{"gateway": map[string]any{"max_calls": 0}},
		"cluster": map[string]any{"health_check": map[string]any{"evict_threshold": 0}},
		"api":     map[string]any{"audit": map[string]any{"max_entries": 0}},
		"runtime": map[string]any{"http": map[string]any{"max_bytes": 0}, "consul": map[string]any{"max_bytes": 0}},
	}

	schema := loadConfigSchema(t)
	if err := validateSchemaValue(schema, schema, document, "$"); err != nil {
		t.Fatalf("schema rejected source-supported default sentinels: %v", err)
	}

	const yamlDocument = `
rtsp:
  rtp_port_range: []
webrtc:
  udp_port_range: []
gb28181:
  rtp_port_range: []
sip:
  gateway:
    max_calls: 0
cluster:
  health_check:
    evict_threshold: 0
api:
  audit:
    max_entries: 0
runtime:
  http:
    max_bytes: 0
  consul:
    max_bytes: 0
`
	if _, err := ParseDocument([]byte(yamlDocument)); err != nil {
		t.Fatalf("runtime parser rejected documented default sentinels: %v", err)
	}
}

func TestConfigSchemaRequiresPracticalLLHLSSegmentDuration(t *testing.T) {
	schema := loadConfigSchema(t)
	valid := map[string]any{
		"http_stream": map[string]any{
			"llhls": map[string]any{"segment_duration": 0.1},
		},
	}
	if err := validateSchemaValue(schema, schema, valid, "$"); err != nil {
		t.Fatalf("schema rejected LL-HLS segment_duration=0.1: %v", err)
	}
	invalid := map[string]any{
		"http_stream": map[string]any{
			"llhls": map[string]any{"segment_duration": 0.099},
		},
	}
	if err := validateSchemaValue(schema, schema, invalid, "$"); err == nil {
		t.Fatal("schema accepted LL-HLS segment_duration below 0.1")
	}
}

func TestConfigSchemaAndRuntimeRejectNegativeMetricsStreamDetailLimit(t *testing.T) {
	schema := loadConfigSchema(t)
	zero := map[string]any{"metrics": map[string]any{"stream_detail_limit": 0}}
	if err := validateSchemaValue(schema, schema, zero, "$"); err != nil {
		t.Fatalf("schema rejected metrics.stream_detail_limit=0: %v", err)
	}
	if _, err := ParseDocument([]byte("metrics:\n  stream_detail_limit: 0\n")); err != nil {
		t.Fatalf("runtime parser rejected metrics.stream_detail_limit=0: %v", err)
	}

	negative := map[string]any{"metrics": map[string]any{"stream_detail_limit": -1}}
	if err := validateSchemaValue(schema, schema, negative, "$"); err == nil {
		t.Fatal("schema accepted negative metrics.stream_detail_limit")
	}
	if _, err := ParseDocument([]byte("metrics:\n  stream_detail_limit: -1\n")); err == nil || !strings.Contains(err.Error(), "metrics.stream_detail_limit must not be negative") {
		t.Fatalf("runtime parser error = %v, want negative metrics stream detail limit rejection", err)
	}
}

func TestConfigSchemaRejectsUnboundedEnabledGOPCache(t *testing.T) {
	schema := loadConfigSchema(t)
	document := map[string]any{
		"stream": map[string]any{
			"gop_cache":              true,
			"gop_cache_num":          1,
			"gop_cache_max_frames":   0,
			"gop_cache_max_duration": "10s",
			"gop_cache_max_bytes":    0,
		},
	}
	if err := validateSchemaValue(schema, schema, document, "$"); err == nil {
		t.Fatal("schema accepted an enabled GOP cache without a hard bound")
	}
}

func TestConfigSchemaMatchesRecordMaxSizeContract(t *testing.T) {
	schema := loadConfigSchema(t)
	valid := []string{"", "   ", "0", "0B", "512KB", "1gb", "42b"}
	for _, value := range valid {
		document := map[string]any{
			"record": map[string]any{
				"segment": map[string]any{"max_size": value},
			},
		}
		if err := validateSchemaValue(schema, schema, document, "$"); err != nil {
			t.Errorf("schema rejected record.segment.max_size=%q: %v", value, err)
		}
	}

	for _, value := range []string{"K", "1K", "1M", "1G", "1TB", "1.5MB", "-1MB"} {
		document := map[string]any{
			"record": map[string]any{
				"segment": map[string]any{"max_size": value},
			},
		}
		if err := validateSchemaValue(schema, schema, document, "$"); err == nil {
			t.Errorf("schema accepted invalid record.segment.max_size=%q", value)
		}
	}
}

func TestConfigSchemaAcceptsNegativeScalarDefaultSentinels(t *testing.T) {
	schema := loadConfigSchema(t)
	document := map[string]any{
		"sip":     map[string]any{"gateway": map[string]any{"max_calls": -1}},
		"cluster": map[string]any{"health_check": map[string]any{"evict_threshold": -1}},
		"api":     map[string]any{"audit": map[string]any{"max_entries": -1}},
		"runtime": map[string]any{
			"file":   map[string]any{"max_bytes": -1},
			"http":   map[string]any{"max_bytes": -1},
			"consul": map[string]any{"max_bytes": -1},
			"redis":  map[string]any{"max_bytes": -1},
		},
	}
	if err := validateSchemaValue(schema, schema, document, "$"); err != nil {
		t.Fatalf("schema rejected source-supported negative default sentinels: %v", err)
	}

	const yamlDocument = `
sip:
  gateway:
    max_calls: -1
cluster:
  health_check:
    evict_threshold: -1
api:
  audit:
    max_entries: -1
runtime:
  file:
    max_bytes: -1
  http:
    max_bytes: -1
  consul:
    max_bytes: -1
  redis:
    max_bytes: -1
`
	cfg, err := ParseDocument([]byte(yamlDocument))
	if err != nil {
		t.Fatalf("runtime parser rejected source-supported negative default sentinels: %v", err)
	}
	if cfg.SIP.Gateway.MaxCalls != -1 || cfg.Cluster.HealthCheck.EvictThreshold != -1 ||
		cfg.API.Audit.MaxEntries != -1 || cfg.Runtime.File.MaxBytes != -1 || cfg.Runtime.HTTP.MaxBytes != -1 ||
		cfg.Runtime.Consul.MaxBytes != -1 || cfg.Runtime.Redis.MaxBytes != -1 {
		t.Fatalf("runtime parser did not preserve negative sentinels: max_calls=%d evict_threshold=%d max_entries=%d file_max_bytes=%d http_max_bytes=%d consul_max_bytes=%d redis_max_bytes=%d",
			cfg.SIP.Gateway.MaxCalls, cfg.Cluster.HealthCheck.EvictThreshold, cfg.API.Audit.MaxEntries,
			cfg.Runtime.File.MaxBytes, cfg.Runtime.HTTP.MaxBytes, cfg.Runtime.Consul.MaxBytes, cfg.Runtime.Redis.MaxBytes)
	}
}

func TestConfigSchemaRejectsRuntimeInvalidPortRanges(t *testing.T) {
	schema := loadConfigSchema(t)
	tests := []struct {
		name         string
		document     map[string]any
		yamlDocument string
	}{
		{
			name:         "rtsp range",
			document:     map[string]any{"rtsp": map[string]any{"rtp_port_range": []any{-1, 2}}},
			yamlDocument: "rtsp:\n  rtp_port_range: [-1, 2]\n",
		},
		{
			name:         "webrtc range",
			document:     map[string]any{"webrtc": map[string]any{"udp_port_range": []any{-1, 2}}},
			yamlDocument: "webrtc:\n  udp_port_range: [-1, 2]\n",
		},
		{
			name:         "gb28181 range",
			document:     map[string]any{"gb28181": map[string]any{"rtp_port_range": []any{-1, 2}}},
			yamlDocument: "gb28181:\n  rtp_port_range: [-1, 2]\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateSchemaValue(schema, schema, tt.document, "$"); err == nil {
				t.Fatal("schema accepted a runtime-invalid port range")
			}
			if _, err := ParseDocument([]byte(tt.yamlDocument)); err == nil {
				t.Fatal("runtime parser accepted a runtime-invalid port range")
			}
		})
	}
}

func TestConfigSchemaAcceptsCheckedInSample(t *testing.T) {
	schema := loadConfigSchema(t)
	data, err := os.ReadFile("../../configs/liveforge.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var yamlDocument any
	if err := yaml.Unmarshal(data, &yamlDocument); err != nil {
		t.Fatalf("parse sample YAML: %v", err)
	}
	jsonDocument, err := json.Marshal(yamlDocument)
	if err != nil {
		t.Fatalf("convert sample YAML to JSON: %v", err)
	}
	var document any
	if err := json.Unmarshal(jsonDocument, &document); err != nil {
		t.Fatalf("decode sample JSON form: %v", err)
	}
	if err := validateSchemaValue(schema, schema, document, "$"); err != nil {
		t.Fatalf("schema rejected configs/liveforge.yaml: %v", err)
	}
}

func TestConfigSchemaExposesTrustedProxyPolicy(t *testing.T) {
	schema := loadConfigSchema(t)
	document := map[string]any{
		"limits": map[string]any{
			"rate_limit": map[string]any{
				"trusted_proxies": []any{"127.0.0.1", "10.0.0.0/8"},
			},
		},
	}
	if err := validateSchemaValue(schema, schema, document, "$"); err != nil {
		t.Fatalf("schema rejected trusted proxy policy: %v", err)
	}
}

func loadConfigSchema(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile("../../docs/config/config.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("parse config schema: %v", err)
	}
	return schema
}

// validateSchemaValue executes the JSON Schema keywords used by the focused
// sentinel fixtures, including local refs and combinators.
func validateSchemaValue(root, schema map[string]any, value any, path string) error {
	if condition, ok := schema["if"].(map[string]any); ok {
		if validateSchemaValue(root, condition, value, path) == nil {
			if thenSchema, ok := schema["then"].(map[string]any); ok {
				if err := validateSchemaValue(root, thenSchema, value, path); err != nil {
					return err
				}
			}
		} else if elseSchema, ok := schema["else"].(map[string]any); ok {
			if err := validateSchemaValue(root, elseSchema, value, path); err != nil {
				return err
			}
		}
	}
	if expected, ok := schema["const"]; ok && !schemaValuesEqual(expected, value) {
		return fmt.Errorf("%s is %v, want %v", path, value, expected)
	}
	if ref, ok := schema["$ref"].(string); ok {
		resolved, err := resolveLocalSchemaRef(root, ref)
		if err != nil {
			return err
		}
		return validateSchemaValue(root, resolved, value, path)
	}
	if clauses, ok := schema["allOf"].([]any); ok {
		for _, clause := range clauses {
			if err := validateSchemaValue(root, clause.(map[string]any), value, path); err != nil {
				return err
			}
		}
	}
	if branches, ok := schema["anyOf"].([]any); ok {
		if !anySchemaBranchAccepts(root, branches, value, path) {
			return fmt.Errorf("%s does not satisfy anyOf", path)
		}
	}
	if branches, ok := schema["oneOf"].([]any); ok {
		accepted := 0
		for _, branch := range branches {
			if validateSchemaValue(root, branch.(map[string]any), value, path) == nil {
				accepted++
			}
		}
		if accepted != 1 {
			return fmt.Errorf("%s satisfies %d oneOf branches", path, accepted)
		}
	}

	if declaredType, ok := schema["type"]; ok && !matchesSchemaType(declaredType, value) {
		return fmt.Errorf("%s does not match type %v", path, declaredType)
	}

	if object, ok := value.(map[string]any); ok {
		for _, required := range stringValues(schema["required"]) {
			if _, exists := object[required]; !exists {
				return fmt.Errorf("%s.%s is required", path, required)
			}
		}
		properties, _ := schema["properties"].(map[string]any)
		for key, child := range object {
			childSchema, exists := properties[key]
			if !exists {
				if schema["additionalProperties"] == false {
					return fmt.Errorf("%s.%s is not allowed", path, key)
				}
				continue
			}
			if err := validateSchemaValue(root, childSchema.(map[string]any), child, path+"."+key); err != nil {
				return err
			}
		}
	}
	if array, ok := value.([]any); ok {
		if minimum, ok := schemaNumber(schema["minItems"]); ok && len(array) < int(minimum) {
			return fmt.Errorf("%s has %d items, minimum is %d", path, len(array), int(minimum))
		}
		if maximum, ok := schemaNumber(schema["maxItems"]); ok && len(array) > int(maximum) {
			return fmt.Errorf("%s has %d items, maximum is %d", path, len(array), int(maximum))
		}
		if itemSchema, ok := schema["items"].(map[string]any); ok {
			for i, item := range array {
				if err := validateSchemaValue(root, itemSchema, item, path+"["+strconv.Itoa(i)+"]"); err != nil {
					return err
				}
			}
		}
		if prefixItems, ok := schema["prefixItems"].([]any); ok {
			for i, itemSchema := range prefixItems {
				if i >= len(array) {
					break
				}
				if err := validateSchemaValue(root, itemSchema.(map[string]any), array[i], path+"["+strconv.Itoa(i)+"]"); err != nil {
					return err
				}
			}
			if schema["items"] == false && len(array) > len(prefixItems) {
				return fmt.Errorf("%s has items beyond prefixItems", path)
			}
		}
	}
	if text, ok := value.(string); ok {
		if minimum, ok := schemaNumber(schema["minLength"]); ok && utf8.RuneCountInString(text) < int(minimum) {
			return fmt.Errorf("%s is shorter than %d characters", path, int(minimum))
		}
		if pattern, ok := schema["pattern"].(string); ok {
			matched, err := regexp.MatchString(pattern, text)
			if err != nil {
				return fmt.Errorf("invalid schema pattern %q: %w", pattern, err)
			}
			if !matched {
				return fmt.Errorf("%s does not match %q", path, pattern)
			}
		}
	}
	if options, ok := schema["enum"].([]any); ok {
		matched := false
		for _, option := range options {
			if schemaValuesEqual(option, value) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%s is not in enum %v", path, options)
		}
	}

	if number, ok := schemaNumber(value); ok {
		if minimum, ok := schemaNumber(schema["minimum"]); ok && number < minimum {
			return fmt.Errorf("%s is %v, minimum is %v", path, number, minimum)
		}
		if maximum, ok := schemaNumber(schema["maximum"]); ok && number > maximum {
			return fmt.Errorf("%s is %v, maximum is %v", path, number, maximum)
		}
		if minimum, ok := schemaNumber(schema["exclusiveMinimum"]); ok && number <= minimum {
			return fmt.Errorf("%s is %v, exclusive minimum is %v", path, number, minimum)
		}
	}
	return nil
}

func matchesSchemaType(declared any, value any) bool {
	switch declared := declared.(type) {
	case string:
		return matchesSingleSchemaType(declared, value)
	case []any:
		for _, candidate := range declared {
			if matchesSingleSchemaType(candidate.(string), value) {
				return true
			}
		}
	}
	return false
}

func matchesSingleSchemaType(declared string, value any) bool {
	switch declared {
	case "object":
		object, ok := value.(map[string]any)
		return ok && object != nil
	case "array":
		_, ok := value.([]any)
		return ok
	case "integer":
		number, ok := schemaNumber(value)
		return ok && math.Trunc(number) == number
	case "number":
		_, ok := schemaNumber(value)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	}
	return false
}

func anySchemaBranchAccepts(root map[string]any, branches []any, value any, path string) bool {
	for _, branch := range branches {
		if validateSchemaValue(root, branch.(map[string]any), value, path) == nil {
			return true
		}
	}
	return false
}

func resolveLocalSchemaRef(root map[string]any, ref string) (map[string]any, error) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("unsupported schema reference %q", ref)
	}
	var current any = root
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		object, ok := current.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("schema reference %q crosses a non-object", ref)
		}
		current, ok = object[part]
		if !ok {
			return nil, fmt.Errorf("schema reference %q does not resolve", ref)
		}
	}
	resolved, ok := current.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("schema reference %q does not resolve to an object", ref)
	}
	return resolved, nil
}

func schemaNumber(value any) (float64, bool) {
	switch number := value.(type) {
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case float64:
		return number, true
	default:
		return 0, false
	}
}

func stringValues(value any) []string {
	values, _ := value.([]any)
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, value.(string))
	}
	return out
}

func schemaValuesEqual(left, right any) bool {
	if leftNumber, ok := schemaNumber(left); ok {
		rightNumber, rightOK := schemaNumber(right)
		return rightOK && leftNumber == rightNumber
	}
	return reflect.DeepEqual(left, right)
}

func TestConfigSchemaMatchesClusterPeersContract(t *testing.T) {
	schema := loadConfigSchema(t)
	valid := map[string]any{
		"cluster": map[string]any{"peers": map[string]any{
			"enabled": true, "node_id": "edge-1", "members": []any{"10.0.0.2:8090", "https://10.0.0.3:8443"},
			"sync_interval": "5s", "timeout": "2s", "stale_after": "15s", "event_buffer": 0, "max_event_bytes": 256,
		}},
		"quota": map[string]any{"scope": "cluster"},
	}
	if err := validateSchemaValue(schema, schema, valid, "$"); err != nil {
		t.Fatalf("schema rejected a valid cluster.peers document: %v", err)
	}
	for name, document := range map[string]map[string]any{
		"unknown scope":       {"quota": map[string]any{"scope": "global"}},
		"invalid node id":     {"cluster": map[string]any{"peers": map[string]any{"node_id": "-edge"}}},
		"event buffer high":   {"cluster": map[string]any{"peers": map[string]any{"event_buffer": 4097}}},
		"event bytes low":     {"cluster": map[string]any{"peers": map[string]any{"max_event_bytes": 255}}},
		"unknown peer field":  {"cluster": map[string]any{"peers": map[string]any{"token": "x"}}},
		"negative sync":       {"cluster": map[string]any{"peers": map[string]any{"sync_interval": "-1s"}}},
		"empty member string": {"cluster": map[string]any{"peers": map[string]any{"members": []any{""}}}},
	} {
		if err := validateSchemaValue(schema, schema, document, "$"); err == nil {
			t.Errorf("schema accepted %s", name)
		}
	}
}

func TestConfigSchemaTracingAndLogFormat(t *testing.T) {
	schema := loadConfigSchema(t)
	document := map[string]any{
		"server":  map[string]any{"log_format": "json"},
		"tracing": map[string]any{"enabled": true, "endpoint": "http://127.0.0.1:4318/v1/traces", "service_name": "edge-live", "sample_ratio": 0.25},
	}
	if err := validateSchemaValue(schema, schema, document, "$"); err != nil {
		t.Fatalf("schema rejected tracing config: %v", err)
	}
	if err := validateSchemaValue(schema, schema, map[string]any{"tracing": map[string]any{"sample_ratio": 1.5}}, "$"); err == nil {
		t.Fatal("schema accepted tracing.sample_ratio above 1")
	}
	if err := validateSchemaValue(schema, schema, map[string]any{"tracing": map[string]any{"sample_ratio": -0.1}}, "$"); err == nil {
		t.Fatal("schema accepted tracing.sample_ratio below 0")
	}
	if err := validateSchemaValue(schema, schema, map[string]any{"server": map[string]any{"log_format": "xml"}}, "$"); err == nil {
		t.Fatal("schema accepted unsupported server.log_format")
	}
	if _, err := ParseDocument([]byte("tracing:\n  enabled: true\n  sample_ratio: 0.25\nserver:\n  log_format: json\n")); err != nil {
		t.Fatalf("runtime parser rejected tracing config: %v", err)
	}
	if _, err := ParseDocument([]byte("tracing:\n  sample_ratio: 2\n")); err == nil || !strings.Contains(err.Error(), "tracing.sample_ratio") {
		t.Fatalf("runtime parser error = %v, want tracing.sample_ratio rejection", err)
	}
	if _, err := ParseDocument([]byte("server:\n  log_format: xml\n")); err == nil || !strings.Contains(err.Error(), "server.log_format") {
		t.Fatalf("runtime parser error = %v, want server.log_format rejection", err)
	}
}
