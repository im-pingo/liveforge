package api

import (
	"net/http"
	"net/http/pprof" // #nosec G108 -- pprof handlers are mounted only on the authenticated management mux, never on http.DefaultServeMux

	"github.com/im-pingo/liveforge/core"
)

// RegisterRoutes registers all API and console routes on the given mux.
// This allows any HTTP server (httpstream, standalone API, etc.) to serve the management API.
func RegisterRoutes(mux *http.ServeMux, s *core.Server) {
	registerRoutes(mux, s, nil)
}

func registerRoutes(mux *http.ServeMux, s *core.Server, audit *AuditStore) {
	registerRoutesWithAuth(mux, s, audit, nil)
}

func registerRoutesWithAuth(mux *http.ServeMux, s *core.Server, audit *AuditStore, auth *authState) {
	h := newHandlersWithAuditAndAuth(s, audit, auth)
	registerMCPRoute(mux, s, audit)
	registerMCPOAuthRoutes(mux, s)
	mux.HandleFunc("GET /api/v1/streams", h.handleStreams)
	mux.HandleFunc("GET /api/v1/server/info", h.handleServerInfo)
	mux.HandleFunc("GET /api/v1/server/stats", h.handleServerStats)
	mux.HandleFunc("GET /api/v1/server/config", h.handleConfigStatus)
	mux.HandleFunc("GET /api/v1/server/config/document", h.handleConfigDocument)
	mux.HandleFunc("GET /api/v1/server/config/schema", h.handleConfigSchema)
	mux.HandleFunc("POST /api/v1/server/config/validate", h.handleConfigValidate)
	mux.HandleFunc("POST /api/v1/server/config/apply", h.handleConfigApply)
	mux.HandleFunc("GET /api/v1/server/config/history", h.handleConfigHistory)
	mux.HandleFunc("GET /api/v1/server/config/history/{revision}", h.handleConfigHistoryDocument)
	mux.HandleFunc("POST /api/v1/server/config/rollback", h.handleConfigRollback)
	mux.HandleFunc("POST /api/v1/server/config/refresh", h.handleConfigRefresh)
	mux.HandleFunc("GET /api/v1/server/health", h.handleHealth)
	mux.HandleFunc("GET /api/v1/audit", h.handleAudit)
	mux.HandleFunc("GET /api/v1/security/status", h.handleSecurityStatus)
	mux.HandleFunc("GET /api/v1/auth/api-keys", h.handleAPIKeyList)
	mux.HandleFunc("POST /api/v1/auth/api-keys", h.handleAPIKeyCreate)
	mux.HandleFunc("DELETE /api/v1/auth/api-keys/{id}", h.handleAPIKeyRevoke)
	mux.HandleFunc("GET /api/v1/auth/mfa/status", h.handleMFAStatus)
	mux.HandleFunc("POST /api/v1/auth/mfa/enroll", h.handleMFAEnroll)
	mux.HandleFunc("POST /api/v1/auth/mfa/activate", h.handleMFAActivate)
	mux.HandleFunc("POST /api/v1/auth/mfa/disable", h.handleMFADisable)
	mux.HandleFunc("GET /api/v1/tenants", h.handleTenants)
	mux.HandleFunc("GET /api/v1/sipgateway/calls", h.handleSIPGatewayCalls)
	mux.HandleFunc("GET /api/v1/sipgateway/test", h.handleSIPGatewaySelfTest)
	mux.HandleFunc("GET /api/v1/sipgateway/lab/sessions", h.handleSIPGatewayLabSessions)
	mux.HandleFunc("POST /api/v1/sipgateway/lab/sessions", h.handleSIPGatewayLabSessions)
	mux.HandleFunc("DELETE /api/v1/sipgateway/lab/sessions/{id}", h.handleSIPGatewayLabSession)
	mux.HandleFunc("POST /api/v1/sipgateway/calls", h.handleSIPGatewayDial)
	mux.HandleFunc("GET /api/v1/sipgateway/calls/{call_id}", h.handleSIPGatewayCall)
	mux.HandleFunc("DELETE /api/v1/sipgateway/calls/{call_id}", h.handleSIPGatewayCall)
	mux.HandleFunc("GET /api/v1/cluster/status", h.handleClusterStatus)
	mux.HandleFunc("GET /api/v1/recordings", h.handleRecordings)
	mux.HandleFunc("GET /api/v1/recordings/status", h.handleRecordingStatus)
	mux.HandleFunc("GET /api/v1/recordings/{recording_path...}", h.handleRecordingRoute)
	mux.HandleFunc("DELETE /api/v1/recordings/{recording_path...}", h.handleRecordingRoute)
	mux.HandleFunc("GET /api/v1/dvr/status", h.handleDVRStatus)
	mux.HandleFunc("GET /api/v1/dvr/sessions/{stream_key...}", h.handleDVRSession)
	mux.HandleFunc("GET /api/v1/replays", h.handleReplays)
	mux.HandleFunc("GET /api/v1/replays/shares", h.handleReplayShares)
	mux.HandleFunc("POST /api/v1/replays/shares", h.handleReplayShareCreate)
	mux.HandleFunc("DELETE /api/v1/replays/shares/{id}", h.handleReplayShareRevoke)
	mux.HandleFunc("GET /replay/{token}", h.handleReplayPage)
	mux.HandleFunc("GET /replay/{token}/media", h.handleReplayMedia)
	mux.HandleFunc("GET /api/v1/gb28181/lab/sessions", h.handleGB28181LabSessions)
	mux.HandleFunc("POST /api/v1/gb28181/lab/sessions", h.handleGB28181LabSessions)
	mux.HandleFunc("DELETE /api/v1/gb28181/lab/sessions/{id}", h.handleGB28181LabSession)
	mux.HandleFunc("DELETE /api/v1/streams/", h.handleStreamDelete)
	mux.HandleFunc("POST /api/v1/streams/", h.handleKick)
	mux.HandleFunc("GET /api/v1/streams/", h.handleStreamDetail)
	mux.HandleFunc("POST /api/v1/watch/tokens", h.handleWatchToken)
	mux.HandleFunc("POST /api/v1/qoe", h.handleQoEReport)
	mux.HandleFunc("GET /api/v1/qoe/summary", h.handleQoESummary)
	mux.HandleFunc("GET /api/v1/events/timeline", h.handleEventTimeline)
	mux.HandleFunc("GET /watch/{key...}", h.handleWatchPage)
	mux.HandleFunc("GET /embed/{key...}", h.handleEmbedPage)
	mux.Handle("GET /sdk/", sdkHandler())
	mux.HandleFunc("GET /console/oidc/login", h.handleOIDCLogin)
	mux.HandleFunc("GET /console/oidc/callback", h.handleOIDCCallback)
	mux.HandleFunc("GET /console", h.handleConsole)
	mux.HandleFunc("GET /console/publish", h.handleConsole)
	mux.HandleFunc("GET /console/ai", h.handleConsole)
	mux.HandleFunc("GET /console/cert.pem", h.handleCertDownload)
	mux.HandleFunc("GET /debug/webrtc", h.handleDebugWebRTC)
	mux.Handle("GET /console/static/", staticHandler())

	// pprof endpoints (protected by API auth middleware)
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)

	// Register cross-module API handlers (e.g., WebSocket notifications).
	for pattern, handler := range s.APIHandlers() {
		mux.Handle(pattern, handler)
	}
}
