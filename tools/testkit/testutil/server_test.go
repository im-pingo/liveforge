package testutil

import (
	"net"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestStartTestServer_RTMPOnly(t *testing.T) {
	srv := StartTestServer(t, WithRTMP())

	if addr := srv.RTMPAddr(); addr == "" {
		t.Fatal("RTMPAddr returned empty string")
	}
	if addr := srv.RTSPAddr(); addr != "" {
		t.Errorf("RTSPAddr should be empty when RTSP not enabled, got %q", addr)
	}
	if addr := srv.HTTPAddr(); addr != "" {
		t.Errorf("HTTPAddr should be empty when HTTP not enabled, got %q", addr)
	}
	if addr := srv.APIAddr(); addr != "" {
		t.Errorf("APIAddr should be empty when API not enabled, got %q", addr)
	}
}

func TestStartTestServer_MultipleModules(t *testing.T) {
	srv := StartTestServer(t, WithRTMP(), WithHTTPStream(), WithAPI())

	if addr := srv.RTMPAddr(); addr == "" {
		t.Fatal("RTMPAddr returned empty string")
	}
	if addr := srv.HTTPAddr(); addr == "" {
		t.Fatal("HTTPAddr returned empty string")
	}
	if addr := srv.APIAddr(); addr == "" {
		t.Fatal("APIAddr returned empty string")
	}
	// Disabled modules should return empty.
	if addr := srv.RTSPAddr(); addr != "" {
		t.Errorf("RTSPAddr should be empty, got %q", addr)
	}
	if addr := srv.SRTAddr(); addr != "" {
		t.Errorf("SRTAddr should be empty, got %q", addr)
	}
	if addr := srv.WebRTCAddr(); addr != "" {
		t.Errorf("WebRTCAddr should be empty, got %q", addr)
	}
}

func TestStartTestServer_HTTPReachable(t *testing.T) {
	srv := StartTestServer(t, WithHTTPStream())

	addr := srv.HTTPAddr()
	if addr == "" {
		t.Fatal("HTTPAddr returned empty string")
	}

	// Verify the HTTP server is actually listening by making a request.
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/nonexistent.flv")
	if err != nil {
		t.Fatalf("HTTP request to %s failed: %v", addr, err)
	}
	resp.Body.Close()
	// We don't care about the status code, just that the server responded.
}

func TestStartTestServer_APIReachable(t *testing.T) {
	srv := StartTestServer(t, WithAPI())

	addr := srv.APIAddr()
	if addr == "" {
		t.Fatal("APIAddr returned empty string")
	}

	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/api/streams")
	if err != nil {
		t.Fatalf("HTTP request to %s failed: %v", addr, err)
	}
	resp.Body.Close()
}

func TestStartTestServer_RTMPListening(t *testing.T) {
	srv := StartTestServer(t, WithRTMP())

	addr := srv.RTMPAddr()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("failed to connect to RTMP at %s: %v", addr, err)
	}
	conn.Close()
}

func TestStartTestServer_RTSPListening(t *testing.T) {
	srv := StartTestServer(t, WithRTSP())

	addr := srv.RTSPAddr()
	if addr == "" {
		t.Fatal("RTSPAddr returned empty string")
	}

	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("failed to connect to RTSP at %s: %v", addr, err)
	}
	conn.Close()
}

func TestStartTestServer_ConfigReturned(t *testing.T) {
	srv := StartTestServer(t, WithRTMP(), WithAPI())

	cfg := srv.Config()
	if cfg == nil {
		t.Fatal("Config() returned nil")
	}
	if !cfg.RTMP.Enabled {
		t.Error("RTMP should be enabled in config")
	}
	if !cfg.API.Enabled {
		t.Error("API should be enabled in config")
	}
	if cfg.RTSP.Enabled {
		t.Error("RTSP should not be enabled in config")
	}
}

func TestStartTestServer_WithAuth(t *testing.T) {
	secret := "test-secret-key"
	srv := StartTestServer(t, WithRTMP(), WithAuth(secret))

	cfg := srv.Config()
	if cfg.Auth.Publish.Mode != "token" {
		t.Errorf("expected publish mode 'token', got %q", cfg.Auth.Publish.Mode)
	}
	if cfg.Auth.Publish.Token.Secret != secret {
		t.Errorf("expected publish token secret %q, got %q", secret, cfg.Auth.Publish.Token.Secret)
	}
	if cfg.Auth.Subscribe.Mode != "token" {
		t.Errorf("expected subscribe mode 'token', got %q", cfg.Auth.Subscribe.Mode)
	}
	if cfg.Auth.Subscribe.Token.Secret != secret {
		t.Errorf("expected subscribe token secret %q, got %q", secret, cfg.Auth.Subscribe.Token.Secret)
	}
}

func TestStartTestServer_UniqueAddresses(t *testing.T) {
	srv1 := StartTestServer(t, WithRTMP(), WithHTTPStream())
	srv2 := StartTestServer(t, WithRTMP(), WithHTTPStream())

	if srv1.RTMPAddr() == srv2.RTMPAddr() {
		t.Errorf("two servers should have different RTMP addresses, both got %s", srv1.RTMPAddr())
	}
	if srv1.HTTPAddr() == srv2.HTTPAddr() {
		t.Errorf("two servers should have different HTTP addresses, both got %s", srv1.HTTPAddr())
	}
}

func TestStartTestServer_ShutdownIdempotent(t *testing.T) {
	srv := StartTestServer(t, WithRTMP())
	// Explicit shutdown before t.Cleanup fires should not panic.
	srv.Shutdown()
}

func TestStartTestServer_SIPGatewayAndGB28181Modules(t *testing.T) {
	srv := StartTestServer(t, WithSIP(), WithGB28181(), WithSIPGateway())

	if got, want := srv.server.ModuleNames(), []string{"sip", "gb28181", "sipgateway"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("module order = %v, want %v", got, want)
	}
	if !srv.Config().SIP.Gateway.Enabled {
		t.Fatal("SIP gateway config was not enabled")
	}
}

func TestAllocUDPPortRangeRandomizesStart(t *testing.T) {
	starts := make(map[int]struct{})
	for i := 0; i < 32; i++ {
		portRange := allocUDPPortRange(1)
		if len(portRange) != 2 || portRange[0]%2 != 0 || portRange[1] != portRange[0]+1 {
			t.Fatalf("allocUDPPortRange(1) = %v, want one even-aligned RTP/RTCP pair", portRange)
		}
		starts[portRange[0]] = struct{}{}
	}
	if len(starts) < 2 {
		t.Fatalf("allocUDPPortRange(1) always started at %v, want randomized starts", starts)
	}
}

func TestAllocUDPPortRangeStaysBelowEphemeralRange(t *testing.T) {
	// Linux assigns ephemeral ports from 32768-60999 and macOS and Windows
	// from 49152-65535. A test band at or above 32768 can have its ports
	// stolen by kernel-assigned sockets from parallel package test binaries.
	for i := 0; i < 32; i++ {
		portRange := allocUDPPortRange(1)
		if portRange[1] >= 32768 {
			t.Fatalf("allocUDPPortRange(1) = %v, want ports below the ephemeral range floor 32768", portRange)
		}
	}
}

func TestProbeUDPPortRangeSkipsOccupiedPairs(t *testing.T) {
	base := freeTestUDPBlock(t, 6)
	occupyTestUDPPorts(t, base, base+1)
	portRange, ok := probeUDPPortRange(base, base+5, 1, base)
	if !ok || len(portRange) != 2 || portRange[0] != base+2 || portRange[1] != base+3 {
		t.Fatalf("probeUDPPortRange = %v, %v, want [%d %d]", portRange, ok, base+2, base+3)
	}
}

func TestProbeUDPPortRangeWrapsAround(t *testing.T) {
	base := freeTestUDPBlock(t, 6)
	occupyTestUDPPorts(t, base+2, base+3, base+4, base+5)
	portRange, ok := probeUDPPortRange(base, base+5, 1, base+2)
	if !ok || len(portRange) != 2 || portRange[0] != base || portRange[1] != base+1 {
		t.Fatalf("probeUDPPortRange = %v, %v, want wrapped [%d %d]", portRange, ok, base, base+1)
	}
}

func TestProbeUDPPortRangeSkipsExcludedRanges(t *testing.T) {
	base := freeTestUDPBlock(t, 6)
	portRange, ok := probeUDPPortRange(base, base+5, 1, base, []int{base, base + 3})
	if !ok || len(portRange) != 2 || portRange[0] != base+4 || portRange[1] != base+5 {
		t.Fatalf("probeUDPPortRange = %v, %v, want [%d %d]", portRange, ok, base+4, base+5)
	}
}

func TestProbeUDPPortRangeReportsNoneAvailable(t *testing.T) {
	base := freeTestUDPBlock(t, 4)
	occupyTestUDPPorts(t, base, base+1, base+2, base+3)
	if portRange, ok := probeUDPPortRange(base, base+3, 1, base); ok || portRange != nil {
		t.Fatalf("probeUDPPortRange = %v, %v, want no range", portRange, ok)
	}
}

// freeTestUDPBlock returns the first port of a free even-aligned block of
// portCount wildcard UDP ports. The block is released before it returns.
func freeTestUDPBlock(t *testing.T, portCount int) int {
	t.Helper()
	for attempt := 0; attempt < 32; attempt++ {
		probe, err := net.ListenUDP("udp", &net.UDPAddr{})
		if err != nil {
			t.Fatalf("probe UDP port: %v", err)
		}
		start := probe.LocalAddr().(*net.UDPAddr).Port &^ 1
		_ = probe.Close()
		if start < 1024 || start+portCount-1 > 65535 {
			continue
		}
		reservations := make([]*net.UDPConn, 0, portCount)
		for port := start; port < start+portCount; port++ {
			conn, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
			if err != nil {
				break
			}
			reservations = append(reservations, conn)
		}
		for _, conn := range reservations {
			_ = conn.Close()
		}
		if len(reservations) == portCount {
			return start
		}
	}
	t.Fatalf("could not find %d free UDP ports", portCount)
	return 0
}

func occupyTestUDPPorts(t *testing.T, ports ...int) {
	t.Helper()
	for _, port := range ports {
		conn, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
		if err != nil {
			t.Fatalf("occupy UDP port %d: %v", port, err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
}
