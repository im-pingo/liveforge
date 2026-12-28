package webrtc

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/ratelimit"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/interceptor/pkg/gcc"
	"github.com/pion/webrtc/v4"
)

// Module implements the WebRTC WHIP/WHEP module.
type Module struct {
	server               *core.Server
	api                  *webrtc.API
	sessions             sync.Map // sessionID -> *Session
	statusMu             sync.Mutex
	statusTombstones     map[string]sessionStatusTombstone
	statusTombstoneOrder []string
	listener             net.Listener
	httpSrv              *http.Server
	limiter              *ratelimit.Limiter
	limiterMu            sync.RWMutex
	rateCfg              config.RateLimitConfig
	wg                   sync.WaitGroup
	admissionMu          sync.Mutex
	closing              bool
	setupWG              sync.WaitGroup
	peerConnectionMu     sync.Mutex
	latestBWE            chan cc.BandwidthEstimator
	rtpStats             *rtpStatsInterceptorFactory
	nextInitialBitrate   int64 // per-session override, set before NewPeerConnection
	nextInitialBitrateMu sync.Mutex
	whepTrackFactory     whepTrackFactory
	// whepAdmissionHook is nil in production; tests set it to end a publisher
	// generation at an exact WHEP admission stage.
	whepAdmissionHook func(whepAdmissionStage)

	metadataMu       sync.Mutex
	metadataChannels map[string]map[*metadataChannel]struct{}
}

// NewModule creates a new WebRTC module.
func NewModule() *Module {
	return &Module{
		metadataChannels: make(map[string]map[*metadataChannel]struct{}),
	}
}

// Name returns the module name.
func (m *Module) Name() string { return "webrtc" }

// Init sets up the pion WebRTC API and starts the HTTP signaling server.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config()

	// Configure pion SettingEngine.
	se := webrtc.SettingEngine{}

	// ICE Lite: server skips candidate gathering and connectivity checks.
	// Ideal for directly-accessible servers (no NAT). Makes ICE instant.
	if cfg.WebRTC.ICELite {
		se.SetLite(true)
		slog.Info("ICE Lite enabled", "module", "webrtc")
	}

	// Set UDP port range for ICE candidates.
	if len(cfg.WebRTC.UDPPortRange) == 2 {
		se.SetEphemeralUDPPortRange(uint16(cfg.WebRTC.UDPPortRange[0]), uint16(cfg.WebRTC.UDPPortRange[1]))
	}

	// Set external candidate IPs if configured.
	if len(cfg.WebRTC.Candidates) > 0 {
		se.SetICEAddressRewriteRules(webrtc.ICEAddressRewriteRule{
			External:        cfg.WebRTC.Candidates,
			AsCandidateType: webrtc.ICECandidateTypeHost,
		})
	}

	// Include loopback (127.0.0.1) as an ICE host candidate so same-host clients
	// connect via loopback UDP instead of the LAN interface, avoiding packet loss.
	se.SetIncludeLoopbackCandidate(true)

	me := &webrtc.MediaEngine{}
	if err := registerCodecs(me); err != nil {
		return err
	}

	// Register interceptors.
	//
	// pion's Chain.BindLocalStream iterates in registration order, each
	// interceptor wrapping the previous writer. The LAST registered is
	// closest to the application for outgoing RTP. Registration order:
	//   1. GCC (cc.Interceptor) — closest to network, pacer queues here
	//   2. TWCC HeaderExtension — adds transport-cc ext to RTP headers
	//   3. Default interceptors (NACK, RTCP reports, stats, TWCC sender)
	//
	// Outgoing chain: App → defaults → TWCC hdr ext (sets ext on header)
	//   → GCC pacer (queues; on drain reads ext via OnSent) → network
	ir := &interceptor.Registry{}
	m.rtpStats = newRTPStatsInterceptorFactory()
	ir.Add(m.rtpStats)

	// Register GCC congestion control interceptor FIRST if enabled.
	// GCC's LeakyBucketPacer queues RTP packets and drains at the
	// estimated bitrate. On drain, feedbackAdapter.OnSent reads the
	// transport-cc header extension from each packet to track departure
	// times. This extension must already be present when the packet is
	// queued, which is why the TWCC HeaderExtensionInterceptor is
	// registered AFTER GCC (closer to app in the chain).
	if cfg.WebRTC.GCC.Enabled {
		bweFactory, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) {
			gccCfg := m.gccConfig()
			// Use per-session override if set by WHEP handler (based on
			// the stream's actual bitrate), otherwise fall back to config.
			initialBitrate := gccCfg.InitialBitrate
			m.nextInitialBitrateMu.Lock()
			if m.nextInitialBitrate > 0 {
				initialBitrate = int(m.nextInitialBitrate)
				m.nextInitialBitrate = 0
			}
			m.nextInitialBitrateMu.Unlock()

			return gcc.NewSendSideBWE(
				gcc.SendSideBWEInitialBitrate(initialBitrate),
				gcc.SendSideBWEMinBitrate(gccCfg.MinBitrate),
				gcc.SendSideBWEMaxBitrate(gccCfg.MaxBitrate),
			)
		})
		if err != nil {
			return fmt.Errorf("webrtc: create GCC interceptor: %w", err)
		}
		m.latestBWE = make(chan cc.BandwidthEstimator, 1)
		bweFactory.OnNewPeerConnection(func(id string, estimator cc.BandwidthEstimator) {
			select {
			case m.latestBWE <- estimator:
			default:
			}
		})
		ir.Add(bweFactory)

		// Register TWCC HeaderExtensionInterceptor AFTER GCC.
		// RegisterDefaultInterceptors does NOT include this — it only
		// registers the TWCC SenderInterceptor (generates TWCC RTCP for
		// received streams). The HeaderExtensionInterceptor is what
		// actually adds transport-cc sequence numbers to outgoing RTP
		// headers, which GCC's feedbackAdapter.OnSent requires.
		if err := webrtc.ConfigureTWCCHeaderExtensionSender(me, ir); err != nil {
			return fmt.Errorf("webrtc: configure TWCC header extension: %w", err)
		}
	}

	// Register default interceptors (NACK, RTCP reports, stats, TWCC sender).
	if err := webrtc.RegisterDefaultInterceptors(me, ir); err != nil {
		return err
	}

	m.api = webrtc.NewAPI(
		webrtc.WithSettingEngine(se),
		webrtc.WithMediaEngine(me),
		webrtc.WithInterceptorRegistry(ir),
	)

	// Start HTTP signaling server (auto-TLS so WHIP/WHEP work from HTTPS console).
	ln, err := s.MakeListenerAutoTLS(cfg.WebRTC.Listen, cfg.WebRTC.TLS)
	if err != nil {
		return err
	}
	m.listener = ln

	mux := http.NewServeMux()
	mux.HandleFunc("POST /webrtc/whip/{path...}", m.handleWHIP)
	mux.HandleFunc("POST /webrtc/whep/{path...}", m.handleWHEP)
	// GET patterns also serve HEAD.
	mux.HandleFunc("GET /webrtc/whip/{path...}", m.handleWHIPEndpointGet)
	mux.HandleFunc("GET /webrtc/whep/{path...}", m.handleWHEPEndpointGet)
	mux.HandleFunc("GET /webrtc/session/{id}", m.handleSessionGet)
	mux.HandleFunc("DELETE /webrtc/session/{id}", m.handleDelete)
	mux.HandleFunc("PATCH /webrtc/session/{id}", m.handlePatch)
	mux.HandleFunc("GET /webrtc/session/{id}/status", m.handleStatus)
	mux.HandleFunc("OPTIONS /{path...}", m.handleOptions)

	if rl := cfg.Limits.RateLimit; rl.Enabled && rl.Rate > 0 {
		m.limiter = ratelimit.NewWithTrustedProxies(rl.Rate, rl.Burst, rl.TrustedProxies)
	}
	m.rateCfg = cfg.Limits.RateLimit
	// CORS wraps the rate limiter so browsers can read 429 responses.
	limited := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.limiterMu.RLock()
		limiter := m.limiter
		m.limiterMu.RUnlock()
		if limiter != nil && !limiter.AllowRequest(r) {
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		mux.ServeHTTP(w, r)
	})
	m.httpSrv = &http.Server{
		Handler:           corsMiddleware(limited),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	proto := "http"
	if s.HasTLS() && (cfg.WebRTC.TLS == nil || *cfg.WebRTC.TLS) {
		proto = "https"
	}
	slog.Info("listening", "module", "webrtc", "proto", proto, "addr", ln.Addr())

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		if err := m.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			slog.Error("serve error", "module", "webrtc", "error", err)
		}
	}()

	return nil
}

// Hooks returns the module's event hooks (none for WebRTC).
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{
			Event:    core.EventMetadata,
			Mode:     core.HookSync,
			Consumer: "webrtc-metadata",
			Handler:  m.onMetadataEvent,
		},
	}
}

// OnReload makes updated GCC bitrate bounds and ICE server credentials
// available to new sessions. GCC enablement, listener, ICE mode, candidates,
// and port ranges remain restart-required because they shape the Pion API.
func (m *Module) OnReload(s *core.Server) error {
	rl := s.Config().Limits.RateLimit
	m.limiterMu.RLock()
	unchanged := reflect.DeepEqual(m.rateCfg, rl)
	m.limiterMu.RUnlock()
	if unchanged {
		return nil
	}
	var next *ratelimit.Limiter
	if rl.Enabled && rl.Rate > 0 {
		next = ratelimit.NewWithTrustedProxies(rl.Rate, rl.Burst, rl.TrustedProxies)
	}
	m.limiterMu.Lock()
	old := m.limiter
	m.limiter = next
	m.rateCfg = rl
	m.limiterMu.Unlock()
	if old != nil {
		old.Close()
	}
	return nil
}

func (m *Module) gccConfig() config.GCCConfig {
	if m.server == nil {
		return config.GCCConfig{}
	}
	return m.server.Config().WebRTC.GCC
}

// Close shuts down all sessions and the HTTP server.
func (m *Module) Close() error {
	m.admissionMu.Lock()
	m.closing = true
	m.admissionMu.Unlock()

	if m.httpSrv != nil {
		_ = m.httpSrv.Close()
	}
	m.setupWG.Wait()

	// No setup handler can add a session after this final drain begins.
	m.sessions.Range(func(key, value any) bool {
		if sess, ok := value.(*Session); ok {
			sess.Close()
		}
		return true
	})

	m.limiterMu.Lock()
	limiter := m.limiter
	m.limiter = nil
	m.limiterMu.Unlock()
	if limiter != nil {
		limiter.Close()
	}
	m.closeMetadataChannels()
	m.wg.Wait()
	slog.Info("stopped", "module", "webrtc")
	return nil
}

func (m *Module) beginSetup() bool {
	m.admissionMu.Lock()
	defer m.admissionMu.Unlock()
	if m.closing {
		return false
	}
	m.setupWG.Add(1)
	return true
}

func (m *Module) endSetup() {
	m.setupWG.Done()
}

func (m *Module) isClosing() bool {
	m.admissionMu.Lock()
	defer m.admissionMu.Unlock()
	return m.closing
}

func (m *Module) newPeerConnection(configuration webrtc.Configuration, initialBitrate int64) (*webrtc.PeerConnection, *rtpPeerStats, cc.BandwidthEstimator, error) {
	m.peerConnectionMu.Lock()
	defer m.peerConnectionMu.Unlock()

	if initialBitrate > 0 {
		m.nextInitialBitrateMu.Lock()
		m.nextInitialBitrate = initialBitrate
		m.nextInitialBitrateMu.Unlock()
	}
	pc, err := m.api.NewPeerConnection(configuration)
	var transportStats *rtpPeerStats
	select {
	case transportStats = <-m.rtpStats.created:
	default:
	}
	var bwe cc.BandwidthEstimator
	if m.latestBWE != nil {
		select {
		case bwe = <-m.latestBWE:
		default:
		}
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if transportStats == nil {
		_ = pc.Close()
		return nil, nil, nil, fmt.Errorf("webrtc: RTP transport statistics unavailable")
	}
	return pc, transportStats, bwe, nil
}

// Addr returns the listener address (useful for tests).
func (m *Module) Addr() net.Addr {
	if m.listener != nil {
		return m.listener.Addr()
	}
	return nil
}

// storeSession stores a fully initialized session unless shutdown has started.
func (m *Module) storeSession(s *Session) bool {
	m.admissionMu.Lock()
	defer m.admissionMu.Unlock()
	s.cleanupMu.Lock()
	defer s.cleanupMu.Unlock()
	if m.closing || s.closed {
		return false
	}
	m.sessions.Store(s.resource, s)
	return true
}

// removeSession removes a session from the session map.
func (m *Module) removeSession(s *Session) {
	m.sessions.Delete(s.resource)
	if status, ok := s.statusResponse(); ok {
		m.storeStatusTombstone(s.resource, status)
	}
}

// findSession looks up a session by the resource segment of its URL.
func (m *Module) findSession(resource string) (*Session, bool) {
	v, ok := m.sessions.Load(resource)
	if !ok {
		return nil, false
	}
	return v.(*Session), true
}

// iceServersFromConfig converts config ICE servers to pion ICE server structs.
// Returns nil when ICE Lite is enabled (lite agents use host candidates only).
func (m *Module) iceServersFromConfig() []webrtc.ICEServer {
	cfg := m.server.Config()
	if cfg.WebRTC.ICELite {
		return nil
	}
	var servers []webrtc.ICEServer
	for _, s := range cfg.WebRTC.ICEServers {
		servers = append(servers, webrtc.ICEServer{
			URLs:       s.URLs,
			Username:   s.Username,
			Credential: s.Credential,
		})
	}
	return servers
}

// handleDelete handles DELETE /webrtc/session/{id} to tear down a session.
func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) {
	sess, ok := m.findSession(r.PathValue("id"))
	if !ok {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	sess.Close()
	w.WriteHeader(http.StatusOK)
}

// registerCodecs registers the codecs we support. Each codec gets exactly one
// entry (plus RTX) so the SDP answer stays compact and unambiguous.
func registerCodecs(me *webrtc.MediaEngine) error {
	// Audio: Opus and the G.711 codecs used by SIP/GB28181 gateways.
	audioCodecs := []webrtc.RTPCodecParameters{
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:    webrtc.MimeTypeOpus,
				ClockRate:   48000,
				Channels:    2,
				SDPFmtpLine: "minptime=10;useinbandfec=1",
			},
			PayloadType: 111,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypePCMU,
				ClockRate: 8000,
				Channels:  1,
			},
			PayloadType: 0,
		},
		{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypePCMA,
				ClockRate: 8000,
				Channels:  1,
			},
			PayloadType: 8,
		},
	}
	for _, codec := range audioCodecs {
		if err := me.RegisterCodec(codec, webrtc.RTPCodecTypeAudio); err != nil {
			return err
		}
	}

	videoFeedback := []webrtc.RTCPFeedback{
		{Type: "goog-remb"},
		{Type: "ccm", Parameter: "fir"},
		{Type: "nack"},
		{Type: "nack", Parameter: "pli"},
	}

	// Video codecs: one entry per codec + RTX.
	videoCodecs := []struct {
		mime  string
		pt    webrtc.PayloadType
		rtxPT webrtc.PayloadType
		fmtp  string
	}{
		{webrtc.MimeTypeVP8, 96, 97, ""},
		{webrtc.MimeTypeVP9, 98, 99, "profile-id=0"},
		{webrtc.MimeTypeH264, 106, 107, "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"},
		{webrtc.MimeTypeH265, 116, 117, ""},
		{webrtc.MimeTypeAV1, 45, 46, ""},
	}

	for _, c := range videoCodecs {
		if err := me.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:     c.mime,
				ClockRate:    90000,
				SDPFmtpLine:  c.fmtp,
				RTCPFeedback: videoFeedback,
			},
			PayloadType: c.pt,
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return err
		}

		if err := me.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:    webrtc.MimeTypeRTX,
				ClockRate:   90000,
				SDPFmtpLine: fmt.Sprintf("apt=%d", c.pt),
			},
			PayloadType: c.rtxPT,
		}, webrtc.RTPCodecTypeVideo); err != nil {
			return err
		}
	}

	return nil
}

// corsPreflightMaxAge lets browsers reuse a preflight result, so repeated
// PATCH or DELETE requests to one session URL do not each spend a second
// rate-limit token on OPTIONS. Chromium caps the value at 7200 seconds.
const corsPreflightMaxAge = "7200"

// corsMiddleware adds CORS headers for browser-based WebRTC clients.
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, If-Match")
		w.Header().Set("Access-Control-Expose-Headers", "Location, Link, ETag, Accept-Post, Accept-Patch, Retry-After")
		w.Header().Set("Access-Control-Max-Age", corsPreflightMaxAge)
		next.ServeHTTP(w, r)
	})
}
