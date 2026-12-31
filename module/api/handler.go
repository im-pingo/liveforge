package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/audiocodec"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// Handlers holds the API handler methods. It only depends on *core.Server,
// so it can be registered on any http.ServeMux (httpstream, standalone API, etc.).
type Handlers struct {
	server       *core.Server
	audit        *AuditStore
	auth         *authState
	timeline     *eventTimeline
	redactor     core.TextRedactor
	redactorOnce sync.Once
	oidcOnce     sync.Once
	oidc         *oidcClient
}

// NewHandlers creates API handlers backed by the given server.
func NewHandlers(s *core.Server) *Handlers {
	return newHandlersWithAudit(s, nil)
}

func newHandlersWithAudit(s *core.Server, audit *AuditStore) *Handlers {
	return newHandlersWithAuditAndAuth(s, audit, nil)
}

func newHandlersWithAuditAndAuth(s *core.Server, audit *AuditStore, auth *authState) *Handlers {
	if audit == nil {
		audit = NewAuditStore(s.Config().API.Audit.MaxEntries)
	}
	h := &Handlers{server: s, audit: audit, auth: auth}
	h.timeline = newEventTimeline(timelineCapacity, timelineMaxExtraBytes)
	h.registerTimelineHooks()
	return h
}

// apiResponse is the standard API response envelope.
type apiResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func writeJSON(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(apiResponse{Code: 0, Message: "ok", Data: data})
}

func writeError(w http.ResponseWriter, httpCode int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpCode)
	json.NewEncoder(w).Encode(apiResponse{Code: httpCode, Message: msg})
}

// StreamInfo represents a single stream in the API response.
type StreamInfo struct {
	Key            string              `json:"key"`
	State          string              `json:"state"`
	Publisher      string              `json:"publisher"`
	VideoCodec     string              `json:"video_codec"`
	AudioCodec     string              `json:"audio_codec"`
	GOPCacheLen    int                 `json:"gop_cache_len"`
	GOPVideoFrames int                 `json:"gop_video_frames"`
	GOPAudioFrames int                 `json:"gop_audio_frames"`
	GOPDurationMs  int64               `json:"gop_duration_ms"`
	GOPGeneration  uint64              `json:"gop_generation"`
	Subscribers    map[string]int      `json:"subscribers"`
	TranscodeTasks []TranscodeTaskInfo `json:"transcode_tasks,omitempty"`
	Stats          *StreamStatsDetail  `json:"stats,omitempty"`
	AIGC           *core.AIGCState     `json:"aigc,omitempty"`
	// SimulcastLayers lists simulcast rids from highest to lowest bitrate.
	SimulcastLayers []string `json:"simulcast_layers,omitempty"`
}

// TranscodeTaskInfo describes an on-demand audio conversion currently owned
// by the stream, including failures that are still visible to subscribers.
type TranscodeTaskInfo struct {
	SourceCodec string `json:"source_codec"`
	TargetCodec string `json:"target_codec"`
	AudioOnly   bool   `json:"audio_only"`
	State       string `json:"state"`
	Subscribers int    `json:"subscribers"`
	LastError   string `json:"last_error,omitempty"`
}

// StreamStatsDetail contains detailed stream statistics.
type StreamStatsDetail struct {
	BytesIn     int64   `json:"bytes_in"`
	VideoFrames int64   `json:"video_frames"`
	AudioFrames int64   `json:"audio_frames"`
	UptimeSec   int64   `json:"uptime_sec"`
	BitrateKbps int64   `json:"bitrate_kbps"`
	FPS         float64 `json:"fps"`
}

// StreamsResponse is the top-level JSON response for GET /api/v1/streams.
type StreamsResponse struct {
	Streams []StreamInfo `json:"streams"`
}

func (h *Handlers) handleStreams(w http.ResponseWriter, r *http.Request) {
	page, err := readPagination(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	query := r.URL.Query().Get("q")
	streams := filteredStreams(h.server.StreamHub(), query)
	if p, ok := principalFromContext(r.Context()); ok && p.Tenant != "" {
		streams = filterStreamsByTenant(h.server, streams, p.Tenant)
	}
	selected := pageItems(streams, page)
	resp := StreamsResponse{Streams: make([]StreamInfo, 0, len(selected))}
	for _, stream := range selected {
		resp.Streams = append(resp.Streams, buildStreamInfo(stream, true))
	}
	writePageJSON(w, resp, page)
}

func buildStreamInfo(stream *core.Stream, includeStats bool) StreamInfo {
	state := stream.State()

	// Merge muxer-level (flv/ts/mp4) and protocol-level (rtmp) subscriber counts.
	subs := stream.MuxerManager().Formats()
	for proto, count := range stream.Subscribers() {
		subs[proto] = count
	}

	gopDetail := stream.GOPCacheDetail()

	info := StreamInfo{
		Key:            stream.Key(),
		State:          state.String(),
		GOPCacheLen:    gopDetail.TotalFrames,
		GOPVideoFrames: gopDetail.VideoFrames,
		GOPAudioFrames: gopDetail.AudioFrames,
		GOPDurationMs:  gopDetail.DurationMs,
		GOPGeneration:  gopDetail.Generation,
		Subscribers:    subs,
		AIGC:           stream.AIGCState(),
	}
	if family := stream.Simulcast(); family != nil && family.Active() {
		info.SimulcastLayers = family.LayerRIDs()
	}
	if tm := stream.TranscodeManager(); tm != nil {
		for _, task := range tm.TranscodeTasks() {
			info.TranscodeTasks = append(info.TranscodeTasks, TranscodeTaskInfo{
				SourceCodec: task.SourceCodec.String(),
				TargetCodec: task.TargetCodec.String(),
				AudioOnly:   task.AudioOnly,
				State:       task.State,
				Subscribers: task.Subscribers,
				LastError:   task.LastError,
			})
		}
	}

	if pub := stream.Publisher(); pub != nil {
		info.Publisher = pub.ID()
		if mi := pub.MediaInfo(); mi != nil {
			info.VideoCodec = mi.VideoCodec.String()
			info.AudioCodec = mi.AudioCodec.String()
		}
	}

	if includeStats {
		stats := stream.Stats()
		info.Stats = &StreamStatsDetail{
			BytesIn:     stats.BytesIn,
			VideoFrames: stats.VideoFrames,
			AudioFrames: stats.AudioFrames,
			UptimeSec:   int64(stats.Uptime.Seconds()),
			BitrateKbps: stats.BitrateKbps,
			FPS:         stats.FPS,
		}
	}

	return info
}

func buildStreamsResponse(hub *core.StreamHub, includeStats bool, filter string) StreamsResponse {
	streams := filteredStreams(hub, filter)
	resp := StreamsResponse{Streams: make([]StreamInfo, 0, len(streams))}
	for _, stream := range streams {
		resp.Streams = append(resp.Streams, buildStreamInfo(stream, includeStats))
	}
	return resp
}

func filteredStreams(hub *core.StreamHub, filter string) []*core.Stream {
	keys := hub.Keys()
	sort.Strings(keys)
	streams := make([]*core.Stream, 0, len(keys))

	for _, key := range keys {
		if filter != "" && !strings.Contains(key, filter) {
			continue
		}
		stream, ok := hub.Find(key)
		if !ok {
			continue
		}
		if stream.State() == core.StreamStateDestroying {
			continue
		}
		streams = append(streams, stream)
	}

	return streams
}

// extractStreamKey extracts the stream key from path after the given prefix.
// e.g., prefix="/api/v1/streams/", path="/api/v1/streams/live/test" → "live/test"
func extractStreamKey(path, prefix string) string {
	return strings.TrimPrefix(path, prefix)
}

func (h *Handlers) handleStreamDetail(w http.ResponseWriter, r *http.Request) {
	key := extractStreamKey(r.URL.Path, "/api/v1/streams/")
	if key == "" {
		writeError(w, http.StatusBadRequest, "missing stream key")
		return
	}

	// Strip /kick suffix if present (shouldn't reach here, but be safe)
	key = strings.TrimSuffix(key, "/kick")

	stream, ok := h.server.StreamHub().Find(key)
	if !ok || stream.State() == core.StreamStateDestroying {
		writeError(w, http.StatusNotFound, "stream not found")
		return
	}

	writeJSON(w, http.StatusOK, buildStreamInfo(stream, true))
}

func (h *Handlers) handleStreamDelete(w http.ResponseWriter, r *http.Request) {
	key := extractStreamKey(r.URL.Path, "/api/v1/streams/")
	if key == "" {
		writeError(w, http.StatusBadRequest, "missing stream key")
		return
	}

	stream, ok := h.server.StreamHub().Find(key)
	if !ok {
		writeError(w, http.StatusNotFound, "stream not found")
		return
	}

	stream.Close()
	// Only remove the instance that was closed; a publisher that reconnected
	// while Close ran owns the key now.
	h.server.StreamHub().RemoveIf(key, stream)
	writeJSON(w, http.StatusOK, nil)
}

func (h *Handlers) handleKick(w http.ResponseWriter, r *http.Request) {
	// Path: /api/v1/streams/{key}/kick — extract key by removing prefix and /kick suffix
	key := extractStreamKey(r.URL.Path, "/api/v1/streams/")
	if !strings.HasSuffix(key, "/kick") {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	key = strings.TrimSuffix(key, "/kick")
	if key == "" {
		writeError(w, http.StatusBadRequest, "missing stream key")
		return
	}

	stream, ok := h.server.StreamHub().Find(key)
	if !ok || stream.State() == core.StreamStateDestroying {
		writeError(w, http.StatusNotFound, "stream not found")
		return
	}

	pub := stream.Publisher()
	if pub == nil {
		writeError(w, http.StatusConflict, "stream has no publisher")
		return
	}

	pub.Close()
	startup := stream.StartupSnapshot()
	stream.RemovePublisherIf(pub)

	if err := h.server.GetEventBus().Emit(core.EventPublishStop, &core.EventContext{
		StreamKey:           key,
		StreamInstanceID:    startup.StreamInstanceID,
		PublisherGeneration: startup.Generation,
		PublisherID:         pub.ID(),
		Protocol:            "api-kick",
	}); err != nil {
		slog.Error("publisher terminal lifecycle admission failed", "module", "api", "stream", key, "error", err)
	}

	writeJSON(w, http.StatusOK, nil)
}

// ServerInfo is the response for GET /api/v1/server/info.
type ServerInfo struct {
	Version         string             `json:"version"`
	Uptime          int64              `json:"uptime_sec"`
	Modules         []string           `json:"modules"`
	Endpoints       map[string]string  `json:"endpoints,omitempty"`
	EndpointSchemes map[string]string  `json:"endpoint_schemes,omitempty"`
	Capabilities    ServerCapabilities `json:"capabilities"`
}

// ServerCapabilities reports configured features that also have their
// optional runtime dependencies available in this process.
type ServerCapabilities struct {
	AudioTranscoding bool `json:"audio_transcoding"`
}

func (h *Handlers) handleServerInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, buildServerInfo(h.server))
}

// buildServerInfo returns the same server summary for the REST handler and the
// MCP control plane.
func buildServerInfo(s *core.Server) ServerInfo {
	cfg := s.Config()
	endpoints := make(map[string]string)
	endpointSchemes := make(map[string]string)
	if cfg.HTTP.Enabled {
		endpoints["http"] = endpointAddress(s, "httpstream", cfg.HTTP.Listen)
		endpointSchemes["http"] = endpointScheme(s, "httpstream", tlsScheme(s))
	}
	if cfg.WebRTC.Enabled {
		endpoints["webrtc"] = endpointAddress(s, "webrtc", cfg.WebRTC.Listen)
		endpointSchemes["webrtc"] = endpointScheme(s, "webrtc", tlsScheme(s))
	}
	if cfg.RTMP.Enabled {
		endpoints["rtmp"] = cfg.RTMP.Listen
	}
	if cfg.RTSP.Enabled {
		endpoints["rtsp"] = cfg.RTSP.Listen
	}
	if cfg.DVR.Enabled {
		endpoints["dvr"] = endpointAddress(s, "dvr", cfg.DVR.Listen)
		endpointSchemes["dvr"] = endpointScheme(s, "dvr", tlsScheme(s))
	}
	return ServerInfo{
		Version:         core.Version,
		Uptime:          int64(time.Since(s.StartTime()).Seconds()),
		Modules:         s.ModuleNames(),
		Endpoints:       endpoints,
		EndpointSchemes: endpointSchemes,
		Capabilities: ServerCapabilities{
			AudioTranscoding: cfg.AudioCodec.Enabled &&
				audiocodec.Global().CanTranscode(avframe.CodecG711A, avframe.CodecAAC) &&
				audiocodec.Global().CanTranscode(avframe.CodecG711U, avframe.CodecAAC),
		},
	}
}

func endpointAddress(server *core.Server, moduleName, configured string) string {
	if module := server.ModuleByName(moduleName); module != nil {
		if provider, ok := module.(core.EndpointProvider); ok {
			if addr := provider.Addr(); addr != nil {
				return addr.String()
			}
		}
	}
	return configured
}

type endpointSchemeProvider interface {
	EndpointScheme() string
}

func endpointScheme(server *core.Server, moduleName, fallback string) string {
	if module := server.ModuleByName(moduleName); module != nil {
		if provider, ok := module.(endpointSchemeProvider); ok {
			switch scheme := provider.EndpointScheme(); scheme {
			case "http", "https":
				return scheme
			}
		}
	}
	return fallback
}

func tlsScheme(server *core.Server) string {
	if server != nil && server.HasTLS() {
		return "https"
	}
	return "http"
}

// ServerStats is the response for GET /api/v1/server/stats.
type ServerStats struct {
	Streams     int   `json:"streams"`
	Connections int64 `json:"connections"`
}

func (h *Handlers) handleServerStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, ServerStats{
		Streams:     h.server.StreamHub().Count(),
		Connections: h.server.ConnectionCount(),
	})
}

// ConfigRuntimeStatus is the redacted runtime configuration loader status.
type ConfigRuntimeStatus struct {
	Enabled                        bool      `json:"enabled"`
	Source                         string    `json:"source,omitempty"`
	ActiveVersion                  string    `json:"active_version,omitempty"`
	ActiveHash                     string    `json:"active_hash,omitempty"`
	DocumentRevision               string    `json:"document_revision,omitempty"`
	LastAttempt                    time.Time `json:"last_attempt,omitempty"`
	LastSuccess                    time.Time `json:"last_success,omitempty"`
	ConsecutiveFailures            uint64    `json:"consecutive_failures"`
	LastError                      string    `json:"last_error,omitempty"`
	PendingRestart                 []string  `json:"pending_restart,omitempty"`
	CallbackFailures               uint64    `json:"callback_failures"`
	DroppedCallbacks               uint64    `json:"dropped_callbacks"`
	ConfigChangesAccepted          uint64    `json:"config_changes_accepted"`
	ConfigChangesRejected          uint64    `json:"config_changes_rejected"`
	ConfigChangesApplicationFailed uint64    `json:"config_changes_application_failed"`
}

func (h *Handlers) handleConfigStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	manager := h.server.ConfigManager()
	if manager == nil {
		writeJSON(w, http.StatusOK, ConfigRuntimeStatus{})
		return
	}
	status := manager.Status()
	var revision string
	if snapshot := manager.Snapshot(); snapshot != nil {
		revision = snapshot.DocumentRevision
	}
	writeJSON(w, http.StatusOK, ConfigRuntimeStatus{
		Enabled:                        true,
		Source:                         status.Source,
		ActiveVersion:                  status.ActiveVersion.Value,
		ActiveHash:                     status.ActiveVersion.Hash,
		DocumentRevision:               revision,
		LastAttempt:                    status.LastAttempt,
		LastSuccess:                    status.LastSuccess,
		ConsecutiveFailures:            status.ConsecutiveFailures,
		LastError:                      status.LastError,
		PendingRestart:                 status.PendingRestart,
		CallbackFailures:               status.CallbackFailures,
		DroppedCallbacks:               status.DroppedCallbacks,
		ConfigChangesAccepted:          status.ConfigChangesAccepted,
		ConfigChangesRejected:          status.ConfigChangesRejected,
		ConfigChangesApplicationFailed: status.ConfigChangesApplicationFailed,
	})
}

func (h *Handlers) handleConfigRefresh(w http.ResponseWriter, r *http.Request) {
	manager := h.server.ConfigManager()
	if manager == nil {
		writeError(w, http.StatusServiceUnavailable, "runtime config manager unavailable")
		return
	}
	if err := manager.Refresh(r.Context()); err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "scheduled"})
}

type SecurityTokenStatus struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

type SecurityStatus struct {
	LegacyBearerConfigured bool                   `json:"legacy_bearer_configured"`
	Tokens                 []SecurityTokenStatus  `json:"tokens"`
	ConsoleConfigured      bool                   `json:"console_configured"`
	ConsoleRole            string                 `json:"console_role,omitempty"`
	AuditEnabled           bool                   `json:"audit_enabled"`
	AuditEntries           int                    `json:"audit_entries"`
	AuditEvents            uint64                 `json:"audit_events_total"`
	AuditPersistence       AuditPersistenceStatus `json:"audit_persistence"`
	AuditSIEM              AuditSIEMStatus        `json:"audit_siem"`
	APIKeysEnabled         bool                   `json:"api_keys_enabled"`
	APIKeysActive          int                    `json:"api_keys_active"`
	MFAEnabled             bool                   `json:"mfa_enabled"`
	MFAEnrolled            bool                   `json:"mfa_enrolled"`
	OIDCEnabled            bool                   `json:"oidc_enabled"`
	OIDCIssuer             string                 `json:"oidc_issuer,omitempty"`
}

func (h *Handlers) handleSecurityStatus(w http.ResponseWriter, r *http.Request) {
	cfg := h.server.Config().API
	tokens := make([]SecurityTokenStatus, 0, len(cfg.Auth.Tokens))
	for _, binding := range cfg.Auth.Tokens {
		tokens = append(tokens, SecurityTokenStatus{Name: binding.Name, Role: defaultRole(binding.Role)})
	}
	entries := h.audit.Entries()
	apiKeysActive := 0
	mfaEnrolled := false
	if h.auth != nil {
		for _, key := range h.auth.listAPIKeys(time.Now()) {
			if key.Active {
				apiKeysActive++
			}
		}
		mfaEnrolled, _, _, _ = h.auth.mfaSummary()
	}
	writeJSON(w, http.StatusOK, SecurityStatus{
		LegacyBearerConfigured: cfg.Auth.BearerToken != "",
		Tokens:                 tokens,
		ConsoleConfigured:      cfg.Console.Username != "",
		ConsoleRole:            defaultRole(cfg.Console.Role),
		AuditEnabled:           true,
		AuditEntries:           len(entries),
		AuditEvents:            h.audit.Total(),
		AuditPersistence:       h.audit.PersistenceStatus(),
		AuditSIEM:              h.audit.SIEMStatus(),
		APIKeysEnabled:         cfg.Auth.APIKeys.Enabled,
		APIKeysActive:          apiKeysActive,
		MFAEnabled:             cfg.Auth.MFA.Enabled,
		MFAEnrolled:            mfaEnrolled,
		OIDCEnabled:            cfg.Auth.OIDC.Enabled,
		OIDCIssuer:             cfg.Auth.OIDC.Issuer,
	})
}

func (h *Handlers) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "healthy"})
}
