package gb28181

import (
	"net"
	"testing"
)

func TestFreeGBLabRTPPortRangeRandomizesStart(t *testing.T) {
	starts := make(map[int]struct{})
	for i := 0; i < 32; i++ {
		portRange := freeGBLabRTPPortRange(t, 1)
		if len(portRange) != 2 || portRange[0]%2 != 0 || portRange[1] != portRange[0]+1 {
			t.Fatalf("freeGBLabRTPPortRange(1) = %v, want one even-aligned RTP/RTCP pair", portRange)
		}
		starts[portRange[0]] = struct{}{}
	}
	if len(starts) < 2 {
		t.Fatalf("freeGBLabRTPPortRange(1) always started at %v, want randomized starts", starts)
	}
}

func TestFreeGBLabRTPPortRangeStaysBelowEphemeralRange(t *testing.T) {
	// Linux assigns ephemeral ports from 32768-60999 and macOS and Windows
	// from 49152-65535. A test band at or above 32768 can have its ports
	// stolen by kernel-assigned sockets from the lab's fake devices or from
	// parallel package test binaries.
	for i := 0; i < 32; i++ {
		portRange := freeGBLabRTPPortRange(t, 1)
		if portRange[1] >= 32768 {
			t.Fatalf("freeGBLabRTPPortRange(1) = %v, want ports below the ephemeral range floor 32768", portRange)
		}
	}
}

func TestProbeGBLabRTPPortRangeSkipsOccupiedPairs(t *testing.T) {
	base := freeGBLabTestUDPBlock(t, 6)
	occupyGBLabTestUDPPorts(t, base, base+1)
	portRange, ok := probeGBLabRTPPortRange(base, base+5, 1, base)
	if !ok || len(portRange) != 2 || portRange[0] != base+2 || portRange[1] != base+3 {
		t.Fatalf("probeGBLabRTPPortRange = %v, %v, want [%d %d]", portRange, ok, base+2, base+3)
	}
}

func TestProbeGBLabRTPPortRangeWrapsAround(t *testing.T) {
	base := freeGBLabTestUDPBlock(t, 6)
	occupyGBLabTestUDPPorts(t, base+2, base+3, base+4, base+5)
	portRange, ok := probeGBLabRTPPortRange(base, base+5, 1, base+2)
	if !ok || len(portRange) != 2 || portRange[0] != base || portRange[1] != base+1 {
		t.Fatalf("probeGBLabRTPPortRange = %v, %v, want wrapped [%d %d]", portRange, ok, base, base+1)
	}
}

func TestProbeGBLabRTPPortRangeSkipsExcludedRanges(t *testing.T) {
	base := freeGBLabTestUDPBlock(t, 6)
	portRange, ok := probeGBLabRTPPortRange(base, base+5, 1, base, []int{base, base + 3})
	if !ok || len(portRange) != 2 || portRange[0] != base+4 || portRange[1] != base+5 {
		t.Fatalf("probeGBLabRTPPortRange = %v, %v, want [%d %d]", portRange, ok, base+4, base+5)
	}
}

func TestProbeGBLabRTPPortRangeReportsNoneAvailable(t *testing.T) {
	base := freeGBLabTestUDPBlock(t, 4)
	occupyGBLabTestUDPPorts(t, base, base+1, base+2, base+3)
	if portRange, ok := probeGBLabRTPPortRange(base, base+3, 1, base); ok || portRange != nil {
		t.Fatalf("probeGBLabRTPPortRange = %v, %v, want no range", portRange, ok)
	}
}

// freeGBLabTestUDPBlock returns the first port of a free even-aligned block of
// portCount wildcard UDP ports. The block is released before it returns.
func freeGBLabTestUDPBlock(t *testing.T, portCount int) int {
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

func occupyGBLabTestUDPPorts(t *testing.T, ports ...int) {
	t.Helper()
	for _, port := range ports {
		conn, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
		if err != nil {
			t.Fatalf("occupy UDP port %d: %v", port, err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
}
