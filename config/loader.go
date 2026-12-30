package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/pkg/tracing"
	"gopkg.in/yaml.v3"
)

// Load reads and parses a YAML config file, expanding environment variables.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config file: %w", err)
	}

	// Expand ${ENV_VAR} patterns
	expanded := os.ExpandEnv(string(data))
	if err := ValidateRemovedSettings([]byte(expanded)); err != nil {
		return nil, err
	}

	cfg := defaults()
	if err := yaml.Unmarshal([]byte(expanded), cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	normalize(cfg)
	if err := Validate(cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}

// ValidateRemovedSettings rejects configuration keys that are no longer
// supported while leaving unrelated unknown fields compatible.
func ValidateRemovedSettings(data []byte) error {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}
	if len(document.Content) == 0 {
		return nil
	}

	path := []string{"stream", "audio_cache_ms"}
	if yamlMappingContainsPath(document.Content[0], path, make(map[yamlTraversalState]bool)) {
		return errors.New("stream.audio_cache_ms has been removed; audio is interleaved in the GOP cache")
	}
	return nil
}

type yamlTraversalState struct {
	node      *yaml.Node
	pathDepth int
}

func yamlMappingContainsPath(node *yaml.Node, path []string, active map[yamlTraversalState]bool) bool {
	return yamlMappingContainsPathMemo(node, path, active, make(map[yamlTraversalState]bool))
}

func yamlMappingContainsPathMemo(
	node *yaml.Node,
	path []string,
	active map[yamlTraversalState]bool,
	completed map[yamlTraversalState]bool,
) (found bool) {
	node = dereferenceYAMLAlias(node)
	if node == nil || node.Kind != yaml.MappingNode || len(path) == 0 {
		return false
	}

	state := yamlTraversalState{node: node, pathDepth: len(path)}
	if found, ok := completed[state]; ok {
		return found
	}
	if active[state] {
		return false
	}
	active[state] = true
	defer delete(active, state)
	defer func() {
		completed[state] = found
	}()

	for i := 0; i+1 < len(node.Content); i += 2 {
		key := dereferenceYAMLAlias(node.Content[i])
		if key != nil && key.Kind == yaml.ScalarNode && key.Value == path[0] {
			if len(path) == 1 || yamlMappingContainsPathMemo(node.Content[i+1], path[1:], active, completed) {
				return true
			}
		}
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if isYAMLMergeKey(node.Content[i]) && yamlMergeContainsPath(node.Content[i+1], path, active, completed) {
			return true
		}
	}
	return false
}

func yamlMergeContainsPath(
	node *yaml.Node,
	path []string,
	active map[yamlTraversalState]bool,
	completed map[yamlTraversalState]bool,
) (found bool) {
	node = dereferenceYAMLAlias(node)
	if node == nil {
		return false
	}
	if node.Kind == yaml.MappingNode {
		return yamlMappingContainsPathMemo(node, path, active, completed)
	}
	if node.Kind != yaml.SequenceNode {
		return false
	}

	state := yamlTraversalState{node: node, pathDepth: len(path)}
	if found, ok := completed[state]; ok {
		return found
	}
	if active[state] {
		return false
	}
	active[state] = true
	defer delete(active, state)
	defer func() {
		completed[state] = found
	}()
	for _, child := range node.Content {
		if yamlMergeContainsPath(child, path, active, completed) {
			return true
		}
	}
	return false
}

func isYAMLMergeKey(node *yaml.Node) bool {
	return node != nil && node.Kind == yaml.ScalarNode && node.Value == "<<" &&
		(node.Tag == "" || node.Tag == "!" || node.ShortTag() == "!!merge")
}

func dereferenceYAMLAlias(node *yaml.Node) *yaml.Node {
	seen := make(map[*yaml.Node]bool)
	for node != nil && node.Kind == yaml.AliasNode {
		if seen[node] {
			return nil
		}
		seen[node] = true
		node = node.Alias
	}
	return node
}

// defaults returns a Config with sensible default values.
func defaults() *Config {
	return &Config{
		Server: ServerConfig{
			Name:      "liveforge",
			LogLevel:  "info",
			LogFormat: "text",
		},
		RTMP: RTMPConfig{
			Listen:    ":1935",
			ChunkSize: 4096,
		},
		RTSP: RTSPConfig{
			Listen:       ":554",
			RTPPortRange: []int{10000, 20000},
		},
		HTTP: HTTPConfig{
			Listen: ":8080",
			CORS:   true,
			LLHLS: LLHLSConfig{
				PartDuration:    0.2,
				SegmentDuration: 1.0,
				SegmentCount:    4,
				Container:       "fmp4",
			},
			Subtitles: HLSSubtitleConfig{
				MaxCues:           512,
				MaxTextBytes:      2048,
				MaxCuesPerRequest: 32,
				MaxLanguages:      8,
				BurnIn: HLSBurnInConfig{
					FFmpegPath:      "ffmpeg",
					Workers:         2,
					Preset:          "veryfast",
					CRF:             23,
					AudioBitrate:    "128k",
					Timeout:         30 * time.Second,
					CacheSegments:   16,
					CacheBytes:      64 << 20,
					MaxSegmentBytes: 64 << 20,
				},
			},
			Metadata: HLSMetadataConfig{
				MaxEvents:           256,
				MaxEventBytes:       4096,
				MaxEventsPerRequest: 32,
			},
			Dubs: HLSDubConfig{
				Suffix:        "@dub-",
				MaxRenditions: 8,
			},
		},
		WS: WSConfig{
			Enabled: true,
			Path:    "/ws/{stream}.{format}",
		},
		WebRTC: WebRTCConfig{
			Listen:       ":8443",
			UDPPortRange: []int{20000, 30000},
			GCC: GCCConfig{
				Enabled:        true,
				InitialBitrate: 2_000_000,
				MinBitrate:     100_000,
				MaxBitrate:     10_000_000,
			},
		},
		SRT: SRTConfig{
			Listen:  ":6000",
			Latency: 120,
		},
		SIP: SIPConfig{
			Listen:    ":5060",
			Transport: []string{"udp", "tcp"},
			Gateway:   SIPGatewayConfig{MaxLabSessions: 16},
		},
		Stream: StreamConfig{
			GOPCache:            true,
			GOPCacheNum:         1,
			GOPCacheMaxFrames:   DefaultGOPCacheMaxFrames,
			GOPCacheMaxDuration: 10 * time.Second,
			GOPCacheMaxBytes:    32 * 1024 * 1024,
			RingBufferSize:      1024,
			SlowConsumer: SlowConsumerConfig{
				Enabled:          true,
				LagWarnRatio:     0.5,
				LagDropRatio:     0.75,
				LagCriticalRatio: 0.9,
				LagRecoverRatio:  0.5,
				EWMAAlpha:        0.3,
				SendTimeRatio:    2.0,
			},
			Feedback: FeedbackConfig{
				DefaultMode: "auto",
				AutoThresholds: AutoThresholdsConfig{
					PassthroughMax: 1,
					AggregateMax:   5,
				},
			},
		},
		Limits: LimitsConfig{
			RateLimit: RateLimitConfig{
				Rate:  50,
				Burst: 100,
			},
		},
		API: APIConfig{
			Listen: ":8090",
			Auth: APIAuthConfig{
				APIKeys: APIKeysConfig{MaxKeys: 100},
				MFA:     MFAConfig{Issuer: "LiveForge", RecoveryCodes: 8},
				OIDC: OIDCConfig{
					Scopes:        []string{"openid", "profile", "email"},
					UsernameClaim: "preferred_username",
					RoleClaim:     "roles",
					DefaultRole:   "viewer",
					SessionTTL:    12 * time.Hour,
				},
			},
			Audit: AuditConfig{MaxEntries: 1000, MaxBytes: DefaultAuditMaxBytes, SIEM: AuditSIEMConfig{
				Network:   DefaultAuditSIEMNetwork,
				Format:    DefaultAuditSIEMFormat,
				Timeout:   DefaultAuditSIEMTimeout,
				QueueSize: DefaultAuditSIEMQueueSize,
			}},
		},
		Metrics: MetricsConfig{
			Listen:            ":9090",
			Path:              "/metrics",
			StreamDetailLimit: 100,
		},
		Tracing: TracingConfig{
			Endpoint:    tracing.DefaultEndpoint,
			ServiceName: tracing.DefaultServiceName,
			SampleRatio: 1,
		},
		Runtime: RuntimeConfig{
			Source:       "file",
			PollInterval: 30 * time.Second,
			LoadTimeout:  10 * time.Second,
			File:         RuntimeFileSourceConfig{MaxBytes: DefaultRuntimeSourceMaxBytes},
			HTTP:         RuntimeHTTPSourceConfig{MaxBytes: DefaultRuntimeSourceMaxBytes},
			Consul:       RuntimeConsulSourceConfig{MaxBytes: DefaultRuntimeSourceMaxBytes},
			Redis:        RuntimeRedisSourceConfig{MaxBytes: DefaultRuntimeSourceMaxBytes},
		},
		Record: RecordConfig{Format: "fmp4"},
		Storage: StorageConfig{
			S3: S3Config{
				Region:          "us-east-1",
				AccessKeyEnv:    "AWS_ACCESS_KEY_ID",     // #nosec G101 -- environment variable name, not a credential.
				SecretKeyEnv:    "AWS_SECRET_ACCESS_KEY", // #nosec G101 -- environment variable name, not a credential.
				SessionTokenEnv: "AWS_SESSION_TOKEN",
				PathStyle:       true,
			},
		},
		Capture: CaptureConfig{
			Storage:             "local",
			StreamPattern:       "*",
			FFmpegPath:          "ffmpeg",
			OutputDir:           "./captures",
			SnapshotTimeout:     10 * time.Second,
			ClipTimeout:         2 * time.Minute,
			DefaultClipDuration: 10 * time.Second,
			MaxClipDuration:     60 * time.Second,
			MaxConcurrent:       2,
			QueueSize:           4,
			MaxArtifacts:        256,
			Retention:           24 * time.Hour,
			MaxArtifactBytes:    256 << 20,
		},
		Highlight: HighlightConfig{
			StreamPattern: "*",
			Events:        []string{"analysis", "moderation", "alarm"},
			PreRoll:       5 * time.Second,
			PostRoll:      5 * time.Second,
			Duration:      10 * time.Second,
			MaxClip:       60 * time.Second,
			Rewind:        true,
			Cooldown:      30 * time.Second,
			Workers:       2,
			QueueSize:     16,
			Timeout:       2 * time.Minute,
			MaxHighlights: 256,
			Retention:     24 * time.Hour,
		},
		Chat: ChatConfig{
			StreamPattern:       "*",
			Access:              "open",
			MaxMessageBytes:     500,
			MaxNameBytes:        32,
			HistorySize:         100,
			MaxStreams:          1024,
			MaxClientsPerStream: 1000,
			RateLimit:           1,
			Burst:               5,
			Moderation: ChatModerationConfig{
				Timeout:  2 * time.Second,
				FailOpen: true,
			},
		},
		Analyze: AnalyzeConfig{
			Mode:                 "jobs",
			StreamPattern:        "*",
			ClusterDedup:         true,
			Interval:             2 * time.Second,
			Timeout:              10 * time.Second,
			QueueSize:            8,
			Workers:              2,
			MaxJobBytes:          4 << 20,
			MaxFrames:            600,
			Video:                true,
			Audio:                true,
			Sampling:             AnalyzeSamplingAll,
			Format:               AnalyzeFormatRaw,
			AudioFormat:          AnalyzeAudioFormatRaw,
			VADThresholdDB:       DefaultAnalyzeVADThresholdDB,
			FFmpegPath:           DefaultAnalyzeFFmpegPath,
			MaxSessionsPerStream: DefaultAnalyzeMaxSessionsPerStream,
			Triggers: AnalyzeTriggerConfig{
				Events:   []string{"alarm", "moderation"},
				Backend:  DefaultAnalyzeBackend,
				Duration: DefaultAnalyzeTriggerDuration,
				Cooldown: DefaultAnalyzeTriggerCooldown,
			},
		},
		Moderation: ModerationConfig{
			StreamPattern: "*",
			Cooldown:      30 * time.Second,
			HistorySize:   256,
		},
		Transcript: TranscriptConfig{
			StreamPattern:         "*",
			FromAnalysis:          true,
			MaxSegments:           2000,
			MaxBytes:              1 << 20,
			MaxTextBytes:          4096,
			MaxSegmentsPerRequest: 32,
			Retention:             time.Hour,
			MaxStreams:            512,
		},
		AlarmEnrich: AlarmEnrichConfig{
			StreamPattern:   "*",
			Snapshot:        true,
			ClipDuration:    10 * time.Second,
			Timeout:         30 * time.Second,
			Workers:         2,
			QueueSize:       8,
			MaxRecentEvents: 5,
			Broadcast: AlarmEnrichBroadcastConfig{
				Cooldown: 30 * time.Second,
			},
		},
		VoiceAI: VoiceAIConfig{
			Protocol:        "liveforge",
			SampleRate:      8000,
			StreamPattern:   "*",
			QueueSize:       32,
			MaxMessageBytes: 64 << 10,
			Timeout:         10 * time.Second,
			Reconnect:       true,
			ReconnectMax:    30 * time.Second,
			Outbound: VoiceAIOutboundConfig{
				StreamPrefix: "sip/voiceai",
				RateWindow:   time.Minute,
			},
			Transfer: VoiceAITransferConfig{
				RateWindow: time.Minute,
			},
			VAD: VoiceAIVADConfig{
				ThresholdDB: -35,
				MinSpeechMS: 200,
				HangoverMS:  300,
				BargeIn:     true,
			},
			Recording: VoiceAIRecordingConfig{
				Dir:         "./voiceai-recordings",
				Storage:     "local",
				Retention:   24 * time.Hour,
				MaxDuration: time.Hour,
			},
			Transcribe: VoiceAITranscribeConfig{
				Timeout: 60 * time.Second,
			},
			AIGCNotice: VoiceAIAIGCNoticeConfig{
				Text: "This call is handled by an AI assistant.",
			},
		},
		Quota: QuotaConfig{
			Window:  time.Hour,
			Scope:   QuotaScopeLocal,
			Persist: QuotaPersistConfig{Interval: 30 * time.Second},
		},
		Billing: BillingConfig{
			Currency: BillingDefaultCurrency,
			Timezone: BillingDefaultTimezone,
			Persist:  BillingPersistConfig{Interval: BillingDefaultPersistInterval},
		},
		Privacy: PrivacyConfig{
			Redaction: PrivacyRedactionConfig{
				Enabled:  true,
				Patterns: []string{"email", "credit_card", "phone"},
			},
			Consent: PrivacyConsentConfig{Default: "allow"},
		},
		AIGC: AIGCConfig{
			StreamPattern: "*",
			ImplicitSEI:   true,
			SEIInterval:   2 * time.Second,
			PublishParams: true,
			Format:        AIGCFormatLiveForge,
		},
		DVR: DVRConfig{
			Listen:          ":8070",
			Path:            "./dvr/{stream_key}",
			Window:          2 * time.Hour,
			SegmentDuration: 6 * time.Second,
			CleanupInterval: 30 * time.Second,
		},
		Restream: RestreamConfig{
			StreamPattern:            "*",
			RetryInterval:            2 * time.Second,
			RetryMaxInterval:         30 * time.Second,
			MaxDestinationsPerStream: 8,
			SRT: ClusterSRTConfig{
				Latency:  120 * time.Millisecond,
				PBKeyLen: 16,
			},
		},
		Playout: PlayoutConfig{
			MediaDir:       PlayoutDefaultMediaDir,
			FFmpegPath:     PlayoutDefaultFFmpegPath,
			PublishBaseURL: PlayoutDefaultPublishBaseURL,
			RestartDelay:   PlayoutDefaultRestartDelay,
			EPGWindow:      PlayoutDefaultEPGWindow,
		},
		GB28181: GB28181Config{
			MaxLabSessions: 16,
			VoiceBroadcast: GB28181VoiceBroadcastConfig{
				TTSTimeout:       15 * time.Second,
				InviteTimeout:    10 * time.Second,
				MaxTextLength:    500,
				MaxAudioDuration: 60 * time.Second,
				Codec:            "pcma",
			},
			Cascade: GB28181CascadeConfig{
				RegisterExpires:   3600 * time.Second,
				KeepaliveInterval: 60 * time.Second,
			},
		},
		Cluster: ClusterConfig{
			SRT: ClusterSRTConfig{
				Latency:  120 * time.Millisecond,
				PBKeyLen: 16,
			},
			RTSP: ClusterRTSPConfig{
				Transport: "tcp",
			},
			RTP: ClusterRTPConfig{
				PortRange:     "20000-20100",
				SignalingPath: "/api/relay",
				RTCPInterval:  5 * time.Second,
				Timeout:       15 * time.Second,
			},
			Peers: ClusterPeersConfig{
				SyncInterval:  5 * time.Second,
				Timeout:       2 * time.Second,
				StaleAfter:    15 * time.Second,
				EventBuffer:   256,
				MaxEventBytes: 8192,
			},
		},
	}
}

// Defaults returns a new configuration populated with LiveForge defaults.
// Callers may modify the returned value without affecting any other config.
func Defaults() *Config {
	return defaults()
}

// normalize canonicalizes config values (e.g. container name aliases).
func normalize(cfg *Config) {
	switch strings.ToLower(cfg.HTTP.LLHLS.Container) {
	case "mpegts", "mpeg-ts":
		cfg.HTTP.LLHLS.Container = "ts"
	}
	if cfg.API.Auth.BearerToken == "" && cfg.Auth.API.BearerToken != "" {
		cfg.API.Auth.BearerToken = cfg.Auth.API.BearerToken
	}
	cfg.Server.LogFormat = strings.ToLower(strings.TrimSpace(cfg.Server.LogFormat))
	if cfg.Server.LogFormat == "" {
		cfg.Server.LogFormat = "text"
	}
}

// Normalize canonicalizes config values after unmarshalling.
func Normalize(cfg *Config) {
	if cfg != nil {
		normalize(cfg)
	}
}
