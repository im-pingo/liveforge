package config

import "time"

// DefaultRuntimeSourceMaxBytes is the default complete-document limit for
// file and network-backed runtime configuration sources.
const DefaultRuntimeSourceMaxBytes int64 = 4 << 20

// Config is the root configuration for the streaming server.
type Config struct {
	Server      ServerConfig      `yaml:"server"`
	TLS         TLSConfig         `yaml:"tls"`
	Limits      LimitsConfig      `yaml:"limits"`
	Storage     StorageConfig     `yaml:"storage"`
	RTMP        RTMPConfig        `yaml:"rtmp"`
	RTSP        RTSPConfig        `yaml:"rtsp"`
	HTTP        HTTPConfig        `yaml:"http_stream"`
	WS          WSConfig          `yaml:"websocket"`
	WebRTC      WebRTCConfig      `yaml:"webrtc"`
	SRT         SRTConfig         `yaml:"srt"`
	SIP         SIPConfig         `yaml:"sip"`
	GB28181     GB28181Config     `yaml:"gb28181"`
	Stream      StreamConfig      `yaml:"stream"`
	Auth        AuthConfig        `yaml:"auth"`
	Notify      NotifyConfig      `yaml:"notify"`
	Cluster     ClusterConfig     `yaml:"cluster"`
	Record      RecordConfig      `yaml:"record"`
	Capture     CaptureConfig     `yaml:"capture"`
	Highlight   HighlightConfig   `yaml:"highlight"`
	Chat        ChatConfig        `yaml:"chat"`
	Analyze     AnalyzeConfig     `yaml:"analyze"`
	Moderation  ModerationConfig  `yaml:"moderation"`
	Transcript  TranscriptConfig  `yaml:"transcript"`
	AlarmEnrich AlarmEnrichConfig `yaml:"alarm_enrich"`
	VoiceAI     VoiceAIConfig     `yaml:"voiceai"`
	Quota       QuotaConfig       `yaml:"quota"`
	Billing     BillingConfig     `yaml:"billing"`
	Privacy     PrivacyConfig     `yaml:"privacy"`
	AIGC        AIGCConfig        `yaml:"aigc"`
	DVR         DVRConfig         `yaml:"dvr"`
	Restream    RestreamConfig    `yaml:"restream"`
	Playout     PlayoutConfig     `yaml:"playout"`
	API         APIConfig         `yaml:"api"`
	Metrics     MetricsConfig     `yaml:"metrics"`
	Tracing     TracingConfig     `yaml:"tracing"`
	AudioCodec  AudioCodecConfig  `yaml:"audio_codec"`
	Runtime     RuntimeConfig     `yaml:"runtime"`
}

// RuntimeConfig controls the background configuration source and refresh loop.
// The bootstrap file is loaded first; remote sources replace it only after a
// valid snapshot has been parsed and published.
type RuntimeConfig struct {
	Source       string                    `yaml:"source"`
	PollInterval time.Duration             `yaml:"poll_interval"`
	LoadTimeout  time.Duration             `yaml:"load_timeout"`
	File         RuntimeFileSourceConfig   `yaml:"file"`
	HTTP         RuntimeHTTPSourceConfig   `yaml:"http"`
	Consul       RuntimeConsulSourceConfig `yaml:"consul"`
	Redis        RuntimeRedisSourceConfig  `yaml:"redis"`
}

type RuntimeFileSourceConfig struct {
	Path     string `yaml:"path"`
	MaxBytes int64  `yaml:"max_bytes"`
}

type RuntimeHTTPSourceConfig struct {
	URL      string `yaml:"url"`
	Token    string `yaml:"token"`
	MaxBytes int64  `yaml:"max_bytes"`
}

type RuntimeConsulSourceConfig struct {
	Address  string `yaml:"address"`
	Prefix   string `yaml:"prefix"`
	Token    string `yaml:"token"`
	MaxBytes int64  `yaml:"max_bytes"`
}

type RuntimeRedisSourceConfig struct {
	Addr       string `yaml:"addr"`
	Username   string `yaml:"username"`
	Password   string `yaml:"password"`
	DB         int    `yaml:"db"`
	Prefix     string `yaml:"prefix"`
	Hash       string `yaml:"hash"`
	VersionKey string `yaml:"version_key"`
	TLS        bool   `yaml:"tls"`
	MaxBytes   int64  `yaml:"max_bytes"`
}

// AudioCodecConfig controls audio transcoding between protocols.
type AudioCodecConfig struct {
	Enabled bool `yaml:"enabled"`
}

// ServerConfig holds general server settings.
type ServerConfig struct {
	Name         string        `yaml:"name"`
	LogLevel     string        `yaml:"log_level"`
	LogFormat    string        `yaml:"log_format"`
	DrainTimeout time.Duration `yaml:"drain_timeout"`
}

// TLSConfig holds TLS certificate paths.
type TLSConfig struct {
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
	Auto     bool   `yaml:"auto"` // auto-generate self-signed cert when cert_file/key_file are empty
}

// Configured returns true when both cert and key paths are set.
func (t TLSConfig) Configured() bool {
	return t.CertFile != "" && t.KeyFile != ""
}

// LimitsConfig holds resource limits.
type LimitsConfig struct {
	MaxStreams              int             `yaml:"max_streams"`
	MaxSubscribersPerStream int             `yaml:"max_subscribers_per_stream"`
	MaxConnections          int             `yaml:"max_connections"`
	MaxBitratePerStream     int             `yaml:"max_bitrate_per_stream"`
	RateLimit               RateLimitConfig `yaml:"rate_limit"`
}

// RateLimitConfig holds per-IP HTTP rate limiting settings.
type RateLimitConfig struct {
	Enabled        bool     `yaml:"enabled"`
	Rate           float64  `yaml:"rate"`  // requests per second per IP
	Burst          int      `yaml:"burst"` // max burst size per IP
	TrustedProxies []string `yaml:"trusted_proxies"`
}

// RTMPConfig holds RTMP module settings.
type RTMPConfig struct {
	Enabled     bool               `yaml:"enabled"`
	Listen      string             `yaml:"listen"`
	ChunkSize   int                `yaml:"chunk_size"`
	TLS         *bool              `yaml:"tls,omitempty"` // nil=follow global, true=force on, false=force off
	SkipTracker *SkipTrackerConfig `yaml:"skip_tracker,omitempty"`
}

// RTSPConfig holds RTSP module settings.
type RTSPConfig struct {
	Enabled      bool               `yaml:"enabled"`
	Listen       string             `yaml:"listen"`
	RTPPortRange []int              `yaml:"rtp_port_range"`
	Multicast    MulticastConfig    `yaml:"multicast"`
	TLS          *bool              `yaml:"tls,omitempty"` // nil=follow global, true=force on, false=force off
	SkipTracker  *SkipTrackerConfig `yaml:"skip_tracker,omitempty"`
}

// MulticastConfig holds RTSP multicast delivery settings.
type MulticastConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Address   string `yaml:"address"`   // multicast group IP (e.g., "239.0.0.1")
	BasePort  int    `yaml:"base_port"` // starting port for multicast RTP (even number)
	TTL       int    `yaml:"ttl"`       // multicast TTL (default 16)
	Interface string `yaml:"interface"` // network interface name (empty = default route)
}

// HTTPConfig holds HTTP-FLV/TS/FMP4/HLS/DASH module settings.
type HTTPConfig struct {
	Enabled   bool              `yaml:"enabled"`
	Listen    string            `yaml:"listen"`
	CORS      bool              `yaml:"cors"`
	TLS       *bool             `yaml:"tls,omitempty"` // nil=follow global, true=force on, false=force off
	HLS       HLSConfig         `yaml:"hls"`
	DASH      DASHConfig        `yaml:"dash"`
	LLHLS     LLHLSConfig       `yaml:"llhls"`
	Subtitles HLSSubtitleConfig `yaml:"subtitles"`
	Metadata  HLSMetadataConfig `yaml:"metadata"`
	Dubs      HLSDubConfig      `yaml:"dubs"`
}

// HLSMetadataConfig controls timed metadata delivered as emsg boxes in fMP4
// segments. Events are posted by an external analysis backend.
type HLSMetadataConfig struct {
	Enabled             bool                    `yaml:"enabled"`
	MaxEvents           int                     `yaml:"max_events"`
	MaxEventBytes       int                     `yaml:"max_event_bytes"`
	MaxEventsPerRequest int                     `yaml:"max_events_per_request"`
	Bridge              HLSMetadataBridgeConfig `yaml:"bridge"`
}

// HLSMetadataBridgeConfig optionally copies analysis events emitted on the
// event bus into the timed metadata store. EventTypes is a case-insensitive
// allow list; an empty list accepts every event type.
type HLSMetadataBridgeConfig struct {
	Enabled       bool     `yaml:"enabled"`
	StreamPattern string   `yaml:"stream_pattern"`
	EventTypes    []string `yaml:"event_types"`
}

// HLSSubtitleConfig controls the WebVTT subtitle rendition advertised by the
// HLS master playlist. Cues are posted by an external analysis backend; the
// server only stores and segments them.
type HLSSubtitleConfig struct {
	Enabled           bool                    `yaml:"enabled"`
	MaxCues           int                     `yaml:"max_cues"`
	MaxTextBytes      int                     `yaml:"max_text_bytes"`
	MaxCuesPerRequest int                     `yaml:"max_cues_per_request"`
	MaxLanguages      int                     `yaml:"max_languages"`
	BurnIn            HLSBurnInConfig         `yaml:"burn_in"`
	Bridge            HLSSubtitleBridgeConfig `yaml:"bridge"`
}

// HLSSubtitleBridgeConfig optionally copies transcript segments emitted on the
// event bus into the subtitle store, grouped by segment language.
type HLSSubtitleBridgeConfig struct {
	Enabled       bool   `yaml:"enabled"`
	StreamPattern string `yaml:"stream_pattern"`
}

// HLSDubConfig advertises AI-dubbed companion audio renditions in the HLS
// master playlist. A companion stream is published under
// "<stream_key><suffix><language>", for example "live/demo@dub-ja". Its HLS
// segments are mirrored in a per-language playlist aligned with the primary
// stream's program time.
type HLSDubConfig struct {
	Enabled       bool   `yaml:"enabled"`
	Suffix        string `yaml:"suffix"`
	MaxRenditions int    `yaml:"max_renditions"`
}

// HLSBurnInConfig controls the optional burned-in subtitle rendition. The
// server re-encodes HLS segments on demand with an external ffmpeg process and
// draws the stored cues into the video frames.
type HLSBurnInConfig struct {
	Enabled         bool          `yaml:"enabled"`
	FFmpegPath      string        `yaml:"ffmpeg_path"`
	Workers         int           `yaml:"workers"`
	Preset          string        `yaml:"preset"`
	CRF             int           `yaml:"crf"`
	AudioBitrate    string        `yaml:"audio_bitrate"`
	ForceStyle      string        `yaml:"force_style"`
	Timeout         time.Duration `yaml:"timeout"`
	CacheSegments   int           `yaml:"cache_segments"`
	CacheBytes      int64         `yaml:"cache_bytes"`
	MaxSegmentBytes int64         `yaml:"max_segment_bytes"`
}

// HLSConfig holds HLS streaming settings.
type HLSConfig struct {
	SegmentDuration float64 `yaml:"segment_duration"` // seconds, default 6
	PlaylistSize    int     `yaml:"playlist_size"`    // max segments in playlist, default 5
}

// DASHConfig holds DASH streaming settings.
type DASHConfig struct {
	SegmentDuration float64 `yaml:"segment_duration"` // seconds, default 6
	PlaylistSize    int     `yaml:"playlist_size"`    // max segments in manifest, default 5
}

// LLHLSConfig holds Low-Latency HLS settings.
type LLHLSConfig struct {
	Enabled         bool    `yaml:"enabled"`
	PartDuration    float64 `yaml:"part_duration"`    // partial segment target duration in seconds (default 0.2)
	SegmentDuration float64 `yaml:"segment_duration"` // full segment target duration in seconds (default 1.0)
	SegmentCount    int     `yaml:"segment_count"`    // full segments in playlist window (default 4)
	Container       string  `yaml:"container"`        // "fmp4" or "ts" (default "fmp4")
}

// WSConfig holds WebSocket module settings.
type WSConfig struct {
	Enabled bool   `yaml:"enabled"`
	Path    string `yaml:"path"`
}

// WebRTCConfig holds WebRTC WHIP/WHEP settings.
type WebRTCConfig struct {
	Enabled         bool                  `yaml:"enabled"`
	Listen          string                `yaml:"listen"`
	ICELite         bool                  `yaml:"ice_lite"`
	ICEServers      []ICEServer           `yaml:"ice_servers"`
	UDPPortRange    []int                 `yaml:"udp_port_range"`
	Candidates      []string              `yaml:"candidates"`
	TLS             *bool                 `yaml:"tls,omitempty"` // nil=follow global, true=force on, false=force off
	GCC             GCCConfig             `yaml:"gcc"`
	MetadataChannel MetadataChannelConfig `yaml:"metadata_channel"`
}

// MetadataChannelConfig controls timed metadata delivery over a WHEP
// DataChannel. The client creates the channel before its offer, so enablement
// is hot and only affects new sessions and sends.
type MetadataChannelConfig struct {
	Enabled bool `yaml:"enabled"`
}

// GCCConfig holds Google Congestion Control settings for WebRTC.
type GCCConfig struct {
	Enabled        bool `yaml:"enabled"`
	InitialBitrate int  `yaml:"initial_bitrate"` // bits/sec
	MinBitrate     int  `yaml:"min_bitrate"`     // bits/sec
	MaxBitrate     int  `yaml:"max_bitrate"`     // bits/sec
}

// ICEServer holds a STUN/TURN server configuration.
type ICEServer struct {
	URLs       []string `yaml:"urls"`
	Username   string   `yaml:"username,omitempty"`
	Credential string   `yaml:"credential,omitempty"`
}

// SRTConfig holds SRT module settings.
type SRTConfig struct {
	Enabled     bool               `yaml:"enabled"`
	Listen      string             `yaml:"listen"`
	Latency     int                `yaml:"latency"`    // ms, receiver latency (default 120)
	Passphrase  string             `yaml:"passphrase"` // AES encryption passphrase (empty = no encryption)
	PBKeyLen    int                `yaml:"pbkeylen"`   // crypto key length: 0, 16, 24, or 32
	SkipTracker *SkipTrackerConfig `yaml:"skip_tracker,omitempty"`
}

// SIPConfig holds SIP module settings.
type SIPConfig struct {
	Enabled   bool             `yaml:"enabled"`
	Listen    string           `yaml:"listen"`
	Transport []string         `yaml:"transport"`
	ServerID  string           `yaml:"server_id"`
	Domain    string           `yaml:"domain"`
	Auth      SIPAuth          `yaml:"auth"`
	Gateway   SIPGatewayConfig `yaml:"gateway"`
}

// SIPAuth holds SIP digest authentication settings.
type SIPAuth struct {
	Enabled  bool   `yaml:"enabled"`
	Password string `yaml:"password"`
}

// SIPGatewayConfig holds SIP-to-stream gateway settings.
type SIPGatewayConfig struct {
	Enabled        bool     `yaml:"enabled"`
	StreamPrefix   string   `yaml:"stream_prefix"`    // stream key prefix (default "sip")
	RTPPortRange   []int    `yaml:"rtp_port_range"`   // [min, max] for RTP port allocation
	Codecs         []string `yaml:"codecs"`           // preferred codecs (default: opus, PCMA, PCMU)
	MaxCalls       int      `yaml:"max_calls"`        // max concurrent calls (default 100)
	MaxLabSessions int      `yaml:"max_lab_sessions"` // max active local protocol labs (default 16)
}

// GB28181Config holds GB28181 module settings.
type GB28181Config struct {
	Enabled         bool                        `yaml:"enabled"`
	StreamPrefix    string                      `yaml:"stream_prefix"`
	RTPPortRange    []int                       `yaml:"rtp_port_range"`
	MaxDevices      int                         `yaml:"max_devices"`      // max retained device registrations (default 4096)
	MaxLabSessions  int                         `yaml:"max_lab_sessions"` // max active local protocol labs (default 16)
	SSRC            SSRCConfig                  `yaml:"ssrc"`
	Keepalive       KeepaliveConfig             `yaml:"keepalive"`
	AutoInvite      bool                        `yaml:"auto_invite"`
	CatalogInterval time.Duration               `yaml:"catalog_interval"`
	DumpFile        string                      `yaml:"dump_file"`
	VoiceBroadcast  GB28181VoiceBroadcastConfig `yaml:"voice_broadcast"`
	Cascade         GB28181CascadeConfig        `yaml:"cascade"`
}

// GB28181VoiceBroadcastConfig controls platform-to-camera voice broadcast (AI
// shouting). LiveForge sends a GB28181 Broadcast Notify to the device and
// streams G.711 RTP audio after the device answers with an audio INVITE. Text
// is synthesized through an OpenAI-compatible /v1/audio/speech endpoint.
type GB28181VoiceBroadcastConfig struct {
	Enabled          bool          `yaml:"enabled"`
	TTSURL           string        `yaml:"tts_url"`
	TTSToken         string        `yaml:"tts_token"`
	TTSModel         string        `yaml:"tts_model"`
	TTSVoice         string        `yaml:"tts_voice"`
	TTSTimeout       time.Duration `yaml:"tts_timeout"`
	InviteTimeout    time.Duration `yaml:"invite_timeout"`
	MaxTextLength    int           `yaml:"max_text_length"`
	MaxAudioDuration time.Duration `yaml:"max_audio_duration"`
	Codec            string        `yaml:"codec"`
}

// GB28181CascadeConfig controls lower-level platform cascading: LiveForge
// registers to an upper GB28181 platform as a device, answers catalog queries,
// and relays live media, PTZ control and BYE between the upper platform and
// its own downstream devices.
type GB28181CascadeConfig struct {
	Enabled           bool          `yaml:"enabled"`
	UpperSIPID        string        `yaml:"upper_sip_id"`
	UpperSIPDomain    string        `yaml:"upper_sip_domain"`
	UpperSIPAddr      string        `yaml:"upper_sip_addr"`
	Password          string        `yaml:"password"`
	LocalSIPID        string        `yaml:"local_sip_id"`
	RegisterExpires   time.Duration `yaml:"register_expires"`
	KeepaliveInterval time.Duration `yaml:"keepalive_interval"`
	ChannelPrefix     string        `yaml:"channel_prefix"`
}

// SSRCConfig holds SSRC generation settings for GB28181.
type SSRCConfig struct {
	Prefix string `yaml:"prefix"`
}

// KeepaliveConfig holds device keepalive detection settings.
type KeepaliveConfig struct {
	Interval time.Duration `yaml:"interval"`
	Timeout  time.Duration `yaml:"timeout"`
}

// SkipTrackerConfig holds ring buffer skip tracking settings.
// When a subscriber is too slow to keep up, the ring buffer overwrites unread frames.
// SkipTracker counts these events in a sliding window and disconnects the subscriber
// if the threshold is exceeded. Set MaxCount <= 0 to disable.
type SkipTrackerConfig struct {
	MaxCount int           `yaml:"max_count"`
	Window   time.Duration `yaml:"window"`
}

// SlowConsumerConfig holds slow consumer frame dropping settings.
type SlowConsumerConfig struct {
	Enabled          bool    `yaml:"enabled"`
	LagWarnRatio     float64 `yaml:"lag_warn_ratio"`
	LagDropRatio     float64 `yaml:"lag_drop_ratio"`
	LagCriticalRatio float64 `yaml:"lag_critical_ratio"`
	LagRecoverRatio  float64 `yaml:"lag_recover_ratio"`
	EWMAAlpha        float64 `yaml:"ewma_alpha"`
	SendTimeRatio    float64 `yaml:"send_time_ratio"`
}

// StreamConfig holds stream-level settings.
type StreamConfig struct {
	GOPCache            bool               `yaml:"gop_cache"`
	GOPCacheNum         int                `yaml:"gop_cache_num"`
	GOPCacheMaxFrames   int                `yaml:"gop_cache_max_frames"`
	GOPCacheMaxDuration time.Duration      `yaml:"gop_cache_max_duration"`
	GOPCacheMaxBytes    int64              `yaml:"gop_cache_max_bytes"`
	RingBufferSize      int                `yaml:"ring_buffer_size"`
	DelayMS             int                `yaml:"delay_ms"`
	IdleTimeout         time.Duration      `yaml:"idle_timeout"`
	NoPublisherTimeout  time.Duration      `yaml:"no_publisher_timeout"`
	SlowConsumer        SlowConsumerConfig `yaml:"slow_consumer"`
	Simulcast           SimulcastConfig    `yaml:"simulcast"`
	Feedback            FeedbackConfig     `yaml:"feedback"`
}

// DefaultGOPCacheMaxFrames is the defensive cardinality bound used when a
// stream is constructed directly without passing through config validation.
const DefaultGOPCacheMaxFrames = 300

// SimulcastConfig holds simulcast layer settings.
type SimulcastConfig struct {
	Enabled        bool          `yaml:"enabled"`
	AutoPauseLayer bool          `yaml:"auto_pause_layer"`
	Layers         []LayerConfig `yaml:"layers"`
}

// LayerConfig holds a single simulcast layer.
type LayerConfig struct {
	RID        string `yaml:"rid"`
	MaxBitrate int    `yaml:"max_bitrate"`
}

// FeedbackConfig holds feedback routing settings.
type FeedbackConfig struct {
	DefaultMode    string               `yaml:"default_mode"`
	AutoThresholds AutoThresholdsConfig `yaml:"auto_thresholds"`
}

// AutoThresholdsConfig holds auto feedback mode thresholds.
type AutoThresholdsConfig struct {
	PassthroughMax int `yaml:"passthrough_max"`
	AggregateMax   int `yaml:"aggregate_max"`
}

// AuthConfig holds authentication settings.
type AuthConfig struct {
	Enabled   bool           `yaml:"enabled"`
	Publish   AuthRuleConfig `yaml:"publish"`
	Subscribe AuthRuleConfig `yaml:"subscribe"`
	// API is the deprecated pre-api.auth management token location. Normalize
	// migrates it when the current API auth path is not configured.
	API APIAuthConfig `yaml:"api"`
}

// AuthRuleConfig holds auth rule for publish or subscribe.
type AuthRuleConfig struct {
	Mode     string         `yaml:"mode"`
	Token    TokenConfig    `yaml:"token"`
	Callback CallbackConfig `yaml:"callback"`
}

// TokenConfig holds JWT token settings.
type TokenConfig struct {
	Secret    string `yaml:"secret"`
	Algorithm string `yaml:"algorithm"`
}

// CallbackConfig holds auth callback settings.
type CallbackConfig struct {
	URL     string        `yaml:"url"`
	Timeout time.Duration `yaml:"timeout"`
}

// APIAuthConfig holds API auth settings.
type APIAuthConfig struct {
	BearerToken string         `yaml:"bearer_token"`
	Tokens      []APIAuthToken `yaml:"tokens"`
	// StatePath is the JSON file holding self-service API keys, MFA enrollment,
	// and the generated console session secret. It is required when api_keys,
	// mfa, or oidc is enabled.
	StatePath string        `yaml:"state_path"`
	APIKeys   APIKeysConfig `yaml:"api_keys"`
	MFA       MFAConfig     `yaml:"mfa"`
	OIDC      OIDCConfig    `yaml:"oidc"`
}

// APIKeysConfig controls the self-service management API key store. Keys are
// created through the management API and only their SHA-256 hash is persisted.
type APIKeysConfig struct {
	Enabled bool `yaml:"enabled"`
	MaxKeys int  `yaml:"max_keys"`
}

// MFAConfig controls TOTP multi-factor authentication for console logins.
type MFAConfig struct {
	Enabled bool `yaml:"enabled"`
	// Issuer is the label shown by authenticator apps.
	Issuer string `yaml:"issuer"`
	// RecoveryCodes is how many single-use recovery codes are issued when MFA
	// is activated; zero keeps the default.
	RecoveryCodes int `yaml:"recovery_codes"`
}

// OIDCConfig configures OpenID Connect single sign-on for the console using the
// authorization code flow with PKCE.
type OIDCConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Issuer   string `yaml:"issuer"`
	ClientID string `yaml:"client_id"`
	// ClientSecret is optional for public clients using PKCE.
	ClientSecret string `yaml:"client_secret"`
	// RedirectURL overrides the redirect URI derived from the request; it is
	// required when the console is served behind a reverse proxy.
	RedirectURL string   `yaml:"redirect_url"`
	Scopes      []string `yaml:"scopes"`
	// UsernameClaim names the ID token claim used as the console principal;
	// email and sub are used as fallbacks.
	UsernameClaim string `yaml:"username_claim"`
	// RoleClaim names the ID token claim that carries group or role values.
	RoleClaim string `yaml:"role_claim"`
	// RoleMapping maps an RBAC role to the claim values that grant it. The
	// highest-ranked matching role wins.
	RoleMapping map[string][]string `yaml:"role_mapping"`
	// DefaultRole is granted when no role mapping matches.
	DefaultRole string        `yaml:"default_role"`
	SessionTTL  time.Duration `yaml:"session_ttl"`
}

// APIAuthToken binds a named management token to a fixed RBAC role. Optional
// Resources lists RFC 8707 resource identifiers the token is restricted to; an
// empty list accepts the token on every management surface. Optional Tenant
// restricts the token to one quota tenant's streams.
type APIAuthToken struct {
	Name      string   `yaml:"name"`
	Token     string   `yaml:"token"`
	Role      string   `yaml:"role"`
	Resources []string `yaml:"resources"`
	Tenant    string   `yaml:"tenant"`
}

// NotifyConfig holds notification settings.
type NotifyConfig struct {
	HTTP          NotifyHTTPConfig `yaml:"http"`
	WebSocket     NotifyWSConfig   `yaml:"websocket"`
	AliveInterval time.Duration    `yaml:"alive_interval"`
}

// NotifyHTTPConfig holds HTTP webhook notification settings.
type NotifyHTTPConfig struct {
	Enabled   bool                   `yaml:"enabled"`
	Endpoints []NotifyEndpointConfig `yaml:"endpoints"`
}

// NotifyEndpointConfig holds a single webhook endpoint. Format selects the
// payload template: json (default), slack, feishu, dingtalk, or wecom.
type NotifyEndpointConfig struct {
	URL     string        `yaml:"url"`
	Format  string        `yaml:"format"`
	Events  []string      `yaml:"events"`
	Secret  string        `yaml:"secret"`
	Retry   int           `yaml:"retry"`
	Timeout time.Duration `yaml:"timeout"`
}

// NotifyWSConfig holds WebSocket notification settings.
type NotifyWSConfig struct {
	Enabled bool   `yaml:"enabled"`
	Path    string `yaml:"path"`
}

// ClusterConfig holds cluster settings.
type ClusterConfig struct {
	Forward     ForwardConfig     `yaml:"forward"`
	Origin      OriginConfig      `yaml:"origin"`
	HealthCheck HealthCheckConfig `yaml:"health_check"`
	RelayPool   RelayPoolConfig   `yaml:"relay_pool"`
	SRT         ClusterSRTConfig  `yaml:"srt"`
	RTSP        ClusterRTSPConfig `yaml:"rtsp"`
	RTP         ClusterRTPConfig  `yaml:"rtp"`
	GB28181     ClusterGBConfig   `yaml:"gb28181"`

	// RelayToken authenticates node-to-node relay signaling. When set, peers
	// must accept it (for example as a named admin token) and management
	// credentials are never sent on relay requests.
	RelayToken string `yaml:"relay_token"`
	// AllowedHosts restricts scheduler-returned peer targets to these
	// host[:port] values. Empty disables the restriction.
	AllowedHosts []string `yaml:"allowed_hosts"`
	// Peers enables node-to-node state exchange for cluster-wide quota usage
	// and AI event aggregation.
	Peers ClusterPeersConfig `yaml:"peers"`
}

// ClusterPeersConfig controls cluster state exchange. Every member's
// management API must accept cluster.relay_token as an admin credential.
type ClusterPeersConfig struct {
	Enabled bool `yaml:"enabled"`
	// NodeID labels this node in peer reports and aggregated AI events. Empty
	// selects server.name.
	NodeID string `yaml:"node_id"`
	// Members lists peer management API addresses as host:port or
	// http(s)://host:port. A bare host:port follows the API listener's TLS mode.
	Members []string `yaml:"members"`
	// SyncInterval is how often peer usage is refreshed.
	SyncInterval time.Duration `yaml:"sync_interval"`
	// Timeout bounds every peer request.
	Timeout time.Duration `yaml:"timeout"`
	// StaleAfter drops a peer's usage from cluster totals when its last
	// successful report is older than this.
	StaleAfter time.Duration `yaml:"stale_after"`
	// EventBuffer bounds the recent AI events kept in memory for aggregation.
	// Zero disables AI event recording.
	EventBuffer int `yaml:"event_buffer"`
	// MaxEventBytes bounds one recorded event's JSON payload; larger payloads
	// are kept as metadata only.
	MaxEventBytes int `yaml:"max_event_bytes"`
}

// HealthCheckConfig holds cluster node health monitoring settings.
type HealthCheckConfig struct {
	Enabled        bool          `yaml:"enabled"`
	Interval       time.Duration `yaml:"interval"`        // probe interval for evicted nodes
	Timeout        time.Duration `yaml:"timeout"`         // TCP dial timeout per probe
	EvictThreshold int           `yaml:"evict_threshold"` // consecutive failures before eviction
}

// RelayPoolConfig holds cluster relay connection pool settings.
type RelayPoolConfig struct {
	MaxPerHost int `yaml:"max_per_host"` // max concurrent relay connections per peer host
}

// ClusterGBConfig holds GB28181 cluster relay settings.
type ClusterGBConfig struct {
	PortRange     []int         `yaml:"port_range"`
	SignalingPath string        `yaml:"signaling_path"`
	RTCPInterval  time.Duration `yaml:"rtcp_interval"`
	Timeout       time.Duration `yaml:"timeout"`
}

// ClusterSRTConfig holds SRT-specific relay settings.
type ClusterSRTConfig struct {
	Latency    time.Duration `yaml:"latency"`
	Passphrase string        `yaml:"passphrase"`
	PBKeyLen   int           `yaml:"pbkeylen"`
}

// ClusterRTSPConfig holds RTSP-specific relay settings.
type ClusterRTSPConfig struct {
	Transport string `yaml:"transport"` // "tcp" or "udp"
}

// ClusterRTPConfig holds RTP direct relay settings.
type ClusterRTPConfig struct {
	PortRange     string        `yaml:"port_range"`
	SignalingPath string        `yaml:"signaling_path"`
	RTCPInterval  time.Duration `yaml:"rtcp_interval"`
	Timeout       time.Duration `yaml:"timeout"`
}

// ForwardConfig holds forward push settings.
type ForwardConfig struct {
	Enabled          bool          `yaml:"enabled"`
	Targets          []string      `yaml:"targets"`
	ScheduleURL      string        `yaml:"schedule_url"`
	SchedulePriority string        `yaml:"schedule_priority"`
	ScheduleTimeout  time.Duration `yaml:"schedule_timeout"`
	RetryMax         int           `yaml:"retry_max"`
	RetryInterval    time.Duration `yaml:"retry_interval"`
}

// OriginConfig holds origin pull settings.
type OriginConfig struct {
	Enabled          bool          `yaml:"enabled"`
	Servers          []string      `yaml:"servers"`
	ScheduleURL      string        `yaml:"schedule_url"`
	SchedulePriority string        `yaml:"schedule_priority"`
	ScheduleTimeout  time.Duration `yaml:"schedule_timeout"`
	IdleTimeout      time.Duration `yaml:"idle_timeout"`
	RetryMax         int           `yaml:"retry_max"`
	RetryDelay       time.Duration `yaml:"retry_delay"`
}

// RecordConfig holds recording settings.
type RecordConfig struct {
	Enabled        bool               `yaml:"enabled"`
	Storage        string             `yaml:"storage"`
	StreamPattern  string             `yaml:"stream_pattern"`
	Format         string             `yaml:"format"`
	Path           string             `yaml:"path"`
	Segment        SegmentConfig      `yaml:"segment"`
	OnFileComplete FileCompleteConfig `yaml:"on_file_complete"`
	Share          RecordShareConfig  `yaml:"share"`
}

// RecordShareConfig controls public replay share links for completed
// recordings. Links are signed with Secret and expire after the requested TTL.
type RecordShareConfig struct {
	Enabled    bool          `yaml:"enabled"`
	Secret     string        `yaml:"secret"`
	DefaultTTL time.Duration `yaml:"default_ttl"`
	MaxTTL     time.Duration `yaml:"max_ttl"`
}

// SegmentConfig holds recording segmentation settings.
type SegmentConfig struct {
	Mode     string        `yaml:"mode"`
	Duration time.Duration `yaml:"duration"`
	MaxSize  string        `yaml:"max_size"`
}

// FileCompleteConfig holds file completion callback settings.
type FileCompleteConfig struct {
	URL string `yaml:"url"`
}

// StorageConfig configures shared object storage backends for modules that
// export artifacts. Local filesystem storage remains the default.
type StorageConfig struct {
	S3 S3Config `yaml:"s3"`
}

// S3Config describes an S3-compatible object store. Credentials are read from
// the named environment variables so secrets never live in configuration
// files. An empty endpoint targets AWS S3 in the configured region.
type S3Config struct {
	Endpoint        string `yaml:"endpoint"`
	Region          string `yaml:"region"`
	Bucket          string `yaml:"bucket"`
	Prefix          string `yaml:"prefix"`
	AccessKeyEnv    string `yaml:"access_key_env"`
	SecretKeyEnv    string `yaml:"secret_key_env"`
	SessionTokenEnv string `yaml:"session_token_env"`
	PathStyle       bool   `yaml:"path_style"`
	Insecure        bool   `yaml:"insecure"`
}

// CaptureConfig controls the optional on-demand media capture API. Snapshots
// are decoded by an external ffmpeg process; clips are remuxed in-process from
// the stream's encoded frames. Both artifact kinds are bounded in size, count,
// and age.
type CaptureConfig struct {
	Enabled             bool          `yaml:"enabled"`
	Storage             string        `yaml:"storage"`
	StreamPattern       string        `yaml:"stream_pattern"`
	FFmpegPath          string        `yaml:"ffmpeg_path"`
	OutputDir           string        `yaml:"output_dir"`
	SnapshotTimeout     time.Duration `yaml:"snapshot_timeout"`
	ClipTimeout         time.Duration `yaml:"clip_timeout"`
	DefaultClipDuration time.Duration `yaml:"default_clip_duration"`
	MaxClipDuration     time.Duration `yaml:"max_clip_duration"`
	MaxConcurrent       int           `yaml:"max_concurrent"`
	QueueSize           int           `yaml:"queue_size"`
	MaxArtifacts        int           `yaml:"max_artifacts"`
	Retention           time.Duration `yaml:"retention"`
	MaxArtifactBytes    int64         `yaml:"max_artifact_bytes"`
}

// HighlightConfig controls automatic highlight clips. The module listens for
// analysis, moderation, and enriched alarm events and asks the capture module
// for a clip when a trigger matches. Events that carry a media window prefer a
// DVR rewind clip and fall back to a live clip when the range is unavailable.
// LiveForge never runs a model in-process: triggers come from external backends.
type HighlightConfig struct {
	Enabled       bool          `yaml:"enabled"`
	StreamPattern string        `yaml:"stream_pattern"`
	Events        []string      `yaml:"events"`
	AnalysisTypes []string      `yaml:"analysis_types"`
	Labels        []string      `yaml:"labels"`
	MinConfidence float64       `yaml:"min_confidence"`
	PreRoll       time.Duration `yaml:"pre_roll"`
	PostRoll      time.Duration `yaml:"post_roll"`
	Duration      time.Duration `yaml:"duration"`
	MaxClip       time.Duration `yaml:"max_clip"`
	Rewind        bool          `yaml:"rewind"`
	Cooldown      time.Duration `yaml:"cooldown"`
	Workers       int           `yaml:"workers"`
	QueueSize     int           `yaml:"queue_size"`
	Timeout       time.Duration `yaml:"timeout"`
	MaxHighlights int           `yaml:"max_highlights"`
	Retention     time.Duration `yaml:"retention"`
}

// ChatConfig controls the optional viewer interaction channel: per-stream
// WebSocket chat with likes and a pinned product card. Bots and operators post
// through the management API; reply generation and classification run outside
// the process.
type ChatConfig struct {
	Enabled       bool   `yaml:"enabled"`
	StreamPattern string `yaml:"stream_pattern"`
	// Access is "open" (any viewer may join) or "signed" (viewers need a chat
	// token minted with TokenSecret).
	Access              string               `yaml:"access"`
	TokenSecret         string               `yaml:"token_secret"`
	AllowedOrigins      []string             `yaml:"allowed_origins"`
	MaxMessageBytes     int                  `yaml:"max_message_bytes"`
	MaxNameBytes        int                  `yaml:"max_name_bytes"`
	HistorySize         int                  `yaml:"history_size"`
	MaxStreams          int                  `yaml:"max_streams"`
	MaxClientsPerStream int                  `yaml:"max_clients_per_stream"`
	RateLimit           float64              `yaml:"rate_limit"`
	Burst               int                  `yaml:"burst"`
	BlockedWords        []string             `yaml:"blocked_words"`
	AnnounceHighlights  bool                 `yaml:"announce_highlights"`
	Moderation          ChatModerationConfig `yaml:"moderation"`
}

// ChatModerationConfig configures the optional external chat classifier.
type ChatModerationConfig struct {
	Endpoint string        `yaml:"endpoint"`
	Timeout  time.Duration `yaml:"timeout"`
	FailOpen bool          `yaml:"fail_open"`
}

// AnalyzeConfig controls the optional out-of-process media analysis pipeline.
// LiveForge taps encoded frames and posts bounded jobs to an external HTTP
// backend; it does not run a model in-process. Sampling, format, and
// audio_format select how frames are sampled and packaged for backends that
// consume images or PCM instead of encoded frames.
type AnalyzeConfig struct {
	Enabled              bool                   `yaml:"enabled"`
	Mode                 string                 `yaml:"mode"` // "jobs" (default) or "stream"
	Endpoint             string                 `yaml:"endpoint"`
	StreamEndpoint       string                 `yaml:"stream_endpoint"`
	StreamPattern        string                 `yaml:"stream_pattern"`
	ClusterDedup         bool                   `yaml:"cluster_dedup"` // skip verified cluster relay publishers
	Interval             time.Duration          `yaml:"interval"`
	Timeout              time.Duration          `yaml:"timeout"`
	QueueSize            int                    `yaml:"queue_size"`
	Workers              int                    `yaml:"workers"`
	MaxJobBytes          int64                  `yaml:"max_job_bytes"`
	MaxFrames            int                    `yaml:"max_frames"`
	Video                bool                   `yaml:"video"`
	Audio                bool                   `yaml:"audio"`
	Sampling             string                 `yaml:"sampling"`     // "all" (default), "keyframes", or "fps:N"
	Format               string                 `yaml:"format"`       // "raw" (default) or "jpeg"
	AudioFormat          string                 `yaml:"audio_format"` // "raw" (default) or "pcm16k"
	VAD                  bool                   `yaml:"vad"`          // drop silent audio-only windows
	VADThresholdDB       float64                `yaml:"vad_threshold_db"`
	FFmpegPath           string                 `yaml:"ffmpeg_path"`
	MaxSessionsPerStream int                    `yaml:"max_sessions_per_stream"`
	Headers              map[string]string      `yaml:"headers"`
	Backends             []AnalyzeBackendConfig `yaml:"backends"`
	Triggers             AnalyzeTriggerConfig   `yaml:"triggers"`
}

// AnalyzeBackendConfig overrides the top-level analysis pipeline for one named
// backend. Zero values inherit the top-level setting; Headers nil inherits and
// a non-nil map replaces the top-level headers. Setting Endpoint without
// StreamEndpoint clears the inherited stream endpoint so the override applies
// to both jobs and stream transports.
type AnalyzeBackendConfig struct {
	Name           string            `yaml:"name"`
	Mode           string            `yaml:"mode"`
	Endpoint       string            `yaml:"endpoint"`
	StreamEndpoint string            `yaml:"stream_endpoint"`
	StreamPattern  string            `yaml:"stream_pattern"`
	Interval       time.Duration     `yaml:"interval"`
	Headers        map[string]string `yaml:"headers"`
	Sampling       string            `yaml:"sampling"`
	Format         string            `yaml:"format"`
	AudioFormat    string            `yaml:"audio_format"`
	VAD            *bool             `yaml:"vad"`
	Video          *bool             `yaml:"video"`
	Audio          *bool             `yaml:"audio"`
}

// AnalyzeTriggerConfig starts a bounded analysis session when an alarm or a
// moderation hit occurs on a publishing stream. Events are "alarm" and
// "moderation"; an empty Backend selects the default backend.
type AnalyzeTriggerConfig struct {
	Enabled       bool          `yaml:"enabled"`
	Events        []string      `yaml:"events"`
	Backend       string        `yaml:"backend"`
	StreamPattern string        `yaml:"stream_pattern"`
	Sampling      string        `yaml:"sampling"`
	Format        string        `yaml:"format"`
	AudioFormat   string        `yaml:"audio_format"`
	Interval      time.Duration `yaml:"interval"`
	Duration      time.Duration `yaml:"duration"`
	Cooldown      time.Duration `yaml:"cooldown"`
}

// ModerationConfig applies policy to analysis results. It never decodes media
// itself: rules match the bounded events produced by the analysis backend.
// SlateStream names the backup stream played by the "slate" action;
// SlateDuration bounds how long the slate stays on air.
type ModerationConfig struct {
	Enabled       bool               `yaml:"enabled"`
	StreamPattern string             `yaml:"stream_pattern"`
	Cooldown      time.Duration      `yaml:"cooldown"`
	HistorySize   int                `yaml:"history_size"`
	Rules         []ModerationRule   `yaml:"rules"`
	Policies      []ModerationPolicy `yaml:"policies"`
	SlateStream   string             `yaml:"slate_stream"`
	SlateDuration time.Duration      `yaml:"slate_duration"`
	Persist       PersistConfig      `yaml:"persist"`
}

// ModerationPolicy overrides the default moderation rules for streams that
// match its glob. Policies are evaluated in order; the first match wins, and
// streams that match no policy fall back to the top-level rules. An empty
// SlateStream or zero SlateDuration inherits the top-level moderation value.
type ModerationPolicy struct {
	StreamPattern string           `yaml:"stream_pattern"`
	Cooldown      time.Duration    `yaml:"cooldown"`
	Rules         []ModerationRule `yaml:"rules"`
	SlateStream   string           `yaml:"slate_stream"`
	SlateDuration time.Duration    `yaml:"slate_duration"`
}

// ModerationRule matches one kind of analysis result. Action is "event"
// (default) to record and emit only, "kick" to disconnect the publisher,
// "mute" or "cut" to apply a viewer-only output directive over the matching
// DTS window, or "slate" to switch the stream to the configured backup
// source. Duration extends the action window when the analysis event carries
// no usable start_ms/end_ms bounds.
type ModerationRule struct {
	Type     string        `yaml:"type"`
	Label    string        `yaml:"label"`
	MinScore float64       `yaml:"min_score"`
	Action   string        `yaml:"action"`
	Duration time.Duration `yaml:"duration"`
}

// TranscriptConfig controls the rolling per-stream transcript built from
// analysis backend events of type "transcript" and from the ingest API. The
// module stores text only; it never decodes media.
type TranscriptConfig struct {
	Enabled               bool          `yaml:"enabled"`
	StreamPattern         string        `yaml:"stream_pattern"`
	FromAnalysis          bool          `yaml:"from_analysis"`
	MaxSegments           int           `yaml:"max_segments"`
	MaxBytes              int           `yaml:"max_bytes"`
	MaxTextBytes          int           `yaml:"max_text_bytes"`
	MaxSegmentsPerRequest int           `yaml:"max_segments_per_request"`
	Retention             time.Duration `yaml:"retention"`
	MaxStreams            int           `yaml:"max_streams"`
	Persist               PersistConfig `yaml:"persist"`
}

// AlarmEnrichConfig controls GB28181 alarm enrichment: alarms are correlated
// with a live device stream, snapshotted and optionally clipped through the
// capture module, and emitted as EventAlarmEnriched for notify/webhooks.
type AlarmEnrichConfig struct {
	Enabled         bool                       `yaml:"enabled"`
	StreamPattern   string                     `yaml:"stream_pattern"`
	Snapshot        bool                       `yaml:"snapshot"`
	Clip            bool                       `yaml:"clip"`
	ClipDuration    time.Duration              `yaml:"clip_duration"`
	Timeout         time.Duration              `yaml:"timeout"`
	Workers         int                        `yaml:"workers"`
	QueueSize       int                        `yaml:"queue_size"`
	MaxRecentEvents int                        `yaml:"max_recent_events"`
	Broadcast       AlarmEnrichBroadcastConfig `yaml:"broadcast"`
}

// AlarmEnrichBroadcastConfig plays an alarm announcement through the camera
// speaker via the GB28181 voice broadcast service. Text placeholders such as
// {type} or {device_id} are replaced with alarm fields.
type AlarmEnrichBroadcastConfig struct {
	Enabled  bool          `yaml:"enabled"`
	Text     string        `yaml:"text"`
	Cooldown time.Duration `yaml:"cooldown"`
}

// AIGC output formats. liveforge is the native JSON envelope; gb45438 exports
// the seven-field AIGC object shaped after GB 45438-2025 Appendix E.
const (
	AIGCFormatLiveForge = "liveforge"
	AIGCFormatGB45438   = "gb45438"
)

// AIGCConfig controls stream-level AIGC (AI-generated content) labeling. A
// declaration on a stream injects an implicit label into video keyframe SEI
// and is advertised through the API, HLS playlists and webhooks. Inbound
// labels published by the broadcaster are always parsed and exposed.
type AIGCConfig struct {
	Enabled       bool          `yaml:"enabled"`
	StreamPattern string        `yaml:"stream_pattern"`
	ImplicitSEI   bool          `yaml:"implicit_sei"`
	SEIInterval   time.Duration `yaml:"sei_interval"`
	PublishParams bool          `yaml:"publish_params"`
	Format        string        `yaml:"format"`
}

// QuotaConfig applies per-tenant limits to media and AI work. Tenants match
// stream keys by glob; the first matching tenant wins and streams without a
// match are unmanaged. Zero limits are unlimited. Cost metrics cover a rolling
// window rather than calendar periods, so no persistent state is required.
type QuotaConfig struct {
	Enabled bool          `yaml:"enabled"`
	Window  time.Duration `yaml:"window"`
	// Scope selects which usage the concurrent limits compare against: local
	// counts only this node; cluster adds the last fresh usage reported by
	// cluster.peers members.
	Scope   string              `yaml:"scope"`
	Tenants []QuotaTenantConfig `yaml:"tenants"`
	// Persist keeps admitted/rejected counters and the capture/analyze/voice
	// usage window across restarts.
	Persist QuotaPersistConfig `yaml:"persist"`
}

// QuotaPersistConfig controls the quota usage state file.
type QuotaPersistConfig struct {
	Enabled bool   `yaml:"enabled"`
	Path    string `yaml:"path"`
	// Interval is how often usage is flushed; zero keeps the default.
	Interval time.Duration `yaml:"interval"`
}

// QuotaTenantConfig is one tenant's stream glob and limits. Concurrent limits
// reject new publishers, subscribers, analysis sessions, and voice calls;
// MaxCaptureBytes limits the capture artifact bytes produced over the rolling
// window.
type QuotaTenantConfig struct {
	Name               string `yaml:"name"`
	StreamPattern      string `yaml:"stream_pattern"`
	MaxPublishers      int    `yaml:"max_publishers"`
	MaxSubscribers     int    `yaml:"max_subscribers"`
	MaxAnalyzeSessions int    `yaml:"max_analyze_sessions"`
	MaxVoiceCalls      int    `yaml:"max_voice_calls"`
	MaxCaptureBytes    int64  `yaml:"max_capture_bytes"`
	// MaxRestreamDestinations limits how many restream destinations one stream
	// of the tenant may push to.
	MaxRestreamDestinations int `yaml:"max_restream_destinations"`
}

// VoiceAIConfig controls the optional duplex voice bridge for inbound SIP
// calls. Encoded call audio is forwarded to an external WebSocket backend as
// PCM16, and returned PCM is encoded and played back into the call.
type VoiceAIConfig struct {
	Enabled         bool                    `yaml:"enabled"`
	Endpoint        string                  `yaml:"endpoint"`
	Protocol        string                  `yaml:"protocol"`
	SampleRate      int                     `yaml:"sample_rate"`
	StreamPattern   string                  `yaml:"stream_pattern"`
	Headers         map[string]string       `yaml:"headers"`
	QueueSize       int                     `yaml:"queue_size"`
	MaxMessageBytes int64                   `yaml:"max_message_bytes"`
	Timeout         time.Duration           `yaml:"timeout"`
	Reconnect       bool                    `yaml:"reconnect"`
	ReconnectMax    time.Duration           `yaml:"reconnect_max_delay"`
	Outbound        VoiceAIOutboundConfig   `yaml:"outbound"`
	Transfer        VoiceAITransferConfig   `yaml:"transfer"`
	Twilio          VoiceAITwilioConfig     `yaml:"twilio"`
	VAD             VoiceAIVADConfig        `yaml:"vad"`
	Recording       VoiceAIRecordingConfig  `yaml:"recording"`
	Transcribe      VoiceAITranscribeConfig `yaml:"transcribe"`
	AIGCNotice      VoiceAIAIGCNoticeConfig `yaml:"aigc_notice"`
}

// VoiceAITwilioConfig configures Twilio Media Streams compatibility mode and
// the Twilio-compatible call hang-up endpoint that Pipecat's Twilio serializer
// calls through base_url. auth_token is required for the hang-up endpoint;
// when it is empty the endpoint responds 404.
type VoiceAITwilioConfig struct {
	AccountSID string `yaml:"account_sid"`
	AuthToken  string `yaml:"auth_token"`
}

// VoiceAIAIGCNoticeConfig controls the opening AI notice on bridged calls.
// When enabled, the start message carries the notice text for the backend and
// an optional pre-recorded WAV (16-bit mono PCM at 8 kHz) is played to the
// caller before the voice backend is dialed.
type VoiceAIAIGCNoticeConfig struct {
	Enabled bool   `yaml:"enabled"`
	Text    string `yaml:"text"`
	Audio   string `yaml:"audio"`
}

// VoiceAIRecordingConfig controls call recording. By default the WAV holds
// the caller side as mono audio; with duplex enabled it is a stereo WAV with
// the caller in the left channel and backend playback in the right channel.
type VoiceAIRecordingConfig struct {
	Enabled     bool          `yaml:"enabled"`
	Dir         string        `yaml:"dir"`
	Storage     string        `yaml:"storage"`
	Retention   time.Duration `yaml:"retention"`
	MaxDuration time.Duration `yaml:"max_duration"`
	Duplex      bool          `yaml:"duplex"`
}

// VoiceAITranscribeConfig posts completed recordings to an HTTP
// transcription backend and writes the result back to the transcript module.
type VoiceAITranscribeConfig struct {
	Enabled  bool              `yaml:"enabled"`
	Endpoint string            `yaml:"endpoint"`
	Headers  map[string]string `yaml:"headers"`
	Timeout  time.Duration     `yaml:"timeout"`
	Language string            `yaml:"language"`
}

// VoiceAIVADConfig controls energy-based speech detection on call audio.
type VoiceAIVADConfig struct {
	Enabled     bool    `yaml:"enabled"`
	ThresholdDB float64 `yaml:"threshold_db"`
	MinSpeechMS int     `yaml:"min_speech_ms"`
	HangoverMS  int     `yaml:"hangover_ms"`
	BargeIn     bool    `yaml:"barge_in"`
}

// VoiceAIOutboundConfig controls backend-initiated outbound calls. Allowlist
// patterns are matched case-insensitively against the normalized SIP target;
// an empty allowlist denies every target while outbound calls are enabled.
// RateLimit bounds accepted dials per RateWindow (zero is unlimited).
type VoiceAIOutboundConfig struct {
	Enabled      bool          `yaml:"enabled"`
	StreamPrefix string        `yaml:"stream_prefix"`
	Allowlist    []string      `yaml:"allowlist"`
	RateLimit    int           `yaml:"rate_limit"`
	RateWindow   time.Duration `yaml:"rate_window"`
}

// VoiceAITransferConfig controls backend-initiated REFER transfers. An empty
// allowlist denies every transfer target. RateLimit bounds accepted transfers
// per RateWindow (zero is unlimited).
type VoiceAITransferConfig struct {
	Allowlist  []string      `yaml:"allowlist"`
	RateLimit  int           `yaml:"rate_limit"`
	RateWindow time.Duration `yaml:"rate_window"`
}

// DVRConfig holds DVR/time-shift playback settings.
type DVRConfig struct {
	Enabled         bool          `yaml:"enabled"`
	Storage         string        `yaml:"storage"`
	Listen          string        `yaml:"listen"`
	StreamPattern   string        `yaml:"stream_pattern"`
	Path            string        `yaml:"path"`
	Window          time.Duration `yaml:"window"`
	SegmentDuration time.Duration `yaml:"segment_duration"`
	CleanupInterval time.Duration `yaml:"cleanup_interval"`
}

// MetricsConfig holds Prometheus metrics settings.
type MetricsConfig struct {
	Enabled               bool     `yaml:"enabled"`
	Listen                string   `yaml:"listen"`
	Path                  string   `yaml:"path"`
	StreamDetail          bool     `yaml:"stream_detail"`
	StreamDetailLimit     int      `yaml:"stream_detail_limit"`
	StreamDetailAllowlist []string `yaml:"stream_detail_allowlist"`
	OtelGenAI             bool     `yaml:"otel_genai"`
}

// TracingConfig controls the OTLP/HTTP trace exporter used for management API
// requests, stream lifecycle events, and AI sessions. Changes require a
// restart.
type TracingConfig struct {
	Enabled     bool    `yaml:"enabled"`
	Endpoint    string  `yaml:"endpoint"`
	ServiceName string  `yaml:"service_name"`
	SampleRatio float64 `yaml:"sample_ratio"`
}

// APIConfig holds the management API settings.
type APIConfig struct {
	Enabled bool           `yaml:"enabled"`
	Listen  string         `yaml:"listen"`
	TLS     *bool          `yaml:"tls,omitempty"` // nil=follow global, true=force on, false=force off
	Auth    APIAuthConfig  `yaml:"auth"`
	OAuth   APIOAuthConfig `yaml:"oauth"`
	Console ConsoleConfig  `yaml:"console"`
	Audit   AuditConfig    `yaml:"audit"`
}

// APIOAuthConfig configures the OAuth 2.1 protected-resource metadata published
// for MCP clients (RFC 9728). The management API does not issue tokens: clients
// authorize at the listed authorization servers, which must issue tokens that
// this server accepts through api.auth.tokens (for example through an identity
// provider that pre-registers a static credential).
type APIOAuthConfig struct {
	Enabled              bool     `yaml:"enabled"`
	Resource             string   `yaml:"resource"`
	AuthorizationServers []string `yaml:"authorization_servers"`
	ScopesSupported      []string `yaml:"scopes_supported"`
}

// ConsoleConfig holds console login credentials.
type ConsoleConfig struct {
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	Role     string `yaml:"role"`
}

// AuditConfig controls the management audit trail. A non-empty Path enables
// bounded persistence; all audit storage settings require restart.
type AuditConfig struct {
	MaxEntries int             `yaml:"max_entries"`
	Path       string          `yaml:"path"`
	MaxBytes   int64           `yaml:"max_bytes"`
	SIEM       AuditSIEMConfig `yaml:"siem"`
}

const DefaultAuditMaxBytes int64 = 8 << 20

// AuditSIEMConfig forwards management audit events to a syslog collector as
// newline-delimited JSON or ArcSight CEF. Delivery is best effort over a
// bounded queue; events are dropped while the collector is unreachable.
type AuditSIEMConfig struct {
	Enabled   bool          `yaml:"enabled"`
	Network   string        `yaml:"network"`
	Address   string        `yaml:"address"`
	Format    string        `yaml:"format"`
	Timeout   time.Duration `yaml:"timeout"`
	QueueSize int           `yaml:"queue_size"`
}

const (
	DefaultAuditSIEMNetwork   = "udp"
	DefaultAuditSIEMFormat    = "json"
	DefaultAuditSIEMTimeout   = 2 * time.Second
	DefaultAuditSIEMQueueSize = 1024
)
