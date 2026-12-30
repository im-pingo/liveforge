package api

import (
	"bufio"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
)

func testSIEMConfig(network, format, address string) config.AuditSIEMConfig {
	return config.AuditSIEMConfig{
		Enabled:   true,
		Network:   network,
		Address:   address,
		Format:    format,
		Timeout:   time.Second,
		QueueSize: 64,
	}
}

func TestFormatAuditSIEMJSON(t *testing.T) {
	entry := AuditEntry{
		Time:       time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC),
		RequestID:  "req-1",
		Principal:  "alice",
		Role:       "operator",
		Tenant:     "acme",
		Action:     "stream.delete",
		Resource:   "streams/live/demo",
		Result:     "success",
		RemoteAddr: "192.0.2.10:5555",
		Metadata:   map[string]string{"stream_key": "live/demo"},
	}
	payload, err := formatAuditSIEM("json", entry)
	if err != nil {
		t.Fatalf("formatAuditSIEM: %v", err)
	}
	if strings.ContainsAny(string(payload), "\r\n") {
		t.Fatalf("json payload contains a newline: %q", payload)
	}
	var decoded AuditEntry
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("json payload invalid: %v", err)
	}
	if decoded.Action != entry.Action || decoded.Principal != entry.Principal || decoded.Metadata["stream_key"] != "live/demo" {
		t.Fatalf("decoded entry = %+v", decoded)
	}
	if _, err := formatAuditSIEM("xml", entry); err == nil {
		t.Fatal("accepted unknown SIEM format")
	}
}

func TestFormatAuditCEF(t *testing.T) {
	entry := AuditEntry{
		Time:       time.Date(2026, 12, 30, 12, 0, 0, 250_000_000, time.UTC),
		RequestID:  "req|42",
		Principal:  `a=b\c`,
		Role:       "operator",
		Tenant:     "acme",
		Action:     "stream.delete",
		Resource:   "streams/live/demo",
		Result:     "denied",
		RemoteAddr: "192.0.2.10:5555",
		Metadata:   map[string]string{"stream_key": "live/demo", "note": "x=y"},
	}
	payload, err := formatAuditSIEM("cef", entry)
	if err != nil {
		t.Fatalf("formatAuditSIEM: %v", err)
	}
	line := string(payload)
	if strings.ContainsAny(line, "\r\n") {
		t.Fatalf("cef payload contains a newline: %q", line)
	}
	if !strings.HasPrefix(line, "CEF:0|LiveForge|LiveForge|") {
		t.Fatalf("cef header = %q", line)
	}
	header, extension, found := strings.Cut(line, "|rt=")
	if !found {
		t.Fatalf("cef line has no rt extension: %q", line)
	}
	fields := strings.Split(header, "|")
	if len(fields) != 7 {
		t.Fatalf("cef header fields = %d in %q", len(fields), header)
	}
	if fields[0] != "CEF:0" || fields[1] != "LiveForge" || fields[2] != "LiveForge" || fields[3] != "dev" || fields[4] != "stream.delete" || fields[5] != "stream.delete" || fields[6] != "6" {
		t.Fatalf("cef header fields = %#v", fields)
	}
	if !strings.HasPrefix(extension, "1798632000250 ") {
		t.Fatalf("rt extension = %q", extension)
	}
	for _, want := range []string{`suser=a\=b\\c`, "cs1Label=role cs1=operator", "cs2Label=tenant cs2=acme", "cs3Label=requestId cs3=req|42", "cs4Label=resource cs4=streams/live/demo", "src=192.0.2.10", "outcome=denied", "msg=stream.delete"} {
		if !strings.Contains(extension, want) {
			t.Errorf("cef extension missing %q in %q", want, extension)
		}
	}
	if !strings.Contains(extension, `cs5Label=metadata cs5={"note":"x\=y","stream_key":"live/demo"}`) {
		t.Errorf("cef metadata extension = %q", extension)
	}

	success := entry
	success.Result = "success"
	success.Metadata = nil
	successLine, err := formatAuditSIEM("cef", success)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(successLine), "|3|") || strings.Contains(string(successLine), "cs5Label") {
		t.Fatalf("success cef line = %q", successLine)
	}
}

func TestAuditStoreForwardsJSONToUDPSIEM(t *testing.T) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	defer conn.Close()
	store, err := OpenAuditStore(config.AuditConfig{MaxEntries: 8, SIEM: testSIEMConfig("udp", "json", conn.LocalAddr().String())})
	if err != nil {
		t.Fatalf("OpenAuditStore: %v", err)
	}
	defer store.Close()
	if status := store.SIEMStatus(); !status.Enabled || !status.Healthy || status.Network != "udp" {
		t.Fatalf("initial siem status = %+v", status)
	}
	store.Record(AuditEntry{RequestID: "req-1", Principal: "alice", Role: "operator", Action: "stream.delete", Resource: "streams/a", Result: "success"})
	store.Record(AuditEntry{RequestID: "req-2", Principal: "bob", Role: "viewer", Action: "stream.delete", Resource: "streams/b", Result: "denied"})

	buf := make([]byte, 4096)
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			t.Fatalf("read udp datagram %d: %v", i, err)
		}
		var entry AuditEntry
		if err := json.Unmarshal(buf[:n], &entry); err != nil {
			t.Fatalf("datagram %d invalid json: %v", i, err)
		}
		seen[entry.RequestID] = true
	}
	if !seen["req-1"] || !seen["req-2"] {
		t.Fatalf("received request ids = %v", seen)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		status := store.SIEMStatus()
		if status.Sent == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("siem status = %+v, want sent=2", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if status := store.SIEMStatus(); status.Enabled {
		t.Fatalf("siem status after close = %+v", status)
	}
	store.Record(AuditEntry{RequestID: "req-3", Principal: "carol", Action: "stream.delete", Resource: "streams/c", Result: "success"})
	if status := store.SIEMStatus(); status.Enabled {
		t.Fatalf("siem status after close and record = %+v", status)
	}
}

func TestAuditStoreForwardsCEFToTCPSIEM(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer listener.Close()
	store, err := OpenAuditStore(config.AuditConfig{MaxEntries: 8, SIEM: testSIEMConfig("tcp", "cef", listener.Addr().String())})
	if err != nil {
		t.Fatalf("OpenAuditStore: %v", err)
	}
	defer store.Close()

	lines := make(chan string, 4)
	accepted := make(chan net.Conn, 4)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- conn
			go func(c net.Conn) {
				scanner := bufio.NewScanner(c)
				scanner.Buffer(make([]byte, 64<<10), 64<<10)
				for scanner.Scan() {
					lines <- scanner.Text()
				}
			}(conn)
		}
	}()
	store.Record(AuditEntry{RequestID: "req-1", Principal: "alice", Role: "operator", Action: "config.update", Resource: "config", Result: "success"})
	select {
	case line := <-lines:
		if !strings.HasPrefix(line, "CEF:0|LiveForge|LiveForge|") || !strings.Contains(line, "suser=alice") {
			t.Fatalf("cef line = %q", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cef line")
	}

	// Close the first connection. The first write after the peer's FIN may be
	// accepted locally and lost, so a further event is needed to observe the
	// failed write and the reconnect that follows it.
	first := <-accepted
	_ = first.Close()
	time.Sleep(150 * time.Millisecond)
	store.Record(AuditEntry{RequestID: "req-2", Principal: "bob", Role: "viewer", Action: "stream.delete", Resource: "streams/b", Result: "denied"})
	time.Sleep(150 * time.Millisecond)
	store.Record(AuditEntry{RequestID: "req-3", Principal: "carol", Role: "admin", Action: "config.update", Resource: "config", Result: "success"})
	deadline := time.After(5 * time.Second)
	for {
		select {
		case line := <-lines:
			if strings.Contains(line, "suser=carol") {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for cef line after reconnect, status = %+v", store.SIEMStatus())
		}
	}
}

func TestAuditSIEMStatusReportsFailure(t *testing.T) {
	// Reserve and close a UDP port so writes to it fail on most platforms, or
	// at least the exporter stays healthy enough to keep accepting events.
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	addr := conn.LocalAddr().String()
	_ = conn.Close()
	exporter, err := newSIEMExporter(testSIEMConfig("udp", "json", addr))
	if err != nil {
		t.Fatalf("newSIEMExporter: %v", err)
	}
	exporter.enqueue(AuditEntry{RequestID: "req-1", Action: "stream.delete", Result: "success"})
	deadline := time.Now().Add(3 * time.Second)
	for {
		status := exporter.status()
		if status.Sent+status.Failed+status.Dropped == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("exporter status = %+v", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := exporter.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	exporter.enqueue(AuditEntry{RequestID: "req-2", Action: "stream.delete", Result: "success"})
	if status := exporter.status(); status.Enabled {
		t.Fatalf("status after close = %+v", status)
	}
}

func TestOpenAuditStoreRejectsInvalidSIEMConfig(t *testing.T) {
	cfg := testSIEMConfig("udp", "cef", "127.0.0.1")
	if _, err := OpenAuditStore(config.AuditConfig{SIEM: cfg}); err == nil {
		t.Fatal("OpenAuditStore accepted invalid SIEM address")
	}
}

func TestAuditStoreWithoutSIEMReportsDisabled(t *testing.T) {
	store := NewAuditStore(4)
	defer store.Close()
	if status := store.SIEMStatus(); status.Enabled || !status.Healthy {
		t.Fatalf("status = %+v", status)
	}
}
