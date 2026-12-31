package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var deployCredentialEnv = map[string]string{ // #nosec G101 -- synthetic deploy fixture values, not credentials.
	"LIVEFORGE_API_TOKEN":        "lf_deploy_test_api_token_0123456789",
	"LIVEFORGE_CONSOLE_PASSWORD": "deploy-test-console-password",
	"LIVEFORGE_PUBLISH_SECRET":   "deploy-test-publish-secret-0123456789",
	"LIVEFORGE_SUBSCRIBE_SECRET": "deploy-test-subscribe-secret-0123456789",
}

func setDeployCredentialEnv(t *testing.T) {
	t.Helper()
	for key, value := range deployCredentialEnv {
		t.Setenv(key, value)
	}
}

func assertHardenedDeployConfig(t *testing.T, name string, cfg *Config, dataPrefix string) {
	t.Helper()
	if cfg.Server.Name != "liveforge" {
		t.Errorf("%s server.name = %q, want liveforge", name, cfg.Server.Name)
	}
	if !cfg.API.Enabled || cfg.API.Listen != ":8090" {
		t.Errorf("%s api = %+v, want enabled on :8090", name, cfg.API)
	}
	if cfg.API.Auth.BearerToken != deployCredentialEnv["LIVEFORGE_API_TOKEN"] {
		t.Errorf("%s api.auth.bearer_token = %q, want the expanded LIVEFORGE_API_TOKEN", name, cfg.API.Auth.BearerToken)
	}
	if cfg.API.Console.Username != "admin" || cfg.API.Console.Password != deployCredentialEnv["LIVEFORGE_CONSOLE_PASSWORD"] {
		t.Errorf("%s api.console = %+v, want admin with the expanded LIVEFORGE_CONSOLE_PASSWORD", name, cfg.API.Console)
	}
	if !cfg.Auth.Enabled || cfg.Auth.Publish.Mode != "token" || cfg.Auth.Subscribe.Mode != "token" {
		t.Errorf("%s auth = %+v, want enabled token publish and subscribe", name, cfg.Auth)
	}
	if cfg.Auth.Publish.Token.Secret != deployCredentialEnv["LIVEFORGE_PUBLISH_SECRET"] {
		t.Errorf("%s auth.publish.token.secret = %q, want the expanded LIVEFORGE_PUBLISH_SECRET", name, cfg.Auth.Publish.Token.Secret)
	}
	if cfg.Auth.Subscribe.Token.Secret != deployCredentialEnv["LIVEFORGE_SUBSCRIBE_SECRET"] {
		t.Errorf("%s auth.subscribe.token.secret = %q, want the expanded LIVEFORGE_SUBSCRIBE_SECRET", name, cfg.Auth.Subscribe.Token.Secret)
	}
	if !cfg.RTMP.Enabled || !cfg.RTSP.Enabled || !cfg.HTTP.Enabled || !cfg.WebRTC.Enabled || !cfg.SRT.Enabled {
		t.Errorf("%s core media listeners are not all enabled", name)
	}
	if !cfg.Metrics.Enabled || cfg.Metrics.Listen != ":9090" || cfg.Metrics.Path != "/metrics" {
		t.Errorf("%s metrics = %+v, want enabled on :9090 /metrics", name, cfg.Metrics)
	}
	if !strings.HasPrefix(cfg.API.Audit.Path, dataPrefix) {
		t.Errorf("%s api.audit.path = %q, want a path under %s", name, cfg.API.Audit.Path, dataPrefix)
	}
	if strings.Contains(cfg.API.Auth.BearerToken, "${") || strings.Contains(cfg.API.Console.Password, "${") {
		t.Errorf("%s credentials still contain unexpanded placeholders", name)
	}
}

func TestDeployComposeConfigLoads(t *testing.T) {
	setDeployCredentialEnv(t)
	cfg, err := Load(filepath.Join("..", "deploy", "compose", "liveforge.yaml"))
	if err != nil {
		t.Fatalf("Load deploy/compose/liveforge.yaml: %v", err)
	}
	assertHardenedDeployConfig(t, "deploy/compose", cfg, "/data")

	raw, err := os.ReadFile(filepath.Join("..", "deploy", "compose", "docker-compose.yaml"))
	if err != nil {
		t.Fatalf("read deploy/compose/docker-compose.yaml: %v", err)
	}
	var compose struct {
		Services map[string]struct {
			User        string   `yaml:"user"`
			ReadOnly    bool     `yaml:"read_only"`
			CapDrop     []string `yaml:"cap_drop"`
			SecurityOpt []string `yaml:"security_opt"`
			Healthcheck struct {
				Test []string `yaml:"test"`
			} `yaml:"healthcheck"`
			Volumes []string `yaml:"volumes"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &compose); err != nil {
		t.Fatalf("parse deploy/compose/docker-compose.yaml: %v", err)
	}
	svc, ok := compose.Services["liveforge"]
	if !ok {
		t.Fatal("deploy/compose/docker-compose.yaml has no liveforge service")
	}
	if svc.User != "10001:10001" {
		t.Errorf("compose user = %q, want 10001:10001", svc.User)
	}
	if !svc.ReadOnly {
		t.Error("compose liveforge service must set read_only: true")
	}
	if len(svc.CapDrop) != 1 || svc.CapDrop[0] != "ALL" {
		t.Errorf("compose cap_drop = %v, want [ALL]", svc.CapDrop)
	}
	if len(svc.SecurityOpt) != 1 || svc.SecurityOpt[0] != "no-new-privileges:true" {
		t.Errorf("compose security_opt = %v, want [no-new-privileges:true]", svc.SecurityOpt)
	}
	health := strings.Join(svc.Healthcheck.Test, " ")
	if !strings.Contains(health, "doctor") || !strings.Contains(health, "--skip-ports") {
		t.Errorf("compose healthcheck = %q, want liveforge doctor --skip-ports", health)
	}
	mountedConfig := false
	for _, volume := range svc.Volumes {
		if strings.Contains(volume, "/etc/liveforge/liveforge.yaml:ro") {
			mountedConfig = true
		}
	}
	if !mountedConfig {
		t.Errorf("compose volumes = %v, want a read-only /etc/liveforge/liveforge.yaml mount", svc.Volumes)
	}
}

func TestDeploySystemdConfigLoads(t *testing.T) {
	setDeployCredentialEnv(t)
	cfg, err := Load(filepath.Join("..", "deploy", "systemd", "liveforge.yaml.example"))
	if err != nil {
		t.Fatalf("Load deploy/systemd/liveforge.yaml.example: %v", err)
	}
	assertHardenedDeployConfig(t, "deploy/systemd", cfg, "/var/lib/liveforge")

	unit, err := os.ReadFile(filepath.Join("..", "deploy", "systemd", "liveforge.service"))
	if err != nil {
		t.Fatalf("read deploy/systemd/liveforge.service: %v", err)
	}
	text := string(unit)
	for _, want := range []string{
		"ExecStart=/usr/local/bin/liveforge -c /etc/liveforge/liveforge.yaml",
		"ExecReload=/bin/kill -HUP $MAINPID",
		"EnvironmentFile=-/etc/liveforge/liveforge.env",
		"User=liveforge",
		"NoNewPrivileges=true",
		"ProtectSystem=strict",
		"ProtectHome=true",
		"StateDirectory=liveforge",
		"Restart=on-failure",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("systemd unit is missing %q", want)
		}
	}
}

func TestDeployKubernetesManifestConfigLoads(t *testing.T) {
	setDeployCredentialEnv(t)
	raw, err := os.ReadFile(filepath.Join("..", "deploy", "k8s", "liveforge.yaml"))
	if err != nil {
		t.Fatalf("read deploy/k8s/liveforge.yaml: %v", err)
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(raw)))
	var kinds []string
	var configDoc string
	for {
		var doc map[string]any
		if err = decoder.Decode(&doc); err != nil {
			if err.Error() == "EOF" {
				break
			}
			t.Fatalf("parse deploy/k8s/liveforge.yaml: %v", err)
		}
		if len(doc) == 0 {
			continue
		}
		kind, _ := doc["kind"].(string)
		kinds = append(kinds, kind)
		if kind == "ConfigMap" {
			data, _ := doc["data"].(map[string]any)
			if text, ok := data["liveforge.yaml"].(string); ok {
				configDoc = text
			}
		}
	}
	for _, want := range []string{"Namespace", "Secret", "ConfigMap", "PersistentVolumeClaim", "Deployment", "ServiceAccount", "Service"} {
		found := false
		for _, kind := range kinds {
			if kind == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("deploy/k8s/liveforge.yaml has no %s document (found %v)", want, kinds)
		}
	}
	if configDoc == "" {
		t.Fatal("deploy/k8s/liveforge.yaml ConfigMap has no liveforge.yaml data")
	}
	path := filepath.Join(t.TempDir(), "liveforge.yaml")
	if err = os.WriteFile(path, []byte(configDoc), 0o600); err != nil {
		t.Fatalf("write ConfigMap config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load ConfigMap liveforge.yaml: %v", err)
	}
	assertHardenedDeployConfig(t, "deploy/k8s", cfg, "/data")
}

func decodeDeployDocuments(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(raw)))
	var docs []map[string]any
	for {
		var doc map[string]any
		if err := decoder.Decode(&doc); err != nil {
			if err.Error() == "EOF" {
				break
			}
			t.Fatalf("parse %s: %v", path, err)
		}
		if len(doc) > 0 {
			docs = append(docs, doc)
		}
	}
	return docs
}

func findDeployDocument(docs []map[string]any, kind string) map[string]any {
	for _, doc := range docs {
		if doc["kind"] == kind {
			return doc
		}
	}
	return nil
}

func deployMap(t *testing.T, value any, path string) map[string]any {
	t.Helper()
	m, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s: want mapping, got %T", path, value)
	}
	return m
}

func deployList(t *testing.T, value any, path string) []any {
	t.Helper()
	list, ok := value.([]any)
	if !ok {
		t.Fatalf("%s: want list, got %T", path, value)
	}
	return list
}

func deployStrings(t *testing.T, value any, path string) []string {
	t.Helper()
	list := deployList(t, value, path)
	out := make([]string, 0, len(list))
	for i, item := range list {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("%s[%d]: want string, got %T", path, i, item)
		}
		out = append(out, text)
	}
	return out
}

func deployInt(t *testing.T, value any, path string) int {
	t.Helper()
	number, ok := value.(int)
	if !ok {
		t.Fatalf("%s: want int, got %T (%v)", path, value, value)
	}
	return number
}

func containsDeployString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestDeployKubernetesOperatorManifest(t *testing.T) {
	docs := decodeDeployDocuments(t, filepath.Join("..", "deploy", "k8s", "operator", "install.yaml"))
	for _, kind := range []string{"CustomResourceDefinition", "Namespace", "ServiceAccount", "ClusterRole", "ClusterRoleBinding", "Deployment"} {
		if findDeployDocument(docs, kind) == nil {
			t.Errorf("deploy/k8s/operator/install.yaml has no %s document", kind)
		}
	}

	crd := findDeployDocument(docs, "CustomResourceDefinition")
	if crd == nil {
		t.Fatal("deploy/k8s/operator/install.yaml has no CustomResourceDefinition")
	}
	crdMeta := deployMap(t, crd["metadata"], "crd.metadata")
	if crdMeta["name"] != "liveforgeinstances.liveforge.im-pingo.io" {
		t.Errorf("crd.metadata.name = %v, want liveforgeinstances.liveforge.im-pingo.io", crdMeta["name"])
	}
	crdSpec := deployMap(t, crd["spec"], "crd.spec")
	if crdSpec["group"] != "liveforge.im-pingo.io" || crdSpec["scope"] != "Namespaced" {
		t.Errorf("crd.spec group/scope = %v/%v, want liveforge.im-pingo.io/Namespaced", crdSpec["group"], crdSpec["scope"])
	}
	names := deployMap(t, crdSpec["names"], "crd.spec.names")
	if names["kind"] != "LiveForgeInstance" || names["plural"] != "liveforgeinstances" || names["singular"] != "liveforgeinstance" {
		t.Errorf("crd.spec.names = %v, want LiveForgeInstance, liveforgeinstances, liveforgeinstance", names)
	}
	versions := deployList(t, crdSpec["versions"], "crd.spec.versions")
	if len(versions) != 1 {
		t.Fatalf("crd.spec.versions has %d entries, want 1", len(versions))
	}
	version := deployMap(t, versions[0], "crd.spec.versions[0]")
	if version["name"] != "v1alpha1" || version["served"] != true || version["storage"] != true {
		t.Errorf("crd version = %v served=%v storage=%v, want v1alpha1 served and stored", version["name"], version["served"], version["storage"])
	}
	subresources := deployMap(t, version["subresources"], "crd.spec.versions[0].subresources")
	if _, ok := subresources["status"]; !ok {
		t.Errorf("crd v1alpha1 has no status subresource")
	}
	rootSchema := deployMap(t, deployMap(t, version["schema"], "version.schema")["openAPIV3Schema"], "openAPIV3Schema")
	properties := deployMap(t, rootSchema["properties"], "openAPIV3Schema.properties")
	specSchema := deployMap(t, properties["spec"], "openAPIV3Schema.properties.spec")
	specProps := deployMap(t, specSchema["properties"], "spec.properties")
	required := deployStrings(t, specSchema["required"], "spec.required")
	for _, want := range []string{"image", "configMapName", "secretName"} {
		if !containsDeployString(required, want) {
			t.Errorf("spec.required = %v, want %s", required, want)
		}
	}
	for _, field := range []string{"image", "configMapName", "secretName"} {
		if fieldSchema := deployMap(t, specProps[field], "spec.properties."+field); fieldSchema["type"] != "string" {
			t.Errorf("spec.properties.%s.type = %v, want string", field, fieldSchema["type"])
		}
	}
	replicas := deployMap(t, specProps["replicas"], "spec.properties.replicas")
	if deployInt(t, replicas["minimum"], "replicas.minimum") != 1 || deployInt(t, replicas["maximum"], "replicas.maximum") != 16 || deployInt(t, replicas["default"], "replicas.default") != 1 {
		t.Errorf("replicas schema = %v, want minimum 1, maximum 16, default 1", replicas)
	}
	serviceType := deployMap(t, specProps["serviceType"], "spec.properties.serviceType")
	enum := deployStrings(t, serviceType["enum"], "serviceType.enum")
	for _, want := range []string{"ClusterIP", "NodePort", "LoadBalancer"} {
		if !containsDeployString(enum, want) {
			t.Errorf("serviceType.enum = %v, want %s", enum, want)
		}
	}
	storage := deployMap(t, specProps["storage"], "spec.properties.storage")
	storageProps := deployMap(t, storage["properties"], "storage.properties")
	size := deployMap(t, storageProps["size"], "storage.properties.size")
	if size["pattern"] != "^[1-9][0-9]*(Mi|Gi|Ti)$" {
		t.Errorf("storage.size.pattern = %v, want ^[1-9][0-9]*(Mi|Gi|Ti)$", size["pattern"])
	}
	if req := deployStrings(t, storage["required"], "storage.required"); !containsDeployString(req, "size") {
		t.Errorf("storage.required = %v, want size", req)
	}
	statusProps := deployMap(t, deployMap(t, properties["status"], "status")["properties"], "status.properties")
	conditionItems := deployMap(t, deployMap(t, statusProps["conditions"], "status.conditions")["items"], "status.conditions.items")
	conditionProps := deployMap(t, conditionItems["properties"], "status.conditions.items.properties")
	for _, want := range []string{"type", "status", "reason", "message", "lastTransitionTime"} {
		if _, ok := conditionProps[want]; !ok {
			t.Errorf("status.conditions.items.properties has no %s", want)
		}
	}

	role := findDeployDocument(docs, "ClusterRole")
	if role == nil {
		t.Fatal("deploy/k8s/operator/install.yaml has no ClusterRole")
	}
	granted := map[string]bool{}
	for _, rawRule := range deployList(t, role["rules"], "clusterRole.rules") {
		rule := deployMap(t, rawRule, "clusterRole.rules[]")
		groups := deployStrings(t, rule["apiGroups"], "rule.apiGroups")
		resources := deployStrings(t, rule["resources"], "rule.resources")
		verbs := deployStrings(t, rule["verbs"], "rule.verbs")
		for _, group := range groups {
			for _, resource := range resources {
				for _, verb := range verbs {
					if group == "*" || resource == "*" || verb == "*" || verb == "delete" || verb == "deletecollection" {
						t.Errorf("clusterRole rule grants wildcard or delete: %v/%v %v", group, resource, verbs)
					}
					granted[group+"/"+resource+"/"+verb] = true
				}
			}
		}
	}
	for _, want := range []string{
		"liveforge.im-pingo.io/liveforgeinstances/get",
		"liveforge.im-pingo.io/liveforgeinstances/list",
		"liveforge.im-pingo.io/liveforgeinstances/status/update",
		"apps/deployments/get",
		"apps/deployments/create",
		"apps/deployments/update",
		"/services/get",
		"/services/create",
		"/services/update",
		"/persistentvolumeclaims/get",
		"/persistentvolumeclaims/create",
		"/persistentvolumeclaims/update",
		"/configmaps/get",
		"/secrets/get",
	} {
		if !granted[want] {
			t.Errorf("clusterRole does not grant %s", want)
		}
	}

	binding := findDeployDocument(docs, "ClusterRoleBinding")
	if binding == nil {
		t.Fatal("deploy/k8s/operator/install.yaml has no ClusterRoleBinding")
	}
	roleRef := deployMap(t, binding["roleRef"], "clusterRoleBinding.roleRef")
	roleName := deployMap(t, role["metadata"], "clusterRole.metadata")["name"]
	if roleRef["kind"] != "ClusterRole" || roleRef["name"] != roleName {
		t.Errorf("clusterRoleBinding.roleRef = %v, want ClusterRole %v", roleRef, roleName)
	}
	subjects := deployList(t, binding["subjects"], "clusterRoleBinding.subjects")
	if len(subjects) != 1 {
		t.Fatalf("clusterRoleBinding.subjects has %d entries, want 1", len(subjects))
	}
	subject := deployMap(t, subjects[0], "clusterRoleBinding.subjects[0]")
	if subject["kind"] != "ServiceAccount" || subject["name"] != "liveforge-operator" || subject["namespace"] != "liveforge" {
		t.Errorf("clusterRoleBinding subject = %v, want ServiceAccount liveforge-operator in liveforge", subject)
	}

	operator := findDeployDocument(docs, "Deployment")
	if operator == nil {
		t.Fatal("deploy/k8s/operator/install.yaml has no Deployment")
	}
	operatorMeta := deployMap(t, operator["metadata"], "operator.metadata")
	if operatorMeta["namespace"] != "liveforge" {
		t.Errorf("operator deployment namespace = %v, want liveforge", operatorMeta["namespace"])
	}
	operatorSpec := deployMap(t, operator["spec"], "operator.spec")
	if deployInt(t, operatorSpec["replicas"], "operator.replicas") != 1 {
		t.Errorf("operator deployment replicas = %v, want 1", operatorSpec["replicas"])
	}
	podSpec := deployMap(t, deployMap(t, operatorSpec["template"], "operator.template")["spec"], "operator.template.spec")
	if podSpec["serviceAccountName"] != "liveforge-operator" {
		t.Errorf("operator serviceAccountName = %v, want liveforge-operator", podSpec["serviceAccountName"])
	}
	containers := deployList(t, podSpec["containers"], "operator.containers")
	if len(containers) != 1 {
		t.Fatalf("operator has %d containers, want 1", len(containers))
	}
	container := deployMap(t, containers[0], "operator.containers[0]")
	image, _ := container["image"].(string)
	if !strings.HasPrefix(image, "REPLACE_WITH_") {
		t.Errorf("operator image = %q, want a REPLACE_WITH_ build placeholder so no unpublished image is referenced", image)
	}
	args := deployStrings(t, container["args"], "operator.args")
	if !containsDeployString(args, "--interval") {
		t.Errorf("operator args = %v, want an explicit --interval", args)
	}
	for _, flag := range []string{"--once", "--kube-api", "--token-file", "--ca-file", "--namespace"} {
		if containsDeployString(args, flag) {
			t.Errorf("in-cluster operator args must rely on service account defaults, found %s in %v", flag, args)
		}
	}
	security := deployMap(t, container["securityContext"], "operator.securityContext")
	if security["runAsNonRoot"] != true || security["allowPrivilegeEscalation"] != false || deployInt(t, security["runAsUser"], "securityContext.runAsUser") != 10001 {
		t.Errorf("operator securityContext = %v, want non-root 10001 without privilege escalation", security)
	}
	capabilities := deployMap(t, security["capabilities"], "securityContext.capabilities")
	if drops := deployStrings(t, capabilities["drop"], "capabilities.drop"); !containsDeployString(drops, "ALL") {
		t.Errorf("operator capabilities.drop = %v, want ALL", drops)
	}
	resources := deployMap(t, container["resources"], "operator.resources")
	for _, section := range []string{"requests", "limits"} {
		if _, ok := resources[section]; !ok {
			t.Errorf("operator resources has no %s", section)
		}
	}

	dockerfilePath := filepath.Join("..", "examples", "kubernetes", "operator", "Dockerfile")
	dockerfile, err := os.ReadFile(dockerfilePath)
	if err != nil {
		t.Fatalf("read %s: %v", dockerfilePath, err)
	}
	if !strings.Contains(string(dockerfile), "liveforge_operator.py") || !strings.Contains(string(dockerfile), "python3") {
		t.Errorf("examples/kubernetes/operator/Dockerfile must run liveforge_operator.py with python3")
	}
}

func TestDeployKubernetesOperatorExampleInstance(t *testing.T) {
	setDeployCredentialEnv(t)
	docs := decodeDeployDocuments(t, filepath.Join("..", "deploy", "k8s", "operator", "example-instance.yaml"))
	instance := findDeployDocument(docs, "LiveForgeInstance")
	if instance == nil {
		t.Fatal("deploy/k8s/operator/example-instance.yaml has no LiveForgeInstance")
	}
	if instance["apiVersion"] != "liveforge.im-pingo.io/v1alpha1" {
		t.Errorf("example apiVersion = %v, want liveforge.im-pingo.io/v1alpha1", instance["apiVersion"])
	}
	instanceMeta := deployMap(t, instance["metadata"], "instance.metadata")
	if instanceMeta["namespace"] != "liveforge" {
		t.Errorf("example namespace = %v, want liveforge", instanceMeta["namespace"])
	}
	instanceSpec := deployMap(t, instance["spec"], "instance.spec")
	image, _ := instanceSpec["image"].(string)
	if !strings.HasPrefix(image, "ghcr.io/im-pingo/liveforge:v") {
		t.Errorf("example image = %q, want a versioned ghcr.io/im-pingo/liveforge:v tag", image)
	}
	if instanceSpec["configMapName"] != "liveforge-config" || instanceSpec["secretName"] != "liveforge-credentials" {
		t.Errorf("example configMapName/secretName = %v/%v, want liveforge-config/liveforge-credentials", instanceSpec["configMapName"], instanceSpec["secretName"])
	}
	if deployInt(t, instanceSpec["replicas"], "instance.spec.replicas") != 1 {
		t.Errorf("example replicas = %v, want 1", instanceSpec["replicas"])
	}
	storage := deployMap(t, instanceSpec["storage"], "instance.spec.storage")
	if storage["size"] != "10Gi" {
		t.Errorf("example storage.size = %v, want 10Gi", storage["size"])
	}

	secretDoc := findDeployDocument(docs, "Secret")
	if secretDoc == nil {
		t.Fatal("deploy/k8s/operator/example-instance.yaml has no Secret")
	}
	stringData := deployMap(t, secretDoc["stringData"], "secret.stringData")
	for _, key := range []string{"api-token", "console-password", "publish-secret", "subscribe-secret"} {
		value, _ := stringData[key].(string)
		if !strings.HasPrefix(value, "REPLACE_WITH_") {
			t.Errorf("example secret %s = %q, want a REPLACE_WITH_ placeholder", key, value)
		}
	}

	configMap := findDeployDocument(docs, "ConfigMap")
	if configMap == nil {
		t.Fatal("deploy/k8s/operator/example-instance.yaml has no ConfigMap")
	}
	data := deployMap(t, configMap["data"], "config.data")
	configDoc, _ := data["liveforge.yaml"].(string)
	if configDoc == "" {
		t.Fatal("example ConfigMap has no liveforge.yaml data")
	}
	path := filepath.Join(t.TempDir(), "liveforge.yaml")
	if err := os.WriteFile(path, []byte(configDoc), 0o600); err != nil {
		t.Fatalf("write example ConfigMap config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load example ConfigMap liveforge.yaml: %v", err)
	}
	assertHardenedDeployConfig(t, "deploy/k8s/operator", cfg, "/data")
}

func TestHelmChartDefaultConfigLoads(t *testing.T) {
	setDeployCredentialEnv(t)
	chartDir := filepath.Join("..", "deploy", "helm", "liveforge")
	raw, err := os.ReadFile(filepath.Join(chartDir, "values.yaml"))
	if err != nil {
		t.Fatalf("read Helm values.yaml: %v", err)
	}
	var values map[string]any
	if err = yaml.Unmarshal(raw, &values); err != nil {
		t.Fatalf("parse Helm values.yaml: %v", err)
	}
	defaultConfig, ok := values["defaultConfig"]
	if !ok {
		t.Fatal("Helm values.yaml has no defaultConfig")
	}
	rendered, err := yaml.Marshal(defaultConfig)
	if err != nil {
		t.Fatalf("marshal Helm defaultConfig: %v", err)
	}
	path := filepath.Join(t.TempDir(), "liveforge.yaml")
	if err = os.WriteFile(path, rendered, 0o600); err != nil {
		t.Fatalf("write Helm defaultConfig: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load Helm defaultConfig: %v", err)
	}
	assertHardenedDeployConfig(t, "deploy/helm", cfg, "/data")

	chartRaw, err := os.ReadFile(filepath.Join(chartDir, "Chart.yaml"))
	if err != nil {
		t.Fatalf("read Helm Chart.yaml: %v", err)
	}
	var chart struct {
		APIVersion string `yaml:"apiVersion"`
		Name       string `yaml:"name"`
		Version    string `yaml:"version"`
		AppVersion string `yaml:"appVersion"`
	}
	if err := yaml.Unmarshal(chartRaw, &chart); err != nil {
		t.Fatalf("parse Helm Chart.yaml: %v", err)
	}
	if chart.APIVersion != "v2" || chart.Name != "liveforge" || chart.Version == "" || chart.AppVersion == "" {
		t.Errorf("Helm Chart.yaml = %+v, want apiVersion v2 with name, version, and appVersion", chart)
	}
	for _, template := range []string{
		"_helpers.tpl", "configmap.yaml", "deployment.yaml", "ingress.yaml", "pvc.yaml",
		"secret.yaml", "service.yaml", "serviceaccount.yaml", "servicemonitor.yaml", "NOTES.txt",
	} {
		if _, err := os.Stat(filepath.Join(chartDir, "templates", template)); err != nil {
			t.Errorf("Helm chart is missing template %s: %v", template, err)
		}
	}
	for _, key := range []string{"image", "service", "ingress", "persistence", "secrets", "config"} {
		if _, ok := values[key]; !ok {
			t.Errorf("Helm values.yaml is missing %q", key)
		}
	}
}

func TestReleaseWorkflowSignsAndPublishesSBOMs(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatalf("read release workflow: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		"id-token: write",
		"sigstore/cosign-installer@",
		"cosign sign --yes",
		"cosign sign-blob --yes --bundle",
		"anchore/sbom-action@",
		"ghcr.io/im-pingo/liveforge-realtime-bot:${{ steps.tag.outputs.version }}",
		"liveforge-image.spdx.json",
		"liveforge-source.spdx.json",
		"SHA256SUMS",
		"softprops/action-gh-release@",
		"files: dist/*",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("release workflow is missing %q", want)
		}
	}

	var workflow struct {
		Permissions map[string]string `yaml:"permissions"`
		Jobs        map[string]struct {
			Steps []struct {
				Uses string `yaml:"uses"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatalf("parse release workflow: %v", err)
	}
	if workflow.Permissions["id-token"] != "write" {
		t.Errorf("release workflow permissions.id-token = %q, want write", workflow.Permissions["id-token"])
	}
	allowed := map[string]bool{
		"actions/checkout@v7":            true,
		"actions/setup-go@v7":            true,
		"docker/setup-buildx-action@v4":  true,
		"docker/login-action@v4":         true,
		"docker/build-push-action@v7":    true,
		"sigstore/cosign-installer@v4":   true,
		"anchore/sbom-action@v0":         true,
		"softprops/action-gh-release@v3": true,
	}
	usesRe := regexp.MustCompile(`^([^@]+@v\d+)`)
	seen := 0
	for jobName, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if step.Uses == "" {
				continue
			}
			seen++
			major := usesRe.FindString(step.Uses)
			if major == "" || !allowed[major] {
				t.Errorf("release workflow job %s uses %q, which is not an allowed Node 24-compatible action major", jobName, step.Uses)
			}
		}
	}
	if seen == 0 {
		t.Fatal("release workflow has no action steps")
	}
}
