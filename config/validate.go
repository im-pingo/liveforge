package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Validate checks configuration invariants shared by bootstrap and runtime
// loading paths.
func Validate(cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("configuration is nil")
	}

	username := strings.TrimSpace(cfg.API.Console.Username)
	password := strings.TrimSpace(cfg.API.Console.Password)
	if cfg.API.Console.Username != "" || cfg.API.Console.Password != "" {
		if username == "" || password == "" {
			return fmt.Errorf("api.console.username and api.console.password must be configured together and must not be blank")
		}
	}
	if role := strings.ToLower(strings.TrimSpace(cfg.API.Console.Role)); role != "" && !validAPIRole(role) {
		return fmt.Errorf("api.console.role must be viewer, operator, or admin")
	}
	if err := ValidateAuditConfig(cfg.API.Audit); err != nil {
		return err
	}
	if err := ValidateAPIAuthConfig(cfg.API.Auth); err != nil {
		return err
	}
	if err := ValidateAPIOAuthConfig(cfg.API.OAuth); err != nil {
		return err
	}
	if err := ValidateSimulcastConfig(cfg.Stream.Simulcast); err != nil {
		return err
	}
	if cfg.HTTP.LLHLS.Enabled && cfg.HTTP.LLHLS.SegmentDuration <= 0 {
		return fmt.Errorf("http_stream.llhls.segment_duration must be greater than zero")
	}
	if err := ValidateHLSSubtitlesConfig(cfg.HTTP.Subtitles); err != nil {
		return err
	}
	if err := ValidateHLSMetadataConfig(cfg.HTTP.Metadata); err != nil {
		return err
	}
	if err := ValidateHLSDubsConfig(cfg.HTTP.Dubs); err != nil {
		return err
	}
	if cfg.Stream.RingBufferSize <= 0 {
		return fmt.Errorf("stream.ring_buffer_size must be greater than zero")
	}
	if cfg.Stream.DelayMS < 0 || cfg.Stream.DelayMS > 60000 {
		return fmt.Errorf("stream.delay_ms must be between 0 and 60000")
	}
	if cfg.Stream.GOPCacheNum < 0 {
		return fmt.Errorf("stream.gop_cache_num must not be negative")
	}
	if cfg.Stream.GOPCacheMaxFrames < 0 {
		return fmt.Errorf("stream.gop_cache_max_frames must not be negative")
	}
	if cfg.Stream.GOPCacheMaxDuration < 0 {
		return fmt.Errorf("stream.gop_cache_max_duration must not be negative")
	}
	if cfg.Stream.GOPCacheMaxBytes < 0 {
		return fmt.Errorf("stream.gop_cache_max_bytes must not be negative")
	}
	if cfg.Stream.GOPCache && cfg.Stream.GOPCacheNum > 0 &&
		cfg.Stream.GOPCacheMaxFrames == 0 && cfg.Stream.GOPCacheMaxBytes == 0 {
		return fmt.Errorf("stream.gop_cache_max_frames or stream.gop_cache_max_bytes must be positive when GOP cache is enabled")
	}
	if err := ValidateRecordConfig(cfg.Record); err != nil {
		return err
	}
	if err := ValidateRecordStorage(cfg.Record, cfg.Storage.S3); err != nil {
		return err
	}
	if err := ValidateRecordShare(cfg.Record.Share); err != nil {
		return err
	}
	if err := ValidateDVRStorage(cfg.DVR, cfg.Storage.S3); err != nil {
		return err
	}
	if err := ValidateCaptureConfig(cfg.Capture); err != nil {
		return err
	}
	if err := ValidateCaptureStorage(cfg.Capture, cfg.Storage.S3); err != nil {
		return err
	}
	if cfg.Highlight.Enabled && !cfg.Capture.Enabled {
		return fmt.Errorf("highlight requires capture to be enabled")
	}
	if cfg.Highlight.Enabled && cfg.Highlight.MaxClip > cfg.Capture.MaxClipDuration {
		return fmt.Errorf("highlight.max_clip must not exceed capture.max_clip_duration")
	}
	if err := ValidateHighlightConfig(cfg.Highlight); err != nil {
		return err
	}
	if err := ValidateChatConfig(cfg.Chat); err != nil {
		return err
	}
	if err := ValidateAnalyzeConfig(cfg.Analyze); err != nil {
		return err
	}
	if err := ValidateModerationConfig(cfg.Moderation); err != nil {
		return err
	}
	if err := ValidatePersistStorage("moderation.persist", cfg.Moderation.Persist, cfg.Storage.S3); err != nil {
		return err
	}
	if err := ValidateTranscriptConfig(cfg.Transcript); err != nil {
		return err
	}
	if err := ValidatePersistStorage("transcript.persist", cfg.Transcript.Persist, cfg.Storage.S3); err != nil {
		return err
	}
	if err := ValidateGB28181Config(cfg.GB28181); err != nil {
		return err
	}
	if err := ValidateAlarmEnrichConfig(cfg.AlarmEnrich); err != nil {
		return err
	}
	if cfg.AlarmEnrich.Enabled && cfg.AlarmEnrich.Broadcast.Enabled && !cfg.GB28181.VoiceBroadcast.Enabled {
		return fmt.Errorf("alarm_enrich.broadcast requires gb28181.voice_broadcast to be enabled")
	}
	if err := ValidateVoiceAIConfig(cfg.VoiceAI); err != nil {
		return err
	}
	if err := ValidateVoiceAIRecordingStorage(cfg.VoiceAI, cfg.Storage.S3); err != nil {
		return err
	}
	if err := ValidateQuotaConfig(cfg.Quota); err != nil {
		return err
	}
	if err := ValidateBillingConfig(cfg.Billing); err != nil {
		return err
	}
	if err := ValidateRestreamConfig(cfg.Restream); err != nil {
		return err
	}
	if err := ValidatePlayoutConfig(cfg.Playout); err != nil {
		return err
	}
	if err := ValidateClusterPeersConfig(cfg.Cluster); err != nil {
		return err
	}
	if err := validateQuotaScope(cfg.Quota, cfg.Cluster); err != nil {
		return err
	}
	if err := ValidatePrivacyConfig(cfg.Privacy); err != nil {
		return err
	}
	if err := ValidatePersistStorage("privacy.consent.persist", cfg.Privacy.Consent.Persist, cfg.Storage.S3); err != nil {
		return err
	}
	if err := ValidateAIGCConfig(cfg.AIGC); err != nil {
		return err
	}
	if err := ValidateNotifyConfig(cfg.Notify); err != nil {
		return err
	}
	if cfg.Metrics.StreamDetailLimit < 0 {
		return fmt.Errorf("metrics.stream_detail_limit must not be negative")
	}
	if err := ValidateLogFormat(cfg.Server.LogFormat); err != nil {
		return err
	}
	if err := ValidateTracingConfig(cfg.Tracing); err != nil {
		return err
	}
	for i, value := range cfg.Limits.RateLimit.TrustedProxies {
		value = strings.TrimSpace(value)
		if value == "" {
			return fmt.Errorf("limits.rate_limit.trusted_proxies[%d] must not be empty", i)
		}
		if strings.Contains(value, "/") {
			if _, _, err := net.ParseCIDR(value); err == nil {
				continue
			}
		} else if net.ParseIP(value) != nil {
			continue
		}
		return fmt.Errorf("limits.rate_limit.trusted_proxies[%d] must be an IP address or CIDR network", i)
	}

	seenTokens := make(map[string]struct{}, len(cfg.API.Auth.Tokens))
	for i, binding := range cfg.API.Auth.Tokens {
		if binding.Token == "" {
			return fmt.Errorf("api.auth.tokens[%d].token must not be empty", i)
		}
		if !validAPIRole(strings.ToLower(strings.TrimSpace(binding.Role))) {
			return fmt.Errorf("api.auth.tokens[%d].role must be viewer, operator, or admin", i)
		}
		if binding.Token == cfg.API.Auth.BearerToken && cfg.API.Auth.BearerToken != "" {
			return fmt.Errorf("api.auth.tokens[%d].token must not duplicate api.auth.bearer_token", i)
		}
		if _, exists := seenTokens[binding.Token]; exists {
			return fmt.Errorf("api.auth.tokens contains a duplicate token")
		}
		seenTokens[binding.Token] = struct{}{}
		seenResources := make(map[string]struct{}, len(binding.Resources))
		for j, resource := range binding.Resources {
			if err := validateResourceIdentifier(resource); err != nil {
				return fmt.Errorf("api.auth.tokens[%d].resources[%d]: %w", i, j, err)
			}
			if _, exists := seenResources[resource]; exists {
				return fmt.Errorf("api.auth.tokens[%d].resources contains a duplicate resource", i)
			}
			seenResources[resource] = struct{}{}
		}
	}
	return nil
}

// ValidateAPIOAuthConfig checks the OAuth protected-resource metadata settings
// published for MCP clients. Disabled OAuth still validates configured values so
// a staged configuration stays loadable only when it can be enabled safely.
func ValidateAPIOAuthConfig(cfg APIOAuthConfig) error {
	if strings.TrimSpace(cfg.Resource) != "" {
		if err := validateResourceIdentifier(cfg.Resource); err != nil {
			return fmt.Errorf("api.oauth.resource: %w", err)
		}
	}
	if cfg.Enabled && len(cfg.AuthorizationServers) == 0 {
		return fmt.Errorf("api.oauth.authorization_servers must list at least one authorization server when api.oauth.enabled is true")
	}
	seenServers := make(map[string]struct{}, len(cfg.AuthorizationServers))
	for i, raw := range cfg.AuthorizationServers {
		server := strings.TrimSpace(raw)
		if server == "" {
			return fmt.Errorf("api.oauth.authorization_servers[%d] must not be empty", i)
		}
		u, err := url.Parse(server)
		if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return fmt.Errorf("api.oauth.authorization_servers[%d] must be an absolute issuer URL without query, fragment, or user info", i)
		}
		https := strings.EqualFold(u.Scheme, "https") && u.Hostname() != ""
		loopbackHTTP := strings.EqualFold(u.Scheme, "http") && isLoopbackHost(u.Hostname())
		if !https && !loopbackHTTP {
			return fmt.Errorf("api.oauth.authorization_servers[%d] must use https (http is allowed only for loopback development hosts)", i)
		}
		if _, exists := seenServers[server]; exists {
			return fmt.Errorf("api.oauth.authorization_servers contains a duplicate issuer")
		}
		seenServers[server] = struct{}{}
	}
	for i, raw := range cfg.ScopesSupported {
		scope := strings.TrimSpace(raw)
		if scope == "" || scope != raw || !validScopeToken(scope) {
			return fmt.Errorf("api.oauth.scopes_supported[%d] must be a non-empty OAuth scope token", i)
		}
	}
	return nil
}

// ValidateAPIAuthConfig checks management API auth settings, including the
// self-service API key store, TOTP MFA, and OIDC console single sign-on.
// Disabled features still validate configured values so a staged configuration
// stays loadable only when it can be enabled safely.
func ValidateAPIAuthConfig(cfg APIAuthConfig) error {
	if cfg.StatePath != "" {
		if err := validateStateFilePath("api.auth.state_path", cfg.StatePath); err != nil {
			return err
		}
	}
	if (cfg.APIKeys.Enabled || cfg.MFA.Enabled || cfg.OIDC.Enabled) && strings.TrimSpace(cfg.StatePath) == "" {
		return fmt.Errorf("api.auth.state_path must be set when api.auth.api_keys, api.auth.mfa, or api.auth.oidc is enabled")
	}
	if cfg.APIKeys.MaxKeys < 0 || cfg.APIKeys.MaxKeys > 10000 {
		return fmt.Errorf("api.auth.api_keys.max_keys must be between 0 and 10000")
	}
	if err := validateMFAConfig(cfg.MFA); err != nil {
		return err
	}
	if err := ValidateOIDCConfig(cfg.OIDC); err != nil {
		return err
	}
	for i, token := range cfg.Tokens {
		if token.Tenant == "" {
			continue
		}
		if token.Tenant != strings.TrimSpace(token.Tenant) || strings.ContainsAny(token.Tenant, "\t\n\r") {
			return fmt.Errorf("api.auth.tokens[%d].tenant must not contain surrounding whitespace or control characters", i)
		}
		if len(token.Tenant) > 64 {
			return fmt.Errorf("api.auth.tokens[%d].tenant must be at most 64 bytes", i)
		}
	}
	return nil
}

func validateStateFilePath(field, raw string) error {
	resolved, err := ResolveUserPath(raw)
	if err != nil || strings.TrimSpace(resolved) == "" || filepath.Base(resolved) == "." || filepath.Base(resolved) == ".." || strings.HasSuffix(resolved, string(filepath.Separator)) {
		return fmt.Errorf("%s must resolve to a file path", field)
	}
	return nil
}

func validateMFAConfig(cfg MFAConfig) error {
	if cfg.Issuer == "" {
		if cfg.Enabled {
			return fmt.Errorf("api.auth.mfa.issuer must not be blank when api.auth.mfa.enabled is true")
		}
	} else {
		if strings.TrimSpace(cfg.Issuer) == "" || cfg.Issuer != strings.TrimSpace(cfg.Issuer) {
			return fmt.Errorf("api.auth.mfa.issuer must not be blank or contain surrounding whitespace")
		}
		if len(cfg.Issuer) > 64 {
			return fmt.Errorf("api.auth.mfa.issuer must be at most 64 bytes")
		}
		for _, r := range cfg.Issuer {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("api.auth.mfa.issuer must not contain control characters")
			}
		}
	}
	if cfg.RecoveryCodes != 0 && (cfg.RecoveryCodes < 4 || cfg.RecoveryCodes > 20) {
		return fmt.Errorf("api.auth.mfa.recovery_codes must be zero or between 4 and 20")
	}
	return nil
}

// ValidateOIDCConfig checks the console single sign-on settings. Disabled OIDC
// still validates configured values so a staged configuration stays loadable
// only when it can be enabled safely.
func ValidateOIDCConfig(cfg OIDCConfig) error {
	if cfg.Issuer == "" {
		if cfg.Enabled {
			return fmt.Errorf("api.auth.oidc.issuer must be set when api.auth.oidc.enabled is true")
		}
	} else {
		u, err := url.Parse(cfg.Issuer)
		https := err == nil && strings.EqualFold(u.Scheme, "https") && u.Hostname() != ""
		loopbackHTTP := err == nil && strings.EqualFold(u.Scheme, "http") && isLoopbackHost(u.Hostname())
		if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || (!https && !loopbackHTTP) {
			return fmt.Errorf("api.auth.oidc.issuer must be an absolute https URL without query, fragment, or user info (http is allowed only for loopback development hosts)")
		}
	}
	if cfg.Enabled && strings.TrimSpace(cfg.ClientID) == "" {
		return fmt.Errorf("api.auth.oidc.client_id must be set when api.auth.oidc.enabled is true")
	}
	if cfg.RedirectURL != "" {
		u, err := url.Parse(cfg.RedirectURL)
		https := err == nil && strings.EqualFold(u.Scheme, "https") && u.Hostname() != ""
		loopbackHTTP := err == nil && strings.EqualFold(u.Scheme, "http") && isLoopbackHost(u.Hostname())
		if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || (!https && !loopbackHTTP) {
			return fmt.Errorf("api.auth.oidc.redirect_url must be an absolute https URL without query, fragment, or user info (http is allowed only for loopback development hosts)")
		}
	}
	for i, raw := range cfg.Scopes {
		scope := strings.TrimSpace(raw)
		if scope == "" || scope != raw || !validScopeToken(scope) {
			return fmt.Errorf("api.auth.oidc.scopes[%d] must be a non-empty OAuth scope token", i)
		}
	}
	if cfg.Enabled && cfg.UsernameClaim == "" && cfg.RoleClaim == "" && cfg.DefaultRole == "" && cfg.SessionTTL == 0 {
		// Defaults fill these in when the config is loaded, so an enabled OIDC
		// block only reaches this branch from a hand-built config; nothing to
		// enforce here.
		_ = cfg
	}
	for role, values := range cfg.RoleMapping {
		if !validAPIRole(role) {
			return fmt.Errorf("api.auth.oidc.role_mapping role %q must be viewer, operator, or admin", role)
		}
		if len(values) == 0 {
			return fmt.Errorf("api.auth.oidc.role_mapping[%q] must list at least one claim value", role)
		}
		for _, value := range values {
			if strings.TrimSpace(value) == "" {
				return fmt.Errorf("api.auth.oidc.role_mapping[%q] contains a blank claim value", role)
			}
		}
	}
	if cfg.DefaultRole != "" && !validAPIRole(cfg.DefaultRole) {
		return fmt.Errorf("api.auth.oidc.default_role must be viewer, operator, or admin")
	}
	if cfg.SessionTTL != 0 && (cfg.SessionTTL < 5*time.Minute || cfg.SessionTTL > 7*24*time.Hour) {
		return fmt.Errorf("api.auth.oidc.session_ttl must be between 5m and 168h")
	}
	return nil
}

func validateResourceIdentifier(resource string) error {
	u, err := url.Parse(resource)
	if err != nil || (!strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http")) || u.Host == "" {
		return fmt.Errorf("must be an absolute http or https URL")
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("must not include query, fragment, or user info")
	}
	return nil
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

func validScopeToken(scope string) bool {
	for _, r := range scope {
		if r == ' ' || r == '"' || r == '\\' || r < 0x21 || r > 0x7e {
			return false
		}
	}
	return scope != ""
}

func ValidateAuditConfig(cfg AuditConfig) error {
	if cfg.MaxBytes != 0 && (cfg.MaxBytes < 64<<10 || cfg.MaxBytes > 1<<30) {
		return fmt.Errorf("api.audit.max_bytes must be zero or between 65536 and 1073741824")
	}
	if cfg.Path != "" {
		resolved, err := ResolveUserPath(cfg.Path)
		if err != nil || strings.TrimSpace(resolved) == "" || filepath.Base(resolved) == "." || filepath.Base(resolved) == ".." || strings.HasSuffix(resolved, string(filepath.Separator)) {
			return fmt.Errorf("api.audit.path must resolve to a file path")
		}
	}
	return ValidateAuditSIEMConfig(cfg.SIEM)
}

// ValidateAuditSIEMConfig checks the optional syslog forwarding settings. The
// defaults are applied when the configuration is loaded, so an enabled sink
// must carry a complete address block.
func ValidateAuditSIEMConfig(cfg AuditSIEMConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if cfg.Network != "udp" && cfg.Network != "tcp" {
		return fmt.Errorf("api.audit.siem.network must be udp or tcp")
	}
	host, port, err := net.SplitHostPort(cfg.Address)
	if err != nil || strings.TrimSpace(host) == "" {
		return fmt.Errorf("api.audit.siem.address must be host:port")
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return fmt.Errorf("api.audit.siem.address must use a port between 1 and 65535")
	}
	if cfg.Format != "json" && cfg.Format != "cef" {
		return fmt.Errorf("api.audit.siem.format must be json or cef")
	}
	if cfg.Timeout < 100*time.Millisecond || cfg.Timeout > 30*time.Second {
		return fmt.Errorf("api.audit.siem.timeout must be between 100ms and 30s")
	}
	if cfg.QueueSize < 16 || cfg.QueueSize > 65536 {
		return fmt.Errorf("api.audit.siem.queue_size must be between 16 and 65536")
	}
	return nil
}

// ValidateModerationConfig checks the optional analysis-driven moderation
// policy. Disabled moderation accepts any staged values; enabling it requires
// at least one usable rule.
func ValidateModerationConfig(cfg ModerationConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if strings.TrimSpace(cfg.StreamPattern) == "" {
		return fmt.Errorf("moderation.stream_pattern must not be blank")
	}
	if cfg.Cooldown < 0 {
		return fmt.Errorf("moderation.cooldown must not be negative")
	}
	if cfg.HistorySize < 1 || cfg.HistorySize > 4096 {
		return fmt.Errorf("moderation.history_size must be between 1 and 4096")
	}
	if len(cfg.Rules) == 0 && len(cfg.Policies) == 0 {
		return fmt.Errorf("moderation.rules or moderation.policies must contain at least one rule when moderation is enabled")
	}
	if err := validateModerationRules("moderation.rules", cfg.Rules, strings.TrimSpace(cfg.SlateStream) != ""); err != nil {
		return err
	}
	if cfg.SlateDuration < 0 || cfg.SlateDuration > 10*time.Minute {
		return fmt.Errorf("moderation.slate_duration must be between 0 and 10m")
	}
	for i, policy := range cfg.Policies {
		if strings.TrimSpace(policy.StreamPattern) == "" {
			return fmt.Errorf("moderation.policies[%d].stream_pattern must not be blank", i)
		}
		if policy.Cooldown < 0 {
			return fmt.Errorf("moderation.policies[%d].cooldown must not be negative", i)
		}
		if len(policy.Rules) == 0 {
			return fmt.Errorf("moderation.policies[%d].rules must contain at least one rule", i)
		}
		if policy.SlateDuration < 0 || policy.SlateDuration > 10*time.Minute {
			return fmt.Errorf("moderation.policies[%d].slate_duration must be between 0 and 10m", i)
		}
		hasSlate := strings.TrimSpace(policy.SlateStream) != "" || strings.TrimSpace(cfg.SlateStream) != ""
		if err := validateModerationRules(fmt.Sprintf("moderation.policies[%d].rules", i), policy.Rules, hasSlate); err != nil {
			return err
		}
	}
	if err := ValidatePersistConfig("moderation.persist", cfg.Persist); err != nil {
		return err
	}
	return nil
}

func validateModerationRules(prefix string, rules []ModerationRule, hasSlateStream bool) error {
	for i, rule := range rules {
		if strings.TrimSpace(rule.Type) == "" {
			return fmt.Errorf("%s[%d].type must not be blank", prefix, i)
		}
		if rule.MinScore < 0 || rule.MinScore > 1 {
			return fmt.Errorf("%s[%d].min_score must be between 0 and 1", prefix, i)
		}
		if rule.Duration < 0 || rule.Duration > 10*time.Minute {
			return fmt.Errorf("%s[%d].duration must be between 0 and 10m", prefix, i)
		}
		switch rule.Action {
		case "", "event", "kick", "mute", "cut":
		case "slate":
			if !hasSlateStream {
				return fmt.Errorf("%s[%d].action slate requires moderation.slate_stream", prefix, i)
			}
		default:
			return fmt.Errorf("%s[%d].action must be event, kick, mute, cut or slate", prefix, i)
		}
	}
	return nil
}

// ValidateTranscriptConfig checks the bounded rolling transcript. Disabled
// transcript storage accepts any staged values.
func ValidateTranscriptConfig(cfg TranscriptConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if strings.TrimSpace(cfg.StreamPattern) == "" {
		return fmt.Errorf("transcript.stream_pattern must not be blank")
	}
	if cfg.MaxSegments < 1 || cfg.MaxSegments > 100000 {
		return fmt.Errorf("transcript.max_segments must be between 1 and 100000")
	}
	if cfg.MaxBytes < 1024 || cfg.MaxBytes > 64<<20 {
		return fmt.Errorf("transcript.max_bytes must be between 1024 and 67108864")
	}
	if cfg.MaxTextBytes < 64 || cfg.MaxTextBytes > 65536 {
		return fmt.Errorf("transcript.max_text_bytes must be between 64 and 65536")
	}
	if cfg.MaxTextBytes > cfg.MaxBytes {
		return fmt.Errorf("transcript.max_text_bytes must not exceed max_bytes")
	}
	if cfg.MaxSegmentsPerRequest < 1 || cfg.MaxSegmentsPerRequest > 256 {
		return fmt.Errorf("transcript.max_segments_per_request must be between 1 and 256")
	}
	if cfg.Retention < 10*time.Second || cfg.Retention > 24*time.Hour {
		return fmt.Errorf("transcript.retention must be between 10s and 24h")
	}
	if cfg.MaxStreams < 1 || cfg.MaxStreams > 65536 {
		return fmt.Errorf("transcript.max_streams must be between 1 and 65536")
	}
	if err := ValidatePersistConfig("transcript.persist", cfg.Persist); err != nil {
		return err
	}
	return nil
}

// ValidateHighlightConfig checks the automatic highlight clip module. Disabled
// highlight accepts any staged values.
func ValidateHighlightConfig(cfg HighlightConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if strings.TrimSpace(cfg.StreamPattern) == "" {
		return fmt.Errorf("highlight.stream_pattern must not be blank")
	}
	if len(cfg.Events) > 8 {
		return fmt.Errorf("highlight.events must not exceed 8 entries")
	}
	for i, event := range cfg.Events {
		switch strings.ToLower(strings.TrimSpace(event)) {
		case "analysis", "moderation", "alarm":
		default:
			return fmt.Errorf("highlight.events[%d] must be analysis, moderation, or alarm", i)
		}
	}
	if len(cfg.AnalysisTypes) > 32 {
		return fmt.Errorf("highlight.analysis_types must not exceed 32 entries")
	}
	for i, value := range cfg.AnalysisTypes {
		if strings.TrimSpace(value) == "" || len(value) > 64 {
			return fmt.Errorf("highlight.analysis_types[%d] must be a non-blank value of at most 64 bytes", i)
		}
	}
	if len(cfg.Labels) > 64 {
		return fmt.Errorf("highlight.labels must not exceed 64 entries")
	}
	for i, value := range cfg.Labels {
		if strings.TrimSpace(value) == "" || len(value) > 128 {
			return fmt.Errorf("highlight.labels[%d] must be a non-blank value of at most 128 bytes", i)
		}
	}
	if cfg.MinConfidence < 0 || cfg.MinConfidence > 1 {
		return fmt.Errorf("highlight.min_confidence must be between 0 and 1")
	}
	if cfg.PreRoll < 0 || cfg.PreRoll > time.Minute {
		return fmt.Errorf("highlight.pre_roll must be between 0 and 1m")
	}
	if cfg.PostRoll < 0 || cfg.PostRoll > time.Minute {
		return fmt.Errorf("highlight.post_roll must be between 0 and 1m")
	}
	if cfg.MaxClip < time.Second || cfg.MaxClip > 10*time.Minute {
		return fmt.Errorf("highlight.max_clip must be between 1s and 10m")
	}
	if cfg.Duration < time.Second || cfg.Duration > cfg.MaxClip {
		return fmt.Errorf("highlight.duration must be at least 1s and must not exceed highlight.max_clip")
	}
	if cfg.Cooldown < 0 || cfg.Cooldown > time.Hour {
		return fmt.Errorf("highlight.cooldown must be between 0 and 1h")
	}
	if cfg.Workers < 1 || cfg.Workers > 16 {
		return fmt.Errorf("highlight.workers must be between 1 and 16")
	}
	if cfg.QueueSize < 1 || cfg.QueueSize > 1024 {
		return fmt.Errorf("highlight.queue_size must be between 1 and 1024")
	}
	if cfg.Timeout < time.Second || cfg.Timeout > 10*time.Minute {
		return fmt.Errorf("highlight.timeout must be between 1s and 10m")
	}
	if cfg.Timeout <= cfg.Duration {
		return fmt.Errorf("highlight.timeout must exceed highlight.duration so a live clip can finish")
	}
	if cfg.MaxHighlights < 1 || cfg.MaxHighlights > 10000 {
		return fmt.Errorf("highlight.max_highlights must be between 1 and 10000")
	}
	if cfg.Retention < time.Minute || cfg.Retention > 30*24*time.Hour {
		return fmt.Errorf("highlight.retention must be between 1m and 720h")
	}
	return nil
}

// ValidateAIGCConfig checks the optional stream-level AIGC labeling module.
// Disabled AIGC accepts any staged values; enabling it requires a stream
// pattern and a bounded implicit SEI injection interval.
func ValidateAIGCConfig(cfg AIGCConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if strings.TrimSpace(cfg.StreamPattern) == "" {
		return fmt.Errorf("aigc.stream_pattern must not be blank")
	}
	if cfg.ImplicitSEI && (cfg.SEIInterval < 100*time.Millisecond || cfg.SEIInterval > time.Minute) {
		return fmt.Errorf("aigc.sei_interval must be between 100ms and 1m")
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Format)) {
	case "", AIGCFormatLiveForge, AIGCFormatGB45438:
	default:
		return fmt.Errorf("aigc.format must be liveforge or gb45438")
	}
	return nil
}

// ValidateGB28181Config checks the optional GB28181 voice broadcast and
// cascade settings. Disabled features accept any staged values.
func ValidateGB28181Config(cfg GB28181Config) error {
	if cfg.VoiceBroadcast.Enabled {
		if !cfg.Enabled {
			return fmt.Errorf("gb28181.voice_broadcast requires gb28181.enabled")
		}
		vb := cfg.VoiceBroadcast
		if raw := strings.TrimSpace(vb.TTSURL); raw != "" {
			parsed, err := url.Parse(raw)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return fmt.Errorf("gb28181.voice_broadcast.tts_url must be an absolute http or https URL")
			}
		}
		switch strings.ToLower(strings.TrimSpace(vb.Codec)) {
		case "", "pcma", "pcmu":
		default:
			return fmt.Errorf("gb28181.voice_broadcast.codec must be pcma or pcmu")
		}
		if vb.TTSTimeout < time.Second || vb.TTSTimeout > time.Minute {
			return fmt.Errorf("gb28181.voice_broadcast.tts_timeout must be between 1s and 1m")
		}
		if vb.InviteTimeout < time.Second || vb.InviteTimeout > time.Minute {
			return fmt.Errorf("gb28181.voice_broadcast.invite_timeout must be between 1s and 1m")
		}
		if vb.MaxTextLength < 1 || vb.MaxTextLength > 2000 {
			return fmt.Errorf("gb28181.voice_broadcast.max_text_length must be between 1 and 2000")
		}
		if vb.MaxAudioDuration < time.Second || vb.MaxAudioDuration > 5*time.Minute {
			return fmt.Errorf("gb28181.voice_broadcast.max_audio_duration must be between 1s and 5m")
		}
	}
	if cfg.Cascade.Enabled {
		if !cfg.Enabled {
			return fmt.Errorf("gb28181.cascade requires gb28181.enabled")
		}
		c := cfg.Cascade
		if strings.TrimSpace(c.UpperSIPID) == "" {
			return fmt.Errorf("gb28181.cascade.upper_sip_id must not be blank")
		}
		if _, _, err := net.SplitHostPort(strings.TrimSpace(c.UpperSIPAddr)); err != nil {
			return fmt.Errorf("gb28181.cascade.upper_sip_addr must be host:port")
		}
		if c.RegisterExpires < 60*time.Second || c.RegisterExpires > 24*time.Hour {
			return fmt.Errorf("gb28181.cascade.register_expires must be between 60s and 24h")
		}
		if c.KeepaliveInterval < 5*time.Second || c.KeepaliveInterval > 10*time.Minute {
			return fmt.Errorf("gb28181.cascade.keepalive_interval must be between 5s and 10m")
		}
	}
	return nil
}

// ValidateAlarmEnrichConfig checks the optional GB28181 alarm enrichment.
// Disabled enrichment accepts any staged values; enabling it requires a
// usable capture action and bounded queues.
func ValidateAlarmEnrichConfig(cfg AlarmEnrichConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if strings.TrimSpace(cfg.StreamPattern) == "" {
		return fmt.Errorf("alarm_enrich.stream_pattern must not be blank")
	}
	if !cfg.Snapshot && !cfg.Clip {
		return fmt.Errorf("alarm_enrich.snapshot or alarm_enrich.clip must be enabled")
	}
	if cfg.ClipDuration < time.Second || cfg.ClipDuration > time.Minute {
		return fmt.Errorf("alarm_enrich.clip_duration must be between 1s and 1m")
	}
	if cfg.Timeout < time.Second || cfg.Timeout > 5*time.Minute {
		return fmt.Errorf("alarm_enrich.timeout must be between 1s and 5m")
	}
	if cfg.Workers < 1 || cfg.Workers > 8 {
		return fmt.Errorf("alarm_enrich.workers must be between 1 and 8")
	}
	if cfg.QueueSize < 1 || cfg.QueueSize > 64 {
		return fmt.Errorf("alarm_enrich.queue_size must be between 1 and 64")
	}
	if cfg.MaxRecentEvents < 0 || cfg.MaxRecentEvents > 32 {
		return fmt.Errorf("alarm_enrich.max_recent_events must be between 0 and 32")
	}
	if cfg.Broadcast.Enabled {
		if strings.TrimSpace(cfg.Broadcast.Text) == "" {
			return fmt.Errorf("alarm_enrich.broadcast.text must not be blank")
		}
		if cfg.Broadcast.Cooldown < 0 || cfg.Broadcast.Cooldown > time.Hour {
			return fmt.Errorf("alarm_enrich.broadcast.cooldown must be between 0s and 1h")
		}
	}
	return nil
}

// ValidateVoiceAIConfig checks the optional duplex voice bridge. Disabled
// voice AI accepts any staged values; enabling it requires a usable
// WebSocket backend and bounded audio queues.
func ValidateVoiceAIConfig(cfg VoiceAIConfig) error {
	if !cfg.Enabled {
		return nil
	}
	rawEndpoint := strings.TrimSpace(cfg.Endpoint)
	if rawEndpoint == "" {
		return fmt.Errorf("voiceai.endpoint must be configured when voiceai is enabled")
	}
	parsed, err := url.Parse(rawEndpoint)
	if err != nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") || parsed.Host == "" {
		return fmt.Errorf("voiceai.endpoint must be an absolute ws or wss URL")
	}
	if strings.TrimSpace(cfg.StreamPattern) == "" {
		return fmt.Errorf("voiceai.stream_pattern must not be blank")
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Protocol)) {
	case "", "liveforge", "twilio":
	default:
		return fmt.Errorf("voiceai.protocol must be liveforge or twilio")
	}
	switch cfg.SampleRate {
	case 0, 8000, 16000, 24000:
	default:
		return fmt.Errorf("voiceai.sample_rate must be 8000, 16000, or 24000")
	}
	if strings.EqualFold(strings.TrimSpace(cfg.Protocol), "twilio") && cfg.SampleRate != 0 && cfg.SampleRate != 8000 {
		return fmt.Errorf("voiceai.sample_rate must be 8000 when voiceai.protocol is twilio")
	}
	if cfg.QueueSize < 1 || cfg.QueueSize > 1024 {
		return fmt.Errorf("voiceai.queue_size must be between 1 and 1024")
	}
	if cfg.MaxMessageBytes < 320 || cfg.MaxMessageBytes > 1<<20 {
		return fmt.Errorf("voiceai.max_message_bytes must be between 320 and 1048576")
	}
	if cfg.Timeout <= 0 {
		return fmt.Errorf("voiceai.timeout must be greater than zero")
	}
	if cfg.ReconnectMax < 0 {
		return fmt.Errorf("voiceai.reconnect_max_delay must not be negative")
	}
	if cfg.ReconnectMax > 0 && cfg.ReconnectMax < time.Second {
		return fmt.Errorf("voiceai.reconnect_max_delay must be at least 1s")
	}
	if cfg.ReconnectMax > 10*time.Minute {
		return fmt.Errorf("voiceai.reconnect_max_delay must be at most 10m")
	}
	if cfg.Outbound.Enabled && strings.TrimSpace(cfg.Outbound.StreamPrefix) == "" {
		return fmt.Errorf("voiceai.outbound.stream_prefix must not be blank when outbound calls are enabled")
	}
	if len(cfg.Outbound.StreamPrefix) > 128 {
		return fmt.Errorf("voiceai.outbound.stream_prefix must not exceed 128 characters")
	}
	if cfg.Outbound.Enabled && len(cfg.Outbound.Allowlist) == 0 {
		return fmt.Errorf("voiceai.outbound.allowlist must not be empty when outbound calls are enabled")
	}
	if err := validateVoiceAITargetPolicy("voiceai.outbound", cfg.Outbound.Allowlist, cfg.Outbound.RateLimit, cfg.Outbound.RateWindow); err != nil {
		return err
	}
	if err := validateVoiceAITargetPolicy("voiceai.transfer", cfg.Transfer.Allowlist, cfg.Transfer.RateLimit, cfg.Transfer.RateWindow); err != nil {
		return err
	}
	if cfg.Twilio.AccountSID != "" {
		if len(cfg.Twilio.AccountSID) < 2 || len(cfg.Twilio.AccountSID) > 64 {
			return fmt.Errorf("voiceai.twilio.account_sid must be between 2 and 64 characters")
		}
		for _, char := range cfg.Twilio.AccountSID {
			if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') && char != '_' {
				return fmt.Errorf("voiceai.twilio.account_sid must contain only letters, digits, and underscores")
			}
		}
	}
	if cfg.Twilio.AuthToken != "" {
		if len(cfg.Twilio.AuthToken) < 8 || len(cfg.Twilio.AuthToken) > 256 {
			return fmt.Errorf("voiceai.twilio.auth_token must be between 8 and 256 characters")
		}
		if strings.ContainsAny(cfg.Twilio.AuthToken, " \t\r\n") {
			return fmt.Errorf("voiceai.twilio.auth_token must not contain whitespace")
		}
	}
	if cfg.VAD.Enabled {
		if cfg.VAD.ThresholdDB > 0 || cfg.VAD.ThresholdDB < -90 {
			return fmt.Errorf("voiceai.vad.threshold_db must be between -90 and 0")
		}
		if cfg.VAD.MinSpeechMS < 20 || cfg.VAD.MinSpeechMS > 2000 {
			return fmt.Errorf("voiceai.vad.min_speech_ms must be between 20 and 2000")
		}
		if cfg.VAD.HangoverMS < 0 || cfg.VAD.HangoverMS > 5000 {
			return fmt.Errorf("voiceai.vad.hangover_ms must be between 0 and 5000")
		}
	}
	if cfg.Recording.Enabled {
		if strings.TrimSpace(cfg.Recording.Dir) == "" {
			return fmt.Errorf("voiceai.recording.dir must not be blank")
		}
		switch strings.ToLower(strings.TrimSpace(cfg.Recording.Storage)) {
		case "", "local", "s3":
		default:
			return fmt.Errorf("voiceai.recording.storage must be local or s3")
		}
		if cfg.Recording.MaxDuration < time.Minute || cfg.Recording.MaxDuration > 6*time.Hour {
			return fmt.Errorf("voiceai.recording.max_duration must be between 1m and 6h")
		}
		if cfg.Recording.Retention < time.Minute || cfg.Recording.Retention > 168*time.Hour {
			return fmt.Errorf("voiceai.recording.retention must be between 1m and 168h")
		}
	}
	if cfg.Transcribe.Enabled {
		if !cfg.Recording.Enabled {
			return fmt.Errorf("voiceai.transcribe requires voiceai.recording")
		}
		transcribeURL := strings.TrimSpace(cfg.Transcribe.Endpoint)
		transcribeParsed, err := url.Parse(transcribeURL)
		if err != nil || (transcribeParsed.Scheme != "http" && transcribeParsed.Scheme != "https") || transcribeParsed.Host == "" {
			return fmt.Errorf("voiceai.transcribe.endpoint must be an absolute http or https URL")
		}
		if cfg.Transcribe.Timeout <= 0 || cfg.Transcribe.Timeout > 5*time.Minute {
			return fmt.Errorf("voiceai.transcribe.timeout must be between 1s and 5m")
		}
		for name, value := range cfg.Transcribe.Headers {
			if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "\r\n") {
				return fmt.Errorf("voiceai.transcribe.headers contains an invalid header name")
			}
			if strings.ContainsAny(value, "\r\n") {
				return fmt.Errorf("voiceai.transcribe.headers[%s] contains a newline", name)
			}
		}
	}
	if cfg.AIGCNotice.Enabled {
		text := strings.TrimSpace(cfg.AIGCNotice.Text)
		if len(cfg.AIGCNotice.Text) > maxVoiceAIGCNoticeTextBytes {
			return fmt.Errorf("voiceai.aigc_notice.text must not exceed %d bytes", maxVoiceAIGCNoticeTextBytes)
		}
		if strings.ContainsAny(cfg.AIGCNotice.Text, "\r\n") {
			return fmt.Errorf("voiceai.aigc_notice.text must be a single line")
		}
		if text == "" && strings.TrimSpace(cfg.AIGCNotice.Audio) == "" {
			return fmt.Errorf("voiceai.aigc_notice requires text or audio")
		}
		if len(cfg.AIGCNotice.Audio) > 1024 {
			return fmt.Errorf("voiceai.aigc_notice.audio path must not exceed 1024 bytes")
		}
		if strings.ContainsAny(cfg.AIGCNotice.Audio, "\x00") {
			return fmt.Errorf("voiceai.aigc_notice.audio contains an invalid character")
		}
	}
	for name, value := range cfg.Headers {
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "\r\n") {
			return fmt.Errorf("voiceai.headers contains an invalid header name")
		}
		if strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("voiceai.headers[%s] contains a newline", name)
		}
	}
	return nil
}

// maxVoiceAIGCNoticeTextBytes bounds the opening AI notice forwarded to the
// voice backend in the start message.
const maxVoiceAIGCNoticeTextBytes = 512

// validateVoiceAITargetPolicy checks a dial or transfer allowlist and its
// optional rolling-window rate limit.
func validateVoiceAITargetPolicy(prefix string, allowlist []string, rateLimit int, rateWindow time.Duration) error {
	for i, pattern := range allowlist {
		trimmed := strings.TrimSpace(pattern)
		if trimmed == "" {
			return fmt.Errorf("%s.allowlist[%d] must not be blank", prefix, i)
		}
		if len(trimmed) > 256 || strings.ContainsAny(trimmed, "\r\n\x00") {
			return fmt.Errorf("%s.allowlist[%d] is not a valid target pattern", prefix, i)
		}
		if _, err := path.Match(strings.ToLower(trimmed), ""); err != nil {
			return fmt.Errorf("%s.allowlist[%d] is not a valid glob pattern", prefix, i)
		}
	}
	if rateLimit < 0 || rateLimit > 10000 {
		return fmt.Errorf("%s.rate_limit must be between 0 and 10000", prefix)
	}
	if rateWindow != 0 && (rateWindow < time.Second || rateWindow > 24*time.Hour) {
		return fmt.Errorf("%s.rate_window must be between 1s and 24h", prefix)
	}
	return nil
}

// ValidateVoiceAIRecordingStorage checks the selected call-recording backend.
func ValidateVoiceAIRecordingStorage(cfg VoiceAIConfig, s3 S3Config) error {
	if !cfg.Enabled || !cfg.Recording.Enabled {
		return nil
	}
	if strings.ToLower(strings.TrimSpace(cfg.Recording.Storage)) != "s3" {
		return nil
	}
	if err := ValidateS3Config(s3); err != nil {
		return fmt.Errorf("voiceai.recording.storage: %w", err)
	}
	return nil
}

// ValidateRecordConfig checks recording-specific values without requiring a
// complete root configuration. Empty and zero max_size values disable size
// rotation; otherwise the value is a non-negative decimal byte count with an
// optional B, KB, MB, or GB suffix.
// ValidateHLSSubtitlesConfig checks the optional WebVTT subtitle rendition.
// Disabled subtitles accept zero values so a staged configuration remains
// loadable.
func ValidateHLSSubtitlesConfig(cfg HLSSubtitleConfig) error {
	if !cfg.Enabled {
		if cfg.Bridge.Enabled {
			return fmt.Errorf("http_stream.subtitles.bridge.enabled requires http_stream.subtitles.enabled")
		}
		return nil
	}
	if cfg.MaxCues < 1 || cfg.MaxCues > 100000 {
		return fmt.Errorf("http_stream.subtitles.max_cues must be between 1 and 100000")
	}
	if cfg.MaxTextBytes < 16 || cfg.MaxTextBytes > 65536 {
		return fmt.Errorf("http_stream.subtitles.max_text_bytes must be between 16 and 65536")
	}
	if cfg.MaxCuesPerRequest < 1 || cfg.MaxCuesPerRequest > cfg.MaxCues {
		return fmt.Errorf("http_stream.subtitles.max_cues_per_request must be between 1 and http_stream.subtitles.max_cues")
	}
	if cfg.MaxLanguages < 1 || cfg.MaxLanguages > 64 {
		return fmt.Errorf("http_stream.subtitles.max_languages must be between 1 and 64")
	}
	if err := validateStreamBridgePattern("http_stream.subtitles.bridge", cfg.Bridge.Enabled, cfg.Bridge.StreamPattern); err != nil {
		return err
	}
	return validateHLSBurnInConfig(cfg.BurnIn)
}

// validateStreamBridgePattern checks an optional bridge stream glob. An empty
// pattern matches every stream, matching the transcript module convention.
func validateStreamBridgePattern(prefix string, enabled bool, pattern string) error {
	if !enabled && pattern == "" {
		return nil
	}
	if len(pattern) > 256 {
		return fmt.Errorf("%s.stream_pattern must not exceed 256 bytes", prefix)
	}
	trimmed := strings.TrimSpace(pattern)
	if trimmed == "" || trimmed == "*" {
		return nil
	}
	if _, err := path.Match(trimmed, "probe"); err != nil {
		return fmt.Errorf("%s.stream_pattern must be a valid glob pattern", prefix)
	}
	return nil
}

// validateHLSBurnInConfig checks the optional burned-in subtitle rendition.
// Disabled burn-in accepts zero values so a staged configuration stays
// loadable.
func validateHLSBurnInConfig(cfg HLSBurnInConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if cfg.Workers < 1 || cfg.Workers > 16 {
		return fmt.Errorf("http_stream.subtitles.burn_in.workers must be between 1 and 16")
	}
	if !validX264Preset(cfg.Preset) {
		return fmt.Errorf("http_stream.subtitles.burn_in.preset must be one of ultrafast, superfast, veryfast, faster, fast, medium, slow, slower, veryslow, placebo")
	}
	if cfg.CRF < 1 || cfg.CRF > 51 {
		return fmt.Errorf("http_stream.subtitles.burn_in.crf must be between 1 and 51")
	}
	if err := validateBurnInAudioBitrate(cfg.AudioBitrate); err != nil {
		return fmt.Errorf("http_stream.subtitles.burn_in.audio_bitrate %w", err)
	}
	if cfg.ForceStyle != "" {
		if len(cfg.ForceStyle) > 512 {
			return fmt.Errorf("http_stream.subtitles.burn_in.force_style must not exceed 512 bytes")
		}
		if strings.ContainsAny(cfg.ForceStyle, "\r\n") {
			return fmt.Errorf("http_stream.subtitles.burn_in.force_style must be a single line")
		}
	}
	if cfg.Timeout < time.Second || cfg.Timeout > 5*time.Minute {
		return fmt.Errorf("http_stream.subtitles.burn_in.timeout must be between 1s and 5m")
	}
	if cfg.CacheSegments < 1 || cfg.CacheSegments > 256 {
		return fmt.Errorf("http_stream.subtitles.burn_in.cache_segments must be between 1 and 256")
	}
	if cfg.CacheBytes < 1<<20 || cfg.CacheBytes > 1<<30 {
		return fmt.Errorf("http_stream.subtitles.burn_in.cache_bytes must be between 1048576 and 1073741824")
	}
	if cfg.MaxSegmentBytes < 1<<20 || cfg.MaxSegmentBytes > 1<<30 {
		return fmt.Errorf("http_stream.subtitles.burn_in.max_segment_bytes must be between 1048576 and 1073741824")
	}
	return nil
}

func validX264Preset(preset string) bool {
	switch preset {
	case "ultrafast", "superfast", "veryfast", "faster", "fast",
		"medium", "slow", "slower", "veryslow", "placebo":
		return true
	default:
		return false
	}
}

func validateBurnInAudioBitrate(value string) error {
	trimmed := strings.TrimSpace(value)
	multiplier := 1
	if strings.HasSuffix(trimmed, "k") || strings.HasSuffix(trimmed, "K") {
		multiplier = 1000
		trimmed = trimmed[:len(trimmed)-1]
	}
	bits, err := strconv.Atoi(trimmed)
	if err != nil || bits <= 0 {
		return fmt.Errorf("must be a bitrate such as 128k")
	}
	total := bits * multiplier
	if total < 32000 || total > 512000 {
		return fmt.Errorf("must be between 32k and 512k")
	}
	return nil
}

// ValidateHLSMetadataConfig checks the optional emsg timed metadata channel.
// Disabled metadata accepts zero values so a staged configuration remains
// loadable.
func ValidateHLSMetadataConfig(cfg HLSMetadataConfig) error {
	if !cfg.Enabled {
		if cfg.Bridge.Enabled {
			return fmt.Errorf("http_stream.metadata.bridge.enabled requires http_stream.metadata.enabled")
		}
		return nil
	}
	if cfg.MaxEvents < 1 || cfg.MaxEvents > 100000 {
		return fmt.Errorf("http_stream.metadata.max_events must be between 1 and 100000")
	}
	if cfg.MaxEventBytes < 16 || cfg.MaxEventBytes > 65536 {
		return fmt.Errorf("http_stream.metadata.max_event_bytes must be between 16 and 65536")
	}
	if cfg.MaxEventsPerRequest < 1 || cfg.MaxEventsPerRequest > cfg.MaxEvents {
		return fmt.Errorf("http_stream.metadata.max_events_per_request must be between 1 and http_stream.metadata.max_events")
	}
	if err := validateStreamBridgePattern("http_stream.metadata.bridge", cfg.Bridge.Enabled, cfg.Bridge.StreamPattern); err != nil {
		return err
	}
	if cfg.Bridge.Enabled {
		if len(cfg.Bridge.EventTypes) > 64 {
			return fmt.Errorf("http_stream.metadata.bridge.event_types must contain at most 64 entries")
		}
		for _, eventType := range cfg.Bridge.EventTypes {
			trimmed := strings.TrimSpace(eventType)
			if trimmed == "" || len(trimmed) > 64 {
				return fmt.Errorf("http_stream.metadata.bridge.event_types entries must be 1 to 64 bytes")
			}
		}
	}
	return nil
}

// ValidateHLSDubsConfig checks the optional AI-dubbed companion audio
// renditions. Disabled dubs accept zero values so a staged configuration
// remains loadable.
func ValidateHLSDubsConfig(cfg HLSDubConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if cfg.Suffix == "" || len(cfg.Suffix) > 32 {
		return fmt.Errorf("http_stream.dubs.suffix must be 1 to 32 bytes")
	}
	for _, r := range cfg.Suffix {
		if r <= 0x20 || r >= 0x7F || r == '/' {
			return fmt.Errorf("http_stream.dubs.suffix must not contain whitespace, control characters, or '/'")
		}
	}
	if cfg.MaxRenditions < 1 || cfg.MaxRenditions > 32 {
		return fmt.Errorf("http_stream.dubs.max_renditions must be between 1 and 32")
	}
	return nil
}

func ValidateRecordConfig(cfg RecordConfig) error {
	switch format := strings.ToLower(strings.TrimSpace(cfg.Format)); format {
	case "", "flv", "fmp4", "mp4", "ts", "hls":
	default:
		return fmt.Errorf("record.format must be flv, fmp4, mp4, ts, or hls")
	}
	if cfg.Path != "" {
		if _, err := ResolveUserPath(cfg.Path); err != nil {
			return fmt.Errorf("record.path: %w", err)
		}
	}
	if cfg.Segment.MaxSize == "" {
		return nil
	}
	if _, err := ParseByteSize(cfg.Segment.MaxSize); err != nil {
		return fmt.Errorf("record.segment.max_size: %w", err)
	}
	return nil
}

// ValidateRecordStorage checks the selected recording backend. Disabled
// recording accepts any value so a staged configuration stays loadable.
func ValidateRecordStorage(cfg RecordConfig, s3 S3Config) error {
	if !cfg.Enabled {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Storage)) {
	case "", "local":
		return nil
	case "s3":
		if err := ValidateS3Config(s3); err != nil {
			return fmt.Errorf("record.storage: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("record.storage must be local or s3")
	}
}

// Replay share link TTL bounds. A zero configured value falls back to the
// default, which is one day for links and seven days for the maximum.
const (
	MinRecordShareTTL        = 30 * time.Second
	DefaultRecordShareTTL    = 24 * time.Hour
	DefaultRecordShareMaxTTL = 7 * 24 * time.Hour
	MaxRecordShareTTL        = 365 * 24 * time.Hour
)

// ValidateRecordShare checks the public replay share link settings. Disabled
// sharing accepts any values so a staged configuration stays loadable.
func ValidateRecordShare(cfg RecordShareConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if strings.TrimSpace(cfg.Secret) == "" {
		return fmt.Errorf("record.share.secret must not be blank when replay sharing is enabled")
	}
	maxTTL := cfg.MaxTTL
	if maxTTL == 0 {
		maxTTL = DefaultRecordShareMaxTTL
	}
	if maxTTL < MinRecordShareTTL || maxTTL > MaxRecordShareTTL {
		return fmt.Errorf("record.share.max_ttl must be between %s and %s", MinRecordShareTTL, MaxRecordShareTTL)
	}
	defaultTTL := cfg.DefaultTTL
	if defaultTTL == 0 {
		defaultTTL = DefaultRecordShareTTL
	}
	if defaultTTL < MinRecordShareTTL || defaultTTL > maxTTL {
		return fmt.Errorf("record.share.default_ttl must be between %s and record.share.max_ttl", MinRecordShareTTL)
	}
	return nil
}

// ValidateDVRStorage checks the selected DVR segment backend. Disabled DVR
// accepts any value so a staged configuration stays loadable.
func ValidateDVRStorage(cfg DVRConfig, s3 S3Config) error {
	if !cfg.Enabled {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Storage)) {
	case "", "local":
		return nil
	case "s3":
		if err := ValidateS3Config(s3); err != nil {
			return fmt.Errorf("dvr.storage: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("dvr.storage must be local or s3")
	}
}

// NormalizeS3Config applies the shared defaults for the S3 backend.
func NormalizeS3Config(cfg S3Config) S3Config {
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	cfg.Bucket = strings.TrimSpace(cfg.Bucket)
	cfg.Prefix = strings.Trim(strings.TrimSpace(cfg.Prefix), "/")
	if region := strings.TrimSpace(cfg.Region); region == "" {
		cfg.Region = "us-east-1"
	} else {
		cfg.Region = region
	}
	if access := strings.TrimSpace(cfg.AccessKeyEnv); access == "" {
		cfg.AccessKeyEnv = "AWS_ACCESS_KEY_ID"
	} else {
		cfg.AccessKeyEnv = access
	}
	if secret := strings.TrimSpace(cfg.SecretKeyEnv); secret == "" {
		cfg.SecretKeyEnv = "AWS_SECRET_ACCESS_KEY"
	} else {
		cfg.SecretKeyEnv = secret
	}
	if token := strings.TrimSpace(cfg.SessionTokenEnv); token == "" {
		cfg.SessionTokenEnv = "AWS_SESSION_TOKEN"
	} else {
		cfg.SessionTokenEnv = token
	}
	return cfg
}

// ValidateS3Config checks an S3-compatible backend. Credentials are resolved
// from the named environment variables when the backend is constructed.
func ValidateS3Config(cfg S3Config) error {
	cfg = NormalizeS3Config(cfg)
	if cfg.Bucket == "" {
		return fmt.Errorf("storage.s3.bucket is required for the s3 backend")
	}
	if strings.ContainsAny(cfg.Bucket, "/\\ \t") {
		return fmt.Errorf("storage.s3.bucket must be a bucket name without separators")
	}
	if strings.Contains(cfg.Prefix, "..") || strings.ContainsAny(cfg.Prefix, " \t") {
		return fmt.Errorf("storage.s3.prefix must be a clean key prefix")
	}
	if cfg.AccessKeyEnv == "" || cfg.SecretKeyEnv == "" {
		return fmt.Errorf("storage.s3.access_key_env and storage.s3.secret_key_env must not be blank")
	}
	if cfg.Endpoint != "" {
		value := cfg.Endpoint
		if !strings.Contains(value, "://") {
			value = "https://" + value
		}
		parsed, err := url.Parse(value)
		if err != nil || parsed.Host == "" || (parsed.Path != "" && parsed.Path != "/") {
			return fmt.Errorf("storage.s3.endpoint must be a host[:port] or URL without a path")
		}
	}
	return nil
}

// ValidateCaptureStorage checks the selected capture artifact backend.
// Disabled capture accepts any value so a staged configuration stays loadable.
func ValidateCaptureStorage(cfg CaptureConfig, s3 S3Config) error {
	if !cfg.Enabled {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Storage)) {
	case "", "local":
		return nil
	case "s3":
		if err := ValidateS3Config(s3); err != nil {
			return fmt.Errorf("capture.storage: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("capture.storage must be local or s3")
	}
}

// ValidateCaptureConfig checks the optional on-demand capture API. Disabled
// capture accepts any values so a staged configuration remains loadable;
// enabling it requires a usable output directory and bounded jobs.
func ValidateCaptureConfig(cfg CaptureConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if strings.TrimSpace(cfg.StreamPattern) == "" {
		return fmt.Errorf("capture.stream_pattern must not be blank")
	}
	if strings.TrimSpace(cfg.FFmpegPath) == "" {
		return fmt.Errorf("capture.ffmpeg_path must not be blank")
	}
	outputDir := strings.TrimSpace(cfg.OutputDir)
	if outputDir == "" {
		return fmt.Errorf("capture.output_dir must not be blank")
	}
	resolved, err := ResolveUserPath(outputDir)
	if err != nil {
		return fmt.Errorf("capture.output_dir: %w", err)
	}
	if resolved == "" || filepath.Clean(resolved) == "." {
		return fmt.Errorf("capture.output_dir must name a directory")
	}
	if cfg.SnapshotTimeout <= 0 || cfg.SnapshotTimeout > 5*time.Minute {
		return fmt.Errorf("capture.snapshot_timeout must be greater than zero and at most 5m")
	}
	if cfg.ClipTimeout <= 0 || cfg.ClipTimeout > 30*time.Minute {
		return fmt.Errorf("capture.clip_timeout must be greater than zero and at most 30m")
	}
	if cfg.DefaultClipDuration <= 0 || cfg.MaxClipDuration <= 0 {
		return fmt.Errorf("capture.default_clip_duration and capture.max_clip_duration must be greater than zero")
	}
	if cfg.DefaultClipDuration > cfg.MaxClipDuration {
		return fmt.Errorf("capture.default_clip_duration must not exceed capture.max_clip_duration")
	}
	if cfg.MaxClipDuration > 10*time.Minute {
		return fmt.Errorf("capture.max_clip_duration must be at most 10m")
	}
	if cfg.MaxConcurrent < 1 || cfg.MaxConcurrent > 32 {
		return fmt.Errorf("capture.max_concurrent must be between 1 and 32")
	}
	if cfg.QueueSize < 0 || cfg.QueueSize > 1024 {
		return fmt.Errorf("capture.queue_size must be between 0 and 1024")
	}
	if cfg.MaxArtifacts < 1 || cfg.MaxArtifacts > 100000 {
		return fmt.Errorf("capture.max_artifacts must be between 1 and 100000")
	}
	if cfg.Retention <= 0 {
		return fmt.Errorf("capture.retention must be greater than zero")
	}
	if cfg.MaxArtifactBytes < 1<<10 || cfg.MaxArtifactBytes > 1<<30 {
		return fmt.Errorf("capture.max_artifact_bytes must be between 1024 and 1073741824")
	}
	return nil
}

// ResolveUserPath expands environment variables and a leading ~/ to the
// current process user's home directory. Named-user paths such as ~alice are
// rejected because their meaning is host-dependent and could silently write
// recordings outside the operator's intended storage root.
func ResolveUserPath(value string) (string, error) {
	value = os.ExpandEnv(value)
	if value == "" {
		return value, nil
	}
	if value != "~" && !strings.HasPrefix(value, "~/") && !strings.HasPrefix(value, `~\`) {
		if strings.HasPrefix(value, "~") {
			return "", fmt.Errorf("named-user paths are not supported; use ~/... or an absolute path")
		}
		return value, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || filepath.Clean(home) == "." {
		if err == nil {
			err = fmt.Errorf("home directory is unavailable")
		}
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	if value == "~" {
		return filepath.Clean(home), nil
	}
	rel := strings.TrimLeft(value[2:], `/\`)
	return filepath.Join(home, rel), nil
}

// ParseByteSize parses a decimal byte count with an optional binary suffix.
func ParseByteSize(value string) (int64, error) {
	value = strings.TrimSpace(strings.ToUpper(value))
	if value == "" {
		return 0, nil
	}

	multiplier := int64(1)
	switch {
	case strings.HasSuffix(value, "GB"):
		value = strings.TrimSuffix(value, "GB")
		multiplier = 1024 * 1024 * 1024
	case strings.HasSuffix(value, "MB"):
		value = strings.TrimSuffix(value, "MB")
		multiplier = 1024 * 1024
	case strings.HasSuffix(value, "KB"):
		value = strings.TrimSuffix(value, "KB")
		multiplier = 1024
	case strings.HasSuffix(value, "B"):
		value = strings.TrimSuffix(value, "B")
	}
	if value == "" {
		return 0, fmt.Errorf("must contain decimal digits")
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return 0, fmt.Errorf("must be a non-negative integer with optional B, KB, MB, or GB suffix")
		}
	}
	n, err := strconv.ParseInt(value, 10, 63)
	if err != nil || n > (1<<63-1)/multiplier {
		return 0, fmt.Errorf("is too large")
	}
	return n * multiplier, nil
}

// ValidateQuotaConfig checks tenant quota invariants. Names must be unique,
// stream patterns must be valid globs, and limits must be non-negative. A zero
// window selects the built-in default; positive windows are bounded.
func ValidateQuotaConfig(cfg QuotaConfig) error {
	if err := validateQuotaPersistConfig(cfg.Persist); err != nil {
		return err
	}
	if cfg.Window != 0 && (cfg.Window < time.Minute || cfg.Window > 24*time.Hour) {
		return fmt.Errorf("quota.window must be between 1m and 24h")
	}
	seen := make(map[string]struct{}, len(cfg.Tenants))
	for i, tenant := range cfg.Tenants {
		name := strings.TrimSpace(tenant.Name)
		if name == "" {
			return fmt.Errorf("quota.tenants[%d].name must not be empty", i)
		}
		if name != tenant.Name {
			return fmt.Errorf("quota.tenants[%d].name must not contain surrounding whitespace", i)
		}
		if len(name) > 64 {
			return fmt.Errorf("quota.tenants[%d].name must be at most 64 bytes", i)
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("quota.tenants contains a duplicate name %q", name)
		}
		seen[name] = struct{}{}
		pattern := strings.TrimSpace(tenant.StreamPattern)
		if pattern == "" {
			return fmt.Errorf("quota.tenants[%d].stream_pattern must not be empty", i)
		}
		if _, err := path.Match(pattern, "stream"); err != nil {
			return fmt.Errorf("quota.tenants[%d].stream_pattern must be a valid glob", i)
		}
		if tenant.MaxPublishers < 0 || tenant.MaxSubscribers < 0 || tenant.MaxAnalyzeSessions < 0 || tenant.MaxVoiceCalls < 0 || tenant.MaxRestreamDestinations < 0 {
			return fmt.Errorf("quota.tenants[%d] limits must not be negative", i)
		}
		if tenant.MaxCaptureBytes < 0 {
			return fmt.Errorf("quota.tenants[%d].max_capture_bytes must not be negative", i)
		}
	}
	return nil
}

func validateQuotaPersistConfig(cfg QuotaPersistConfig) error {
	if cfg.Path != "" {
		if err := validateStateFilePath("quota.persist.path", cfg.Path); err != nil {
			return err
		}
	}
	if cfg.Enabled && strings.TrimSpace(cfg.Path) == "" {
		return fmt.Errorf("quota.persist.path must be set when quota.persist.enabled is true")
	}
	if cfg.Interval != 0 && (cfg.Interval < time.Second || cfg.Interval > time.Hour) {
		return fmt.Errorf("quota.persist.interval must be between 1s and 1h")
	}
	return nil
}

func validAPIRole(role string) bool {
	switch role {
	case "viewer", "operator", "admin":
		return true
	default:
		return false
	}
}
