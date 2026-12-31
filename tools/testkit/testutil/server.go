// Package testutil provides helpers for integration tests that need a real
// in-process LiveForge server.
package testutil

import (
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/module/api"
	"github.com/im-pingo/liveforge/module/auth"
	gb28181mod "github.com/im-pingo/liveforge/module/gb28181"
	"github.com/im-pingo/liveforge/module/httpstream"
	"github.com/im-pingo/liveforge/module/rtmp"
	"github.com/im-pingo/liveforge/module/rtsp"
	sipmod "github.com/im-pingo/liveforge/module/sip"
	sipgwmod "github.com/im-pingo/liveforge/module/sipgateway"
	"github.com/im-pingo/liveforge/module/srt"
	"github.com/im-pingo/liveforge/module/webrtc"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

// Option configures the test server's Config before startup.
type Option func(*config.Config)

// WithRTMP enables the RTMP module on an auto-allocated port.
func WithRTMP() Option {
	return func(c *config.Config) {
		c.RTMP.Enabled = true
		c.RTMP.Listen = allocTCPAddr()
		if c.RTMP.ChunkSize == 0 {
			c.RTMP.ChunkSize = 4096
		}
	}
}

// WithRTSP enables the RTSP module on an auto-allocated port.
func WithRTSP() Option {
	return func(c *config.Config) {
		c.RTSP.Enabled = true
		c.RTSP.Listen = allocTCPAddr()
	}
}

// WithSRT enables the SRT module on an auto-allocated port.
// SRT uses UDP internally, so the port is allocated via UDP.
func WithSRT() Option {
	return func(c *config.Config) {
		c.SRT.Enabled = true
		c.SRT.Listen = allocUDPAddr()
	}
}

// WithWebRTC enables the WebRTC module (WHIP/WHEP HTTP signaling) on an
// auto-allocated port.
func WithWebRTC() Option {
	return func(c *config.Config) {
		c.WebRTC.Enabled = true
		c.WebRTC.Listen = allocTCPAddr()
		c.WebRTC.ICELite = true
	}
}

// WithHTTPStream enables the HTTP streaming module (FLV/TS/FMP4/HLS/DASH) on
// an auto-allocated port.
func WithHTTPStream() Option {
	return func(c *config.Config) {
		c.HTTP.Enabled = true
		c.HTTP.Listen = allocTCPAddr()
	}
}

// WithLLHLS enables Low-Latency HLS with the specified container format.
// Valid containers are "fmp4" and "ts". This option also enables HTTP streaming
// if not already enabled.
func WithLLHLS(container string) Option {
	return func(c *config.Config) {
		if !c.HTTP.Enabled {
			c.HTTP.Enabled = true
			c.HTTP.Listen = allocTCPAddr()
		}
		c.HTTP.LLHLS.Enabled = true
		c.HTTP.LLHLS.Container = container
		if c.HTTP.LLHLS.PartDuration == 0 {
			c.HTTP.LLHLS.PartDuration = 0.2
		}
		if c.HTTP.LLHLS.SegmentCount == 0 {
			c.HTTP.LLHLS.SegmentCount = 4
		}
	}
}

// WithWebSocket enables WebSocket playback on the HTTP stream listener.
func WithWebSocket() Option {
	return func(c *config.Config) {
		c.WS.Enabled = true
		if c.WS.Path == "" {
			c.WS.Path = "/ws/{stream}.{format}"
		}
	}
}

// WithAPI enables the management API module on an auto-allocated port.
func WithAPI() Option {
	return func(c *config.Config) {
		c.API.Enabled = true
		c.API.Listen = allocTCPAddr()
	}
}

// WithAuth enables token-based authentication for both publish and subscribe.
func WithAuth(secret string) Option {
	return func(c *config.Config) {
		c.Auth.Publish.Mode = "token"
		c.Auth.Publish.Token.Secret = secret
		c.Auth.Subscribe.Mode = "token"
		c.Auth.Subscribe.Token.Secret = secret
	}
}

// WithAudioCodec enables the optional audio transcoding path for test streams.
func WithAudioCodec() Option {
	return func(c *config.Config) {
		c.AudioCodec.Enabled = true
	}
}

// WithSIP enables the SIP module on an auto-allocated UDP port.
func WithSIP() Option {
	return func(c *config.Config) {
		c.SIP.Enabled = true
		c.SIP.Listen = allocUDPAddr()
		c.SIP.Transport = []string{"udp"}
		c.SIP.ServerID = "34020000002000000001"
		c.SIP.Domain = "3402000000"
	}
}

// WithGB28181 enables the GB28181 module with auto-allocated RTP ports.
// Requires WithSIP() to be used as well.
func WithGB28181() Option {
	return func(c *config.Config) {
		c.GB28181.Enabled = true
		c.GB28181.StreamPrefix = "gb28181"
		c.GB28181.Keepalive.Timeout = time.Minute
		c.GB28181.RTPPortRange = allocUDPPortRange(8,
			addressPortRange(c.SIP.Listen), c.SIP.Gateway.RTPPortRange)
	}
}

// WithSIPGateway enables the SIP gateway and its persistent loopback lab.
// Requires WithSIP() to be used as well.
func WithSIPGateway() Option {
	return func(c *config.Config) {
		c.SIP.Gateway.Enabled = true
		c.SIP.Gateway.StreamPrefix = "sip"
		c.SIP.Gateway.Codecs = []string{"PCMA", "PCMU"}
		c.SIP.Gateway.MaxCalls = 8
		c.SIP.Gateway.RTPPortRange = allocUDPPortRange(8,
			addressPortRange(c.SIP.Listen), c.GB28181.RTPPortRange)
	}
}

// TestServer wraps a running LiveForge server for integration testing.
type TestServer struct {
	server *core.Server
	cfg    *config.Config

	shutdownOnce sync.Once
}

// StartTestServer creates and starts a LiveForge server configured via the
// supplied options. Each option typically enables one protocol module with an
// auto-allocated listen address. The server is automatically shut down when the
// test completes via t.Cleanup.
func StartTestServer(t *testing.T, opts ...Option) *TestServer {
	t.Helper()

	cfg := defaultConfig()
	for _, opt := range opts {
		opt(cfg)
	}

	s := core.NewServer(cfg)
	if cfg.AudioCodec.Enabled {
		s.StreamHub().SetAudioCodecEnabled(true)
	}

	// Register modules based on what the options enabled.
	// Order matters: modules that register API handlers (e.g. GB28181) must
	// be registered before the API module so their handlers are available when
	// the API mux is built during Init.
	if cfg.RTMP.Enabled {
		s.RegisterModule(rtmp.NewModule())
	}
	if cfg.RTSP.Enabled {
		s.RegisterModule(rtsp.NewModule())
	}
	if cfg.SRT.Enabled {
		s.RegisterModule(srt.NewModule())
	}
	if cfg.WebRTC.Enabled {
		s.RegisterModule(webrtc.NewModule())
	}
	if cfg.HTTP.Enabled {
		s.RegisterModule(httpstream.NewModule())
	}
	if cfg.Auth.Publish.Mode != "" || cfg.Auth.Subscribe.Mode != "" {
		s.RegisterModule(auth.NewModule())
	}

	// SIP must be registered before GB28181 because GB28181 needs the SIP service.
	var sipModule *sipmod.Module
	if cfg.SIP.Enabled {
		sipModule = sipmod.NewModule()
		s.RegisterModule(sipModule)
	}
	if cfg.GB28181.Enabled {
		if sipModule == nil {
			t.Fatal("WithGB28181 requires WithSIP")
		}
		s.RegisterModule(gb28181mod.NewModule(sipModule.Service()))
	}
	if cfg.SIP.Gateway.Enabled {
		if sipModule == nil {
			t.Fatal("WithSIPGateway requires WithSIP")
		}
		s.RegisterModule(sipgwmod.NewModule(sipModule.Service()))
	}

	// API module must be registered last so cross-module handlers are available.
	if cfg.API.Enabled {
		s.RegisterModule(api.NewModule())
	}

	if err := s.Init(); err != nil {
		t.Fatalf("StartTestServer: Init failed: %v", err)
	}

	ts := &TestServer{server: s, cfg: cfg}
	t.Cleanup(ts.Shutdown)

	return ts
}

// RTMPAddr returns the RTMP listen address, or "" if RTMP is not enabled.
func (ts *TestServer) RTMPAddr() string {
	if !ts.cfg.RTMP.Enabled {
		return ""
	}
	return ts.cfg.RTMP.Listen
}

// RTSPAddr returns the RTSP listen address, or "" if RTSP is not enabled.
func (ts *TestServer) RTSPAddr() string {
	if !ts.cfg.RTSP.Enabled {
		return ""
	}
	return ts.cfg.RTSP.Listen
}

// SRTAddr returns the SRT listen address, or "" if SRT is not enabled.
func (ts *TestServer) SRTAddr() string {
	if !ts.cfg.SRT.Enabled {
		return ""
	}
	return ts.cfg.SRT.Listen
}

// WebRTCAddr returns the WebRTC HTTP signaling address, or "" if WebRTC is not
// enabled.
func (ts *TestServer) WebRTCAddr() string {
	if !ts.cfg.WebRTC.Enabled {
		return ""
	}
	return ts.cfg.WebRTC.Listen
}

// HTTPAddr returns the HTTP streaming listen address, or "" if HTTP streaming
// is not enabled.
func (ts *TestServer) HTTPAddr() string {
	if !ts.cfg.HTTP.Enabled {
		return ""
	}
	return ts.cfg.HTTP.Listen
}

// APIAddr returns the API listen address, or "" if the API is not enabled.
func (ts *TestServer) APIAddr() string {
	if !ts.cfg.API.Enabled {
		return ""
	}
	return ts.cfg.API.Listen
}

// SIPAddr returns the SIP listen address, or "" if SIP is not enabled.
func (ts *TestServer) SIPAddr() string {
	if !ts.cfg.SIP.Enabled {
		return ""
	}
	return ts.cfg.SIP.Listen
}

// Config returns the server configuration.
func (ts *TestServer) Config() *config.Config {
	return ts.cfg
}

// ModuleByName returns a registered module for integration tests that exercise
// the module's exported control-plane contract.
func (ts *TestServer) ModuleByName(name string) core.Module {
	return ts.server.ModuleByName(name)
}

// StreamHasVideoGOP reports whether a published stream has a decodable video
// start point available for playback integration tests.
func (ts *TestServer) StreamHasVideoGOP(streamKey string) bool {
	stream, ok := ts.server.StreamHub().Find(streamKey)
	return ok && stream.Publisher() != nil && stream.GOPCacheDetail().VideoFrames > 0
}

// StreamHasAudio reports whether the active publisher declares codec and at
// least one audio frame has reached the shared stream hub.
func (ts *TestServer) StreamHasAudio(streamKey string, codec avframe.CodecType) bool {
	stream, ok := ts.server.StreamHub().Find(streamKey)
	if !ok || stream.Publisher() == nil {
		return false
	}
	info := stream.Publisher().MediaInfo()
	return info != nil && info.AudioCodec == codec && stream.Stats().AudioFrames > 0
}

// Shutdown stops the server. It is safe to call multiple times; only the first
// call performs the actual shutdown.
func (ts *TestServer) Shutdown() {
	ts.shutdownOnce.Do(func() {
		ts.server.Shutdown()
	})
}

// defaultConfig returns a minimal Config with all modules disabled and sensible
// defaults for fields that the server/modules require.
func defaultConfig() *config.Config {
	return &config.Config{
		Server: config.ServerConfig{
			Name:     "liveforge-test",
			LogLevel: "error",
		},
		Stream: config.StreamConfig{
			GOPCache:       true,
			GOPCacheNum:    1,
			RingBufferSize: 1024,
		},
	}
}

// allocTCPAddr binds a TCP listener on 127.0.0.1:0, captures the
// kernel-assigned address, then closes the listener. The returned address is in
// "host:port" form and is free to be reused immediately.
func allocTCPAddr() string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic("allocTCPAddr: " + err.Error())
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

// allocUDPAddr binds a UDP socket on 127.0.0.1:0, captures the
// kernel-assigned address, then closes the socket. This is used for protocols
// that listen on UDP (e.g., SRT).
func allocUDPAddr() string {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		panic("allocUDPAddr: " + err.Error())
	}
	addr := conn.LocalAddr().String()
	conn.Close()
	return addr
}

// allocUDPPortRange returns a free even-aligned range of pairCount RTP/RTCP
// pairs for a test server. The starting port is randomized so test binaries of
// different packages, which go test runs in parallel, do not probe and bind
// the same ports.
func allocUDPPortRange(pairCount int, excluded ...[]int) []int {
	const (
		// Stay below 32768: Linux assigns ephemeral ports from 32768-60999
		// (macOS and Windows from 49152), so a band inside that range can
		// have ports stolen by kernel-assigned sockets from parallel package
		// test binaries. 10000-10010 is the fixed RTSP test band, 22000-29999
		// belongs to the gb28181 lab tests, and 30000-40000 is the RTSP
		// default range.
		minimumPort = 12000
		maximumPort = 19999
	)
	portCount := pairCount * 2
	if pairCount <= 0 || portCount > maximumPort-minimumPort+1 {
		panic("allocUDPPortRange: invalid pair count")
	}
	startCount := (maximumPort-minimumPort-portCount+1)/2 + 1
	startPort := minimumPort + 2*allocUDPPortRangeOffset(startCount)
	ports, ok := probeUDPPortRange(minimumPort, maximumPort, pairCount, startPort, excluded...)
	if !ok {
		panic("allocUDPPortRange: no contiguous UDP range available")
	}
	return ports
}

// allocUDPPortRangeOffset returns an offset in [0, count) derived from the
// kernel's ephemeral UDP port assignment.
func allocUDPPortRangeOffset(count int) int {
	if count <= 1 {
		return 0
	}
	probe, err := net.ListenUDP("udp", &net.UDPAddr{})
	if err != nil {
		return 0
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	_ = probe.Close()
	return port % count
}

// probeUDPPortRange scans even-aligned starts from startPort through maxPort
// and wraps around to minPort. It returns the first block of pairCount
// RTP/RTCP pairs that overlaps no excluded range and whose ports can all be
// bound on the wildcard address at once, matching how the modules bind their
// RTP ports. The probe reservations are released before it returns.
func probeUDPPortRange(minPort, maxPort, pairCount, startPort int, excluded ...[]int) ([]int, bool) {
	portCount := pairCount * 2
	if pairCount <= 0 || minPort < 1 || maxPort > 65535 || portCount > maxPort-minPort+1 {
		return nil, false
	}
	firstStart := minPort
	if firstStart%2 != 0 {
		firstStart++
	}
	startCount := (maxPort-portCount+1-firstStart)/2 + 1
	if startCount <= 0 {
		return nil, false
	}
	index := 0
	if startPort > firstStart {
		index = (startPort - firstStart + 1) / 2
	}
	index %= startCount
	for attempt := 0; attempt < startCount; attempt++ {
		start := firstStart + 2*((index+attempt)%startCount)
		end := start + portCount - 1
		if overlapsExcludedUDPRange(start, end, excluded) {
			continue
		}
		if udpRangeBindable(start, end) {
			return []int{start, end}, true
		}
	}
	return nil, false
}

func overlapsExcludedUDPRange(start, end int, excluded [][]int) bool {
	for _, other := range excluded {
		if len(other) == 2 && start <= other[1] && other[0] <= end {
			return true
		}
	}
	return false
}

// udpRangeBindable reports whether every port in [start, end] can be bound on
// the wildcard UDP address at once. The reservations are released before it
// returns.
func udpRangeBindable(start, end int) bool {
	reservations := make([]*net.UDPConn, 0, end-start+1)
	for port := start; port <= end; port++ {
		conn, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
		if err != nil {
			break
		}
		reservations = append(reservations, conn)
	}
	for _, conn := range reservations {
		_ = conn.Close()
	}
	return len(reservations) == end-start+1
}

func addressPortRange(address string) []int {
	_, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 {
		return nil
	}
	return []int{port, port}
}
