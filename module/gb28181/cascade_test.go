package gb28181

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/labmedia"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/ps"
	"github.com/im-pingo/liveforge/pkg/portalloc"
	"github.com/im-pingo/liveforge/pkg/sdp"
	pionrtp "github.com/pion/rtp/v2"
)

const (
	cascadeTestUpperID    = "44010000002000000001"
	cascadeTestUpperHost  = "127.0.0.1"
	cascadeTestUpperPort  = 15060
	cascadeTestDomain     = "4401000000"
	cascadeTestLocalID    = "34020000002000000001"
	cascadeTestPassword   = "cascade-secret"
	cascadeTestDeviceID   = "34020000001110000001"
	cascadeTestChannelID  = "34020000001320000001"
	cascadeTestChannel2ID = "34020000001320000002"
)

type cascadeHarness struct {
	client   *cascadeClient
	sip      *recordingSIPService
	module   *Module
	handler  *handler
	registry *DeviceRegistry
	hub      *core.StreamHub
	ports    *portalloc.PortAllocator
}

func newCascadeHarness(t *testing.T, configure func(*config.GB28181CascadeConfig)) *cascadeHarness {
	t.Helper()
	sipSvc := newRecordingSIPService()
	registry := NewDeviceRegistry(time.Minute, "")
	t.Cleanup(registry.Stop)
	registry.Register(cascadeTestDeviceID, "127.0.0.1:5070", "udp")
	registry.UpdateChannels(cascadeTestDeviceID, map[string]*Channel{
		cascadeTestChannelID:  {ChannelID: cascadeTestChannelID, Name: "Gate", Status: "ON"},
		cascadeTestChannel2ID: {ChannelID: cascadeTestChannel2ID, Name: "Lobby"},
	})
	portRange := freeGBLabRTPPortRange(t, 4)
	ports, err := portalloc.New(portRange[0], portRange[1])
	if err != nil {
		t.Fatalf("port allocator: %v", err)
	}
	bus := core.NewEventBus()
	hub := core.NewStreamHub(config.StreamConfig{GOPCache: true, GOPCacheNum: 1, RingBufferSize: 256}, config.LimitsConfig{}, bus)
	sessions := NewSessionManager()
	h := &handler{registry: registry, sessions: sessions, hub: hub, bus: bus, ports: ports, prefix: "gb28181"}
	module := &Module{sipService: sipSvc, handler: h, registry: registry, sessions: sessions}
	module.invite = &inviteClient{sipService: sipSvc, handler: h}

	cfg := config.GB28181CascadeConfig{
		Enabled:           true,
		UpperSIPID:        cascadeTestUpperID,
		UpperSIPDomain:    cascadeTestDomain,
		UpperSIPAddr:      fmt.Sprintf("%s:%d", cascadeTestUpperHost, cascadeTestUpperPort),
		Password:          cascadeTestPassword,
		LocalSIPID:        cascadeTestLocalID,
		RegisterExpires:   time.Hour,
		KeepaliveInterval: time.Minute,
	}
	if configure != nil {
		configure(&cfg)
	}
	client, err := newCascadeClient(cfg, sipSvc, registry, h, module)
	if err != nil {
		t.Fatalf("newCascadeClient: %v", err)
	}
	if client == nil {
		t.Fatal("newCascadeClient returned nil for an enabled config")
	}
	client.initialBackoff = 10 * time.Millisecond
	client.maxBackoff = 20 * time.Millisecond
	client.requestTimeout = time.Second
	client.sourceTimeout = 3 * time.Second
	h.cascade = client
	module.cascade = client
	t.Cleanup(func() {
		client.Close()
		for _, session := range sessions.All() {
			h.closeSession(session, false)
		}
	})
	return &cascadeHarness{
		client:   client,
		sip:      sipSvc,
		module:   module,
		handler:  h,
		registry: registry,
		hub:      hub,
		ports:    ports,
	}
}

// upperRequest builds a request sent by the upper platform to LiveForge.
func upperRequest(method sip.RequestMethod, toUser, callID string, body []byte, contentType string) *sip.Request {
	uri := sip.Uri{Scheme: "sip", User: toUser, Host: "127.0.0.1", Port: 5060}
	req := sip.NewRequest(method, uri)
	req.AppendHeader(sip.NewHeader("Via", "SIP/2.0/UDP 127.0.0.1:15060;branch=z9hG4bK-"+callID))
	req.AppendHeader(sip.NewHeader("From", fmt.Sprintf("<sip:%s@%s>;tag=upper-%s", cascadeTestUpperID, cascadeTestDomain, callID)))
	req.AppendHeader(sip.NewHeader("To", fmt.Sprintf("<sip:%s@%s>", toUser, cascadeTestDomain)))
	req.AppendHeader(sip.NewHeader("Call-ID", callID))
	req.AppendHeader(sip.NewHeader("CSeq", fmt.Sprintf("1 %s", method)))
	req.AppendHeader(sip.NewHeader("Contact", fmt.Sprintf("<sip:%s@127.0.0.1:15060>", cascadeTestUpperID)))
	if contentType != "" {
		req.AppendHeader(sip.NewHeader("Content-Type", contentType))
	}
	if len(body) > 0 {
		req.SetBody(body)
	}
	req.SetSource(fmt.Sprintf("%s:%d", cascadeTestUpperHost, cascadeTestUpperPort))
	return req
}

func upperVideoOffer(port int, withAudio bool) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "v=0\r\no=%s 0 0 IN IP4 127.0.0.1\r\ns=Play\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n", cascadeTestUpperID)
	fmt.Fprintf(&b, "m=video %d RTP/AVP 96 98\r\na=recvonly\r\na=rtpmap:96 PS/90000\r\na=rtpmap:98 H264/90000\r\n", port)
	if withAudio {
		b.WriteString("m=audio 0 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\n")
	}
	b.WriteString("y=0100000001\r\n")
	return []byte(b.String())
}

func registerResponder(t *testing.T, challenge string, challengeStatus int, grantedExpires string) (func(*sip.Request) (*sip.Response, error), *atomic.Int32) {
	t.Helper()
	var registers atomic.Int32
	return func(req *sip.Request) (*sip.Response, error) {
		if req.Method != sip.REGISTER {
			return sip.NewResponseFromRequest(req, 200, "OK", nil), nil
		}
		registers.Add(1)
		authHeader := "Authorization"
		challengeHeader := "WWW-Authenticate"
		if challengeStatus == 407 {
			authHeader, challengeHeader = "Proxy-Authorization", "Proxy-Authenticate"
		}
		if challenge != "" && req.GetHeader(authHeader) == nil {
			resp := sip.NewResponseFromRequest(req, challengeStatus, "Unauthorized", nil)
			resp.AppendHeader(sip.NewHeader(challengeHeader, challenge))
			return resp, nil
		}
		resp := sip.NewResponseFromRequest(req, 200, "OK", nil)
		if grantedExpires != "" {
			resp.AppendHeader(sip.NewHeader("Expires", grantedExpires))
		}
		return resp, nil
	}, &registers
}

func TestCascadeRegisterAnswersDigestChallenge(t *testing.T) {
	for _, tc := range []struct {
		name            string
		challengeStatus int
		authHeader      string
	}{
		{name: "www-authenticate", challengeStatus: 401, authHeader: "Authorization"},
		{name: "proxy-authenticate", challengeStatus: 407, authHeader: "Proxy-Authorization"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCascadeHarness(t, nil)
			responder, _ := registerResponder(t, `Digest realm="4401000000", nonce="nonce-abc", algorithm=MD5`, tc.challengeStatus, "120")
			h.sip.setResponder(responder)

			lifetime, err := h.client.register(context.Background())
			if err != nil {
				t.Fatalf("register: %v", err)
			}
			if lifetime != 120*time.Second {
				t.Fatalf("granted lifetime = %s, want 120s", lifetime)
			}
			registers := h.sip.requestsByMethod(sip.REGISTER)
			if len(registers) != 2 {
				t.Fatalf("REGISTER count = %d, want 2", len(registers))
			}
			first, second := registers[0], registers[1]
			if first.GetHeader(tc.authHeader) != nil {
				t.Fatal("first REGISTER must not carry credentials")
			}
			for _, req := range registers {
				if req.Recipient.User != cascadeTestUpperID || req.Recipient.Host != cascadeTestUpperHost || req.Recipient.Port != cascadeTestUpperPort {
					t.Fatalf("REGISTER recipient = %+v", req.Recipient)
				}
				if from := req.From(); from == nil || from.Address.User != cascadeTestLocalID || from.Address.Host != cascadeTestDomain {
					t.Fatalf("REGISTER From = %v", req.From())
				}
				if to := req.To(); to == nil || to.Address.User != cascadeTestLocalID {
					t.Fatalf("REGISTER To = %v", req.To())
				}
				if contact := req.GetHeader("Contact"); contact == nil || contact.Value() != "<sip:"+cascadeTestLocalID+"@127.0.0.1:5060>" {
					t.Fatalf("REGISTER Contact = %v", contact)
				}
				if expires := req.GetHeader("Expires"); expires == nil || expires.Value() != "3600" {
					t.Fatalf("REGISTER Expires = %v", expires)
				}
				if ua := req.GetHeader("User-Agent"); ua == nil || ua.Value() != "LiveForge" {
					t.Fatalf("REGISTER User-Agent = %v", ua)
				}
			}
			if first.CallID().Value() != second.CallID().Value() {
				t.Fatal("REGISTER retry must reuse the registration Call-ID")
			}
			firstTag, _ := first.From().Params.Get("tag")
			secondTag, _ := second.From().Params.Get("tag")
			if firstTag == "" || firstTag != secondTag {
				t.Fatalf("REGISTER From tags = %q/%q, want the same non-empty tag", firstTag, secondTag)
			}
			if first.CSeq().SeqNo+1 != second.CSeq().SeqNo {
				t.Fatalf("REGISTER CSeq = %d then %d, want consecutive", first.CSeq().SeqNo, second.CSeq().SeqNo)
			}
			auth := second.GetHeader(tc.authHeader)
			if auth == nil {
				t.Fatalf("second REGISTER missing %s", tc.authHeader)
			}
			params, ok := parseCascadeDigestChallenge(auth.Value())
			if !ok {
				t.Fatalf("unparseable %s: %s", tc.authHeader, auth.Value())
			}
			uri := second.Recipient.String()
			if params["uri"] != uri || params["username"] != cascadeTestLocalID || params["realm"] != cascadeTestDomain || params["nonce"] != "nonce-abc" {
				t.Fatalf("authorization params = %#v (uri %s)", params, uri)
			}
			want := digestResponse(cascadeTestLocalID, cascadeTestDomain, cascadeTestPassword, "REGISTER", uri, "nonce-abc")
			if params["response"] != want {
				t.Fatalf("digest response = %q, want %q", params["response"], want)
			}

			status := h.client.Status()
			if !status.Registered || status.Registrations != 1 || status.LastRegisterAt.IsZero() {
				t.Fatalf("status after register = %+v", status)
			}
			if got := status.ExpiresAt.Sub(status.LastRegisterAt); got != 120*time.Second {
				t.Fatalf("status expiry window = %s, want 120s", got)
			}
		})
	}
}

func TestCascadeRegisterFailures(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		h := newCascadeHarness(t, nil)
		h.sip.setResponder(func(req *sip.Request) (*sip.Response, error) {
			return sip.NewResponseFromRequest(req, 403, "Forbidden", nil), nil
		})
		if _, err := h.client.register(context.Background()); err == nil || !strings.Contains(err.Error(), "403") {
			t.Fatalf("register error = %v, want 403 rejection", err)
		}
		if h.client.Status().Registered {
			t.Fatal("rejected registration marked the client registered")
		}
	})
	t.Run("challenge-without-header", func(t *testing.T) {
		h := newCascadeHarness(t, nil)
		h.sip.setResponder(func(req *sip.Request) (*sip.Response, error) {
			return sip.NewResponseFromRequest(req, 401, "Unauthorized", nil), nil
		})
		if _, err := h.client.register(context.Background()); err == nil || !strings.Contains(err.Error(), "WWW-Authenticate") {
			t.Fatalf("register error = %v, want missing challenge", err)
		}
	})
	t.Run("unsupported-challenge", func(t *testing.T) {
		h := newCascadeHarness(t, nil)
		responder, _ := registerResponder(t, `Digest realm="r", nonce="n", algorithm=SHA-256`, 401, "")
		h.sip.setResponder(responder)
		if _, err := h.client.register(context.Background()); err == nil {
			t.Fatal("register accepted an unsupported digest algorithm")
		}
	})
	t.Run("transport-error", func(t *testing.T) {
		h := newCascadeHarness(t, nil)
		h.sip.setResponder(func(*sip.Request) (*sip.Response, error) {
			return nil, errors.New("network unreachable")
		})
		if _, err := h.client.register(context.Background()); err == nil || !strings.Contains(err.Error(), "network unreachable") {
			t.Fatalf("register error = %v", err)
		}
	})
	t.Run("challenge-repeated", func(t *testing.T) {
		h := newCascadeHarness(t, nil)
		h.sip.setResponder(func(req *sip.Request) (*sip.Response, error) {
			resp := sip.NewResponseFromRequest(req, 401, "Unauthorized", nil)
			resp.AppendHeader(sip.NewHeader("WWW-Authenticate", `Digest realm="r", nonce="n"`))
			return resp, nil
		})
		if _, err := h.client.register(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
			t.Fatalf("register error = %v, want final 401 rejection", err)
		}
		if got := len(h.sip.requestsByMethod(sip.REGISTER)); got != 2 {
			t.Fatalf("REGISTER attempts = %d, want exactly one retry", got)
		}
	})
}

func TestCascadeRunLoopRegistersKeepsAliveAndUnregisters(t *testing.T) {
	h := newCascadeHarness(t, func(cfg *config.GB28181CascadeConfig) {
		cfg.KeepaliveInterval = 15 * time.Millisecond
	})
	var failRegisters atomic.Int32
	failRegisters.Store(1)
	responder, _ := registerResponder(t, `Digest realm="4401000000", nonce="n1"`, 401, "")
	h.sip.setResponder(func(req *sip.Request) (*sip.Response, error) {
		if req.Method == sip.REGISTER && failRegisters.Add(-1) >= 0 {
			return nil, errors.New("upper platform offline")
		}
		return responder(req)
	})

	h.client.Start()
	h.client.Start() // idempotent
	waitForCondition(t, 3*time.Second, "cascade registration and keepalives", func() bool {
		status := h.client.Status()
		return status.Registered && status.Keepalives >= 2
	})
	status := h.client.Status()
	if status.RegisterFailures != 1 {
		t.Fatalf("register failures = %d, want 1", status.RegisterFailures)
	}
	if status.LastError != "" {
		t.Fatalf("last error after successful registration = %q", status.LastError)
	}
	if status.LastKeepaliveAt.IsZero() {
		t.Fatal("last keepalive time not recorded")
	}

	var keepalive *sip.Request
	for _, req := range h.sip.requestsByMethod(sip.MESSAGE) {
		if strings.Contains(string(req.Body()), "<CmdType>Keepalive</CmdType>") {
			keepalive = req
			break
		}
	}
	if keepalive == nil {
		t.Fatal("no keepalive MESSAGE was sent")
	}
	if keepalive.Recipient.User != cascadeTestUpperID || keepalive.Recipient.Port != cascadeTestUpperPort {
		t.Fatalf("keepalive recipient = %+v", keepalive.Recipient)
	}
	if !strings.Contains(string(keepalive.Body()), "<DeviceID>"+cascadeTestLocalID+"</DeviceID>") {
		t.Fatalf("keepalive body = %s", keepalive.Body())
	}
	if ct := keepalive.GetHeader("Content-Type"); ct == nil || ct.Value() != "Application/MANSCDP+xml" {
		t.Fatalf("keepalive Content-Type = %v", ct)
	}

	h.client.Close()
	registers := h.sip.requestsByMethod(sip.REGISTER)
	last := registers[len(registers)-1]
	if expires := last.GetHeader("Expires"); expires == nil || expires.Value() != "0" {
		t.Fatalf("final REGISTER Expires = %v, want 0 (unregister)", expires)
	}
	if h.client.Status().Registered {
		t.Fatal("client still registered after Close")
	}
	h.client.Close() // idempotent
}

func TestCascadeKeepaliveFailuresTriggerReregistration(t *testing.T) {
	h := newCascadeHarness(t, func(cfg *config.GB28181CascadeConfig) {
		cfg.KeepaliveInterval = 10 * time.Millisecond
	})
	var keepaliveFailing atomic.Bool
	keepaliveFailing.Store(true)
	h.sip.setResponder(func(req *sip.Request) (*sip.Response, error) {
		if req.Method == sip.MESSAGE && keepaliveFailing.Load() {
			return sip.NewResponseFromRequest(req, 500, "Server Error", nil), nil
		}
		return sip.NewResponseFromRequest(req, 200, "OK", nil), nil
	})
	h.client.Start()
	waitForCondition(t, 3*time.Second, "re-registration after keepalive failures", func() bool {
		status := h.client.Status()
		return status.Registrations >= 2 && status.KeepaliveFailures >= cascadeKeepaliveFailLimit
	})
	if status := h.client.Status(); !strings.Contains(status.LastError, "keepalive") && status.LastError != "" {
		t.Fatalf("last error = %q", status.LastError)
	}
	keepaliveFailing.Store(false)
	waitForCondition(t, 3*time.Second, "keepalives after recovery", func() bool {
		return h.client.Status().Keepalives >= 1
	})
}

func TestCascadeRegisterExpiresParsing(t *testing.T) {
	req := sip.NewRequest(sip.REGISTER, sip.Uri{Scheme: "sip", User: "u", Host: "h"})
	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{name: "expires header", headers: map[string]string{"Expires": "90"}, want: 90},
		{name: "contact param", headers: map[string]string{"Contact": "<sip:u@h:5060>;expires=45"}, want: 45},
		{name: "contact param case", headers: map[string]string{"Contact": "<sip:u@h>;q=1;EXPIRES=30"}, want: 30},
		{name: "invalid expires falls back", headers: map[string]string{"Expires": "soon"}, want: 3600},
		{name: "zero expires falls back", headers: map[string]string{"Expires": "0"}, want: 3600},
		{name: "invalid contact param", headers: map[string]string{"Contact": "<sip:u@h>;expires=x"}, want: 3600},
		{name: "nothing", headers: nil, want: 3600},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := sip.NewResponseFromRequest(req, 200, "OK", nil)
			for name, value := range tc.headers {
				resp.AppendHeader(sip.NewHeader(name, value))
			}
			if got := parseCascadeRegisterExpires(resp, 3600); got != tc.want {
				t.Fatalf("parseCascadeRegisterExpires = %d, want %d", got, tc.want)
			}
		})
	}
	if got := parseCascadeRegisterExpires(nil, 77); got != 77 {
		t.Fatalf("nil response = %d, want fallback", got)
	}
}

func TestCascadeConfigHelpers(t *testing.T) {
	for _, tc := range []struct {
		addr     string
		wantHost string
		wantPort int
		wantErr  bool
	}{
		{addr: "10.0.0.1:5061", wantHost: "10.0.0.1", wantPort: 5061},
		{addr: "upper.example.com", wantHost: "upper.example.com", wantPort: 5060},
		{addr: "[2001:db8::1]:5062", wantHost: "2001:db8::1", wantPort: 5062},
		{addr: " 10.0.0.2 ", wantHost: "10.0.0.2", wantPort: 5060},
		{addr: "", wantErr: true},
		{addr: "10.0.0.1:0", wantErr: true},
		{addr: "10.0.0.1:70000", wantErr: true},
		{addr: ":5060", wantErr: true},
		{addr: "bad host/path", wantErr: true},
	} {
		host, port, err := splitCascadeUpperAddr(tc.addr)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("splitCascadeUpperAddr(%q) = %q:%d, want error", tc.addr, host, port)
			}
			continue
		}
		if err != nil || host != tc.wantHost || port != tc.wantPort {
			t.Fatalf("splitCascadeUpperAddr(%q) = %q:%d %v, want %q:%d", tc.addr, host, port, err, tc.wantHost, tc.wantPort)
		}
	}

	if host, port := cascadeContactAddress("192.168.1.10:5070"); host != "192.168.1.10" || port != 5070 {
		t.Fatalf("contact address = %s:%d", host, port)
	}
	if host, port := cascadeContactAddress("0.0.0.0:5080"); host == "0.0.0.0" || host == "" || port != 5080 {
		t.Fatalf("wildcard contact address = %s:%d, want a concrete host", host, port)
	}
	if host, port := cascadeContactAddress(""); host == "" || port != 5060 {
		t.Fatalf("empty contact address = %s:%d", host, port)
	}
	if host, port := cascadeContactAddress("10.1.1.1"); host != "10.1.1.1" || port != 5060 {
		t.Fatalf("host-only contact address = %s:%d", host, port)
	}
}

func TestNewCascadeClientValidation(t *testing.T) {
	sipSvc := newRecordingSIPService()
	registry := NewDeviceRegistry(time.Minute, "")
	t.Cleanup(registry.Stop)
	ports, err := portalloc.New(42400, 42403)
	if err != nil {
		t.Fatal(err)
	}
	h := &handler{registry: registry, ports: ports, prefix: "gb28181"}
	module := &Module{handler: h}
	valid := config.GB28181CascadeConfig{Enabled: true, UpperSIPID: cascadeTestUpperID, UpperSIPAddr: "127.0.0.1:15060"}

	if client, err := newCascadeClient(config.GB28181CascadeConfig{}, sipSvc, registry, h, module); client != nil || err != nil {
		t.Fatalf("disabled config = %v, %v; want nil, nil", client, err)
	}
	if _, err := newCascadeClient(valid, nil, registry, h, module); err == nil {
		t.Fatal("missing SIP service accepted")
	}
	if _, err := newCascadeClient(valid, sipSvc, registry, &handler{}, module); err == nil {
		t.Fatal("missing media ports accepted")
	}
	bad := valid
	bad.UpperSIPAddr = ""
	if _, err := newCascadeClient(bad, sipSvc, registry, h, module); err == nil {
		t.Fatal("missing upper address accepted")
	}

	noID := newRecordingSIPService()
	noID.serverID = ""
	if _, err := newCascadeClient(valid, noID, registry, h, module); err == nil {
		t.Fatal("missing local SIP ID accepted")
	}

	client, err := newCascadeClient(valid, sipSvc, registry, h, module)
	if err != nil {
		t.Fatalf("valid config: %v", err)
	}
	if client.localID != sipSvc.ServerID() {
		t.Fatalf("local ID = %q, want SIP server ID fallback", client.localID)
	}
	if client.upperDomain != sipSvc.Domain() {
		t.Fatalf("upper domain = %q, want SIP domain fallback", client.upperDomain)
	}
	if client.cfg.RegisterExpires != cascadeDefaultExpires || client.cfg.KeepaliveInterval != cascadeDefaultKeepalive {
		t.Fatalf("defaults = %s/%s", client.cfg.RegisterExpires, client.cfg.KeepaliveInterval)
	}

	noDomain := newRecordingSIPService()
	noDomain.domain = ""
	client, err = newCascadeClient(valid, noDomain, registry, h, module)
	if err != nil {
		t.Fatalf("config without domain: %v", err)
	}
	if client.upperDomain != "127.0.0.1" {
		t.Fatalf("upper domain = %q, want upper host fallback", client.upperDomain)
	}

	var nilClient *cascadeClient
	nilClient.Start()
	nilClient.Close()
	if nilClient.handleInvite(nil, nil) || nilClient.handleMessage(nil, nil, nil) || nilClient.handleUpperBye("x") {
		t.Fatal("nil cascade client claimed a request")
	}
	nilClient.handleDownstreamClosed("x")
	if status := nilClient.Status(); status.Enabled || status.Sessions == nil {
		t.Fatalf("nil client status = %+v", status)
	}
}

func TestCascadeIsFromUpper(t *testing.T) {
	h := newCascadeHarness(t, nil)
	upper := upperRequest(sip.MESSAGE, cascadeTestLocalID, "call-upper", nil, "")
	if !h.client.isFromUpper(upper) {
		t.Fatal("request from the upper SIP ID and address was rejected")
	}
	spoofed := upperRequest(sip.MESSAGE, cascadeTestLocalID, "call-spoofed", nil, "")
	spoofed.SetSource("10.9.9.9:5060")
	if h.client.isFromUpper(spoofed) {
		t.Fatal("request with the upper SIP ID from a different address was accepted")
	}
	device := newGBRequest(sip.MESSAGE, cascadeTestDeviceID, cascadeTestLocalID)
	device.SetSource(fmt.Sprintf("%s:%d", cascadeTestUpperHost, cascadeTestUpperPort))
	if h.client.isFromUpper(device) {
		t.Fatal("request from another SIP ID on the upper host was accepted")
	}
	if h.client.isFromUpper(nil) {
		t.Fatal("nil request accepted")
	}

	named := newCascadeHarness(t, func(cfg *config.GB28181CascadeConfig) {
		cfg.UpperSIPAddr = "upper.example.com:5060"
	})
	byName := upperRequest(sip.MESSAGE, cascadeTestLocalID, "call-named", nil, "")
	byName.SetSource("10.9.9.9:5060")
	if !named.client.isFromUpper(byName) {
		t.Fatal("DNS upper address must fall back to SIP ID matching")
	}
}

func TestCascadeAnswersCatalogQuery(t *testing.T) {
	h := newCascadeHarness(t, nil)
	h.registry.Register("34020000001110000002", "127.0.0.1:5071", "udp")
	h.registry.UpdateChannels("34020000001110000002", map[string]*Channel{
		"44010000001320000009": {ChannelID: "44010000001320000009", Name: "Other"},
	})

	query := upperRequest(sip.MESSAGE, cascadeTestLocalID, "call-catalog", BuildCatalogQuery(17, cascadeTestLocalID), "Application/MANSCDP+xml")
	tx := &captureServerTransaction{}
	h.handler.handleMessage(query, tx)
	if resp := tx.lastResponse(); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("catalog query response = %v", resp)
	}
	reply := waitForSIPRequest(t, h.sip, sip.MESSAGE, func(req *sip.Request) bool {
		return strings.Contains(string(req.Body()), "<Response>")
	})
	catalog, err := ParseCatalogResponse(reply.Body())
	if err != nil {
		t.Fatalf("parse catalog response: %v", err)
	}
	if catalog.CmdType != "Catalog" || catalog.SN != 17 || catalog.DeviceID != cascadeTestLocalID || catalog.SumNum != 3 || catalog.DeviceList.Num != 3 {
		t.Fatalf("catalog response = %+v", catalog)
	}
	ids := []string{catalog.DeviceList.Items[0].DeviceID, catalog.DeviceList.Items[1].DeviceID, catalog.DeviceList.Items[2].DeviceID}
	want := []string{cascadeTestChannelID, cascadeTestChannel2ID, "44010000001320000009"}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("catalog channel order = %v, want %v", ids, want)
		}
	}
	if catalog.DeviceList.Items[1].Status != "ON" {
		t.Fatalf("default channel status = %q, want ON", catalog.DeviceList.Items[1].Status)
	}
	if reply.Recipient.User != cascadeTestUpperID || reply.Recipient.Host != cascadeTestUpperHost {
		t.Fatalf("catalog reply recipient = %+v", reply.Recipient)
	}
}

func TestCascadeCatalogHonorsChannelPrefix(t *testing.T) {
	h := newCascadeHarness(t, func(cfg *config.GB28181CascadeConfig) {
		cfg.ChannelPrefix = "3402000000132000000"
	})
	h.registry.Register("34020000001110000002", "127.0.0.1:5071", "udp")
	h.registry.UpdateChannels("34020000001110000002", map[string]*Channel{
		"44010000001320000009": {ChannelID: "44010000001320000009"},
	})
	channels := h.client.advertisedChannels()
	if len(channels) != 2 || channels[0].ChannelID != cascadeTestChannelID || channels[1].ChannelID != cascadeTestChannel2ID {
		t.Fatalf("advertised channels = %+v", channels)
	}
	if h.client.advertisesChannel("44010000001320000009") {
		t.Fatal("channel outside the prefix is advertised")
	}
}

func TestCascadeAnswersDeviceInfoQuery(t *testing.T) {
	h := newCascadeHarness(t, nil)
	body := []byte(`<?xml version="1.0"?><Query><CmdType>DeviceInfo</CmdType><SN>5</SN><DeviceID>` + cascadeTestLocalID + `</DeviceID></Query>`)
	tx := &captureServerTransaction{}
	h.handler.handleMessage(upperRequest(sip.MESSAGE, cascadeTestLocalID, "call-info", body, "Application/MANSCDP+xml"), tx)
	if resp := tx.lastResponse(); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("device info response = %v", resp)
	}
	reply := waitForSIPRequest(t, h.sip, sip.MESSAGE, func(req *sip.Request) bool {
		return strings.Contains(string(req.Body()), "<CmdType>DeviceInfo</CmdType>")
	})
	for _, want := range []string{"<SN>5</SN>", "<DeviceID>" + cascadeTestLocalID + "</DeviceID>", "<Manufacturer>LiveForge</Manufacturer>"} {
		if !strings.Contains(string(reply.Body()), want) {
			t.Fatalf("device info reply missing %q: %s", want, reply.Body())
		}
	}
}

func TestCascadeForwardsDeviceControl(t *testing.T) {
	h := newCascadeHarness(t, nil)
	body := BuildPTZControl(9, cascadeTestChannelID, "A50F010800FA00B7")
	tx := &captureServerTransaction{}
	h.handler.handleMessage(upperRequest(sip.MESSAGE, cascadeTestChannelID, "call-ptz", body, "Application/MANSCDP+xml"), tx)
	if resp := tx.lastResponse(); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("device control response = %v", resp)
	}
	forwarded := waitForSIPRequest(t, h.sip, sip.MESSAGE, func(req *sip.Request) bool {
		return req.Recipient.User == cascadeTestChannelID
	})
	if forwarded.Recipient.Host != "127.0.0.1" || forwarded.Recipient.Port != 5070 {
		t.Fatalf("forwarded recipient = %+v, want the owning device address", forwarded.Recipient)
	}
	if string(forwarded.Body()) != string(body) {
		t.Fatalf("forwarded body = %s", forwarded.Body())
	}

	// Commands for unknown or unadvertised channels are acknowledged but
	// never reach any device.
	prefixed := newCascadeHarness(t, func(cfg *config.GB28181CascadeConfig) { cfg.ChannelPrefix = "9999" })
	tx = &captureServerTransaction{}
	prefixed.handler.handleMessage(upperRequest(sip.MESSAGE, cascadeTestChannelID, "call-ptz-hidden", body, "Application/MANSCDP+xml"), tx)
	if resp := tx.lastResponse(); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("hidden channel control response = %v", resp)
	}
	time.Sleep(50 * time.Millisecond)
	if msgs := prefixed.sip.requestsByMethod(sip.MESSAGE); len(msgs) != 0 {
		t.Fatalf("unadvertised channel control forwarded %d messages", len(msgs))
	}
}

func TestCascadeIgnoresMessagesNotForIt(t *testing.T) {
	h := newCascadeHarness(t, nil)
	cases := map[string]*sip.Request{
		"device keepalive": func() *sip.Request {
			req := newGBRequest(sip.MESSAGE, cascadeTestDeviceID, cascadeTestLocalID)
			req.SetBody(BuildKeepaliveNotify(1, cascadeTestDeviceID))
			return req
		}(),
		"unsupported query": upperRequest(sip.MESSAGE, cascadeTestLocalID, "call-cfg",
			[]byte(`<Query><CmdType>ConfigDownload</CmdType><SN>1</SN><DeviceID>x</DeviceID></Query>`), "Application/MANSCDP+xml"),
		"non control command": upperRequest(sip.MESSAGE, cascadeTestLocalID, "call-ctl",
			[]byte(`<Control><CmdType>DeviceConfig</CmdType><SN>1</SN><DeviceID>x</DeviceID></Control>`), "Application/MANSCDP+xml"),
		"notify root": upperRequest(sip.MESSAGE, cascadeTestLocalID, "call-notify",
			BuildKeepaliveNotify(3, cascadeTestUpperID), "Application/MANSCDP+xml"),
		"malformed xml": upperRequest(sip.MESSAGE, cascadeTestLocalID, "call-bad", []byte("<Query><CmdType>Catalog"), "Application/MANSCDP+xml"),
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			if h.client.handleMessage(req, &captureServerTransaction{}, req.Body()) {
				t.Fatalf("%s was claimed by the cascade client", name)
			}
		})
	}
}

func TestCascadeInviteRejections(t *testing.T) {
	h := newCascadeHarness(t, func(cfg *config.GB28181CascadeConfig) {
		cfg.ChannelPrefix = cascadeTestChannelID[:18]
	})
	cases := []struct {
		name   string
		req    *sip.Request
		status int
	}{
		{name: "unknown channel", req: upperRequest(sip.INVITE, "34020000001320009999", "call-unknown", upperVideoOffer(30000, false), "application/sdp"), status: 404},
		{name: "unadvertised channel", req: func() *sip.Request {
			h.registry.UpdateChannels(cascadeTestDeviceID, map[string]*Channel{
				cascadeTestChannelID:   {ChannelID: cascadeTestChannelID},
				"44010000001320000001": {ChannelID: "44010000001320000001"},
			})
			return upperRequest(sip.INVITE, "44010000001320000001", "call-hidden", upperVideoOffer(30000, false), "application/sdp")
		}(), status: 404},
		{name: "video port zero", req: upperRequest(sip.INVITE, cascadeTestChannelID, "call-port0", upperVideoOffer(0, false), "application/sdp"), status: 488},
		{name: "video port without rtcp companion", req: upperRequest(sip.INVITE, cascadeTestChannelID, "call-port65535", upperVideoOffer(65535, false), "application/sdp"), status: 488},
		{name: "playback session", req: upperRequest(sip.INVITE, cascadeTestChannelID, "call-playback",
			[]byte(strings.Replace(string(upperVideoOffer(30000, false)), "s=Play\r\n", "s=Playback\r\n", 1)), "application/sdp"), status: 488},
		{name: "download session", req: upperRequest(sip.INVITE, cascadeTestChannelID, "call-download",
			[]byte(strings.Replace(string(upperVideoOffer(30000, false)), "s=Play\r\n", "s=Download\r\n", 1)), "application/sdp"), status: 488},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx := &captureServerTransaction{}
			if !h.client.handleInvite(tc.req, tx) {
				t.Fatal("cascade INVITE was not claimed")
			}
			if resp := tx.lastResponse(); resp == nil || resp.StatusCode != tc.status {
				t.Fatalf("response = %v, want %d", resp, tc.status)
			}
		})
	}
	if got := h.client.Status().Invites; got != 0 {
		t.Fatalf("rejected INVITEs counted as accepted: %d", got)
	}

	notUpper := newGBRequest(sip.INVITE, cascadeTestDeviceID, cascadeTestChannelID)
	notUpper.SetBody(upperVideoOffer(30000, false))
	if h.client.handleInvite(notUpper, &captureServerTransaction{}) {
		t.Fatal("device INVITE was claimed by the cascade client")
	}
	audioOnly := upperRequest(sip.INVITE, cascadeTestChannelID, "call-audio", []byte(deviceAudioSDP("127.0.0.1", 30000, 8)), "application/sdp")
	if h.client.handleInvite(audioOnly, &captureServerTransaction{}) {
		t.Fatal("audio-only INVITE was claimed by the cascade client")
	}
}

// cascadeDownstreamDevice fakes the downstream camera answering LiveForge's
// INVITE and then streaming PS over RTP to the allocated port.
type cascadeDownstreamDevice struct {
	t        *testing.T
	sipSvc   *recordingSIPService
	invites  atomic.Int32
	byes     atomic.Int32
	mu       sync.Mutex
	inviteTo *net.UDPAddr
	dialog   *successfulInviteDialog
	stop     chan struct{}
	done     chan struct{}
}

func installDownstreamDevice(t *testing.T, h *cascadeHarness) *cascadeDownstreamDevice {
	t.Helper()
	device := &cascadeDownstreamDevice{t: t, sipSvc: h.sip, stop: make(chan struct{}), done: make(chan struct{})}
	h.module.invite.sendInvite = func(_ context.Context, req *sip.Request) (inviteDialog, error) {
		device.invites.Add(1)
		offer, err := sdp.Parse(req.Body())
		if err != nil {
			return nil, err
		}
		port := 0
		for _, media := range offer.Media {
			if media.Type == "video" {
				port = media.Port
			}
		}
		dialog := newSuccessfulInviteDialog(req)
		dialog.response.SetBody(buildGBLabSDP(39998, "sendonly"))
		device.mu.Lock()
		device.inviteTo = &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port}
		device.dialog = dialog
		device.mu.Unlock()
		go device.stream()
		return dialog, nil
	}
	t.Cleanup(device.close)
	return device
}

func (d *cascadeDownstreamDevice) stream() {
	defer close(d.done)
	d.mu.Lock()
	target := d.inviteTo
	d.mu.Unlock()
	conn, err := net.DialUDP("udp4", nil, target)
	if err != nil {
		return
	}
	defer conn.Close()
	muxer := ps.NewMuxer()
	seq := uint16(0)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for dts := int64(0); ; dts += labmedia.VideoFrameDurationMs {
		data, err := muxer.Pack(labmedia.VideoFrame(dts))
		if err != nil {
			return
		}
		for offset := 0; offset < len(data); {
			end := offset + 1200
			if end > len(data) {
				end = len(data)
			}
			packet := pionrtp.Packet{Header: pionrtp.Header{
				Version: 2, PayloadType: 96, SequenceNumber: seq, Timestamp: uint32(dts * 90),
				SSRC: 0x01020304, Marker: end == len(data),
			}, Payload: data[offset:end]}
			raw, err := packet.Marshal()
			if err != nil {
				return
			}
			if _, err := conn.Write(raw); err != nil {
				return
			}
			seq++
			offset = end
		}
		select {
		case <-d.stop:
			return
		case <-ticker.C:
		}
	}
}

func (d *cascadeDownstreamDevice) close() {
	select {
	case <-d.stop:
	default:
		close(d.stop)
	}
	d.mu.Lock()
	started := d.inviteTo != nil
	d.mu.Unlock()
	if started {
		select {
		case <-d.done:
		case <-time.After(2 * time.Second):
		}
	}
}

func (d *cascadeDownstreamDevice) dialogByes() int32 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dialog == nil {
		return 0
	}
	return d.dialog.byeCalls.Load()
}

func readCascadeRelay(t *testing.T, conn *net.UDPConn, minPackets int) []*pionrtp.Packet {
	t.Helper()
	var packets []*pionrtp.Packet
	buf := make([]byte, 2048)
	deadline := time.Now().Add(5 * time.Second)
	for len(packets) < minPackets {
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("read relayed RTP after %d packets: %v", len(packets), err)
		}
		pkt := &pionrtp.Packet{}
		if err := pkt.Unmarshal(append([]byte(nil), buf[:n]...)); err != nil {
			t.Fatalf("unmarshal relayed RTP: %v", err)
		}
		packets = append(packets, pkt)
	}
	return packets
}

func demuxRelayedVideo(t *testing.T, packets []*pionrtp.Packet) bool {
	t.Helper()
	demuxer := ps.NewDemuxer()
	var buffer []byte
	for _, pkt := range packets {
		buffer = append(buffer, pkt.Payload...)
		if !pkt.Marker {
			continue
		}
		frames, _ := demuxer.Feed(buffer)
		buffer = buffer[:0]
		for _, frame := range frames {
			if frame.MediaType == avframe.MediaTypeVideo && frame.Codec == avframe.CodecH264 {
				return true
			}
		}
	}
	return false
}

func TestCascadeInviteRelaysDownstreamDevice(t *testing.T) {
	h := newCascadeHarness(t, nil)
	device := installDownstreamDevice(t, h)
	upperRTP, upperRTCP, err := listenGBLabUDPPair()
	if err != nil {
		t.Fatal(err)
	}
	defer upperRTP.Close()
	defer upperRTCP.Close()
	upperPort := upperRTP.LocalAddr().(*net.UDPAddr).Port

	callID := "call-cascade-relay"
	invite := upperRequest(sip.INVITE, cascadeTestChannelID, callID, upperVideoOffer(upperPort, true), "application/sdp")
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	answer := tx.lastResponse()
	if answer == nil || answer.StatusCode != 200 {
		t.Fatalf("cascade INVITE answer = %v, want 200", answer)
	}
	body := string(answer.Body())
	for _, want := range []string{"a=sendonly", "RTP/AVP 96\r\n", "a=rtpmap:96 PS/90000", "m=audio 0 RTP/AVP 8", "y=0100000001"} {
		if !strings.Contains(body, want) {
			t.Fatalf("answer SDP missing %q:\n%s", want, body)
		}
	}
	answerToTag, _ := answer.To().Params.Get("tag")
	if answerToTag == "" {
		t.Fatal("answer To header has no tag")
	}

	packets := readCascadeRelay(t, upperRTP, 12)
	if !demuxRelayedVideo(t, packets) {
		t.Fatal("relayed RTP does not carry demuxable H.264 PS video")
	}
	for _, pkt := range packets {
		if pkt.PayloadType != 96 {
			t.Fatalf("relayed payload type = %d, want 96", pkt.PayloadType)
		}
		if pkt.SSRC != 100000001 {
			t.Fatalf("relayed SSRC = %d, want the offered y= SSRC 100000001", pkt.SSRC)
		}
	}
	if got := device.invites.Load(); got != 1 {
		t.Fatalf("downstream INVITEs = %d, want 1", got)
	}

	waitForCondition(t, 2*time.Second, "relaying cascade session", func() bool {
		status := h.client.Status()
		return status.ActiveSessions == 1 && len(status.Sessions) == 1 && status.Sessions[0].State == "relaying"
	})
	snapshot := h.client.Status().Sessions[0]
	if snapshot.UpperCallID != callID || snapshot.ChannelID != cascadeTestChannelID || snapshot.DeviceID != cascadeTestDeviceID ||
		snapshot.StreamKey != "gb28181/"+cascadeTestChannelID || snapshot.StartedAt.IsZero() {
		t.Fatalf("cascade session snapshot = %+v", snapshot)
	}
	if got := h.client.Status().Invites; got != 1 {
		t.Fatalf("accepted invites = %d, want 1", got)
	}

	// The upper platform hangs up: no BYE goes back up, the downstream dialog
	// is released and the relay is torn down.
	bye := newGBLabDialogRequest(sip.BYE, invite, answer, 2)
	byeTx := &captureServerTransaction{}
	h.handler.handleBye(bye, byeTx)
	if resp := byeTx.lastResponse(); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("upper BYE response = %v", resp)
	}
	waitForCondition(t, 3*time.Second, "cascade session cleanup", func() bool {
		return h.client.Status().ActiveSessions == 0 && len(h.handler.sessions.All()) == 0
	})
	if got := device.dialogByes(); got != 1 {
		t.Fatalf("downstream dialog BYEs = %d, want 1", got)
	}
	for _, req := range h.sip.requestsByMethod(sip.BYE) {
		if req.CallID() != nil && req.CallID().Value() == callID {
			t.Fatal("cascade sent BYE upward after the upper platform hung up")
		}
	}
	if _, ok := h.hub.Find("gb28181/" + cascadeTestChannelID); ok {
		if stream, _ := h.hub.Find("gb28181/" + cascadeTestChannelID); stream.Publisher() != nil {
			t.Fatal("downstream publisher still attached after cascade teardown")
		}
	}
}

func TestCascadeDownstreamCloseSendsByeUpward(t *testing.T) {
	h := newCascadeHarness(t, nil)
	installDownstreamDevice(t, h)
	upperRTP, upperRTCP, err := listenGBLabUDPPair()
	if err != nil {
		t.Fatal(err)
	}
	defer upperRTP.Close()
	defer upperRTCP.Close()

	callID := "call-cascade-downstream"
	invite := upperRequest(sip.INVITE, cascadeTestChannelID, callID, upperVideoOffer(upperRTP.LocalAddr().(*net.UDPAddr).Port, false), "application/sdp")
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	answer := tx.lastResponse()
	if answer == nil || answer.StatusCode != 200 {
		t.Fatalf("cascade INVITE answer = %v", answer)
	}
	readCascadeRelay(t, upperRTP, 3)

	sessions := h.handler.sessions.All()
	if len(sessions) != 1 {
		t.Fatalf("downstream sessions = %d, want 1", len(sessions))
	}
	// The downstream device hangs up (BYE from the device side).
	h.handler.closeSession(sessions[0], true)

	bye := waitForSIPRequest(t, h.sip, sip.BYE, func(req *sip.Request) bool {
		return req.CallID() != nil && req.CallID().Value() == callID
	})
	answerToTag, _ := answer.To().Params.Get("tag")
	if fromTag, _ := bye.From().Params.Get("tag"); fromTag != answerToTag {
		t.Fatalf("upward BYE From tag = %q, want %q", fromTag, answerToTag)
	}
	if toTag, _ := bye.To().Params.Get("tag"); toTag != "upper-"+callID {
		t.Fatalf("upward BYE To tag = %q", toTag)
	}
	if bye.Recipient.User != cascadeTestUpperID || bye.Recipient.Port != cascadeTestUpperPort {
		t.Fatalf("upward BYE recipient = %+v, want upper Contact", bye.Recipient)
	}
	if cseq := bye.CSeq(); cseq == nil || cseq.MethodName != sip.BYE || cseq.SeqNo != 2 {
		t.Fatalf("upward BYE CSeq = %v", bye.CSeq())
	}
	waitForCondition(t, 3*time.Second, "cascade cleanup after downstream close", func() bool {
		return h.client.Status().ActiveSessions == 0
	})
}

func TestCascadeDownstreamInviteFailureSendsByeUpward(t *testing.T) {
	h := newCascadeHarness(t, nil)
	h.module.invite.sendInvite = func(context.Context, *sip.Request) (inviteDialog, error) {
		return nil, errors.New("device unreachable")
	}
	upperRTP, upperRTCP, err := listenGBLabUDPPair()
	if err != nil {
		t.Fatal(err)
	}
	defer upperRTP.Close()
	defer upperRTCP.Close()

	callID := "call-cascade-fail"
	invite := upperRequest(sip.INVITE, cascadeTestChannelID, callID, upperVideoOffer(upperRTP.LocalAddr().(*net.UDPAddr).Port, false), "application/sdp")
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	if resp := tx.lastResponse(); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("cascade INVITE answer = %v", resp)
	}
	waitForSIPRequest(t, h.sip, sip.BYE, func(req *sip.Request) bool {
		return req.CallID() != nil && req.CallID().Value() == callID
	})
	waitForCondition(t, 3*time.Second, "failed relay cleanup", func() bool {
		status := h.client.Status()
		return status.ActiveSessions == 0 && status.RelayFailures == 1
	})
	status := h.client.Status()
	if !strings.Contains(status.LastError, "device unreachable") {
		t.Fatalf("last error = %q, want downstream failure", status.LastError)
	}
}

func TestCascadeReusesPublishedStream(t *testing.T) {
	h := newCascadeHarness(t, nil)
	var invites atomic.Int32
	h.module.invite.sendInvite = func(context.Context, *sip.Request) (inviteDialog, error) {
		invites.Add(1)
		return nil, errors.New("unexpected downstream INVITE")
	}
	stream, err := h.hub.GetOrCreate("gb28181/" + cascadeTestChannelID)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&gbOutboundTestPublisher{id: "already-live", info: &avframe.MediaInfo{
		VideoCodec:          avframe.CodecH264,
		VideoSequenceHeader: labmedia.VideoFrame(0).Payload,
	}}); err != nil {
		t.Fatal(err)
	}
	upperRTP, upperRTCP, err := listenGBLabUDPPair()
	if err != nil {
		t.Fatal(err)
	}
	defer upperRTP.Close()
	defer upperRTCP.Close()

	invite := upperRequest(sip.INVITE, cascadeTestChannelID, "call-cascade-reuse", upperVideoOffer(upperRTP.LocalAddr().(*net.UDPAddr).Port, false), "application/sdp")
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	if resp := tx.lastResponse(); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("cascade INVITE answer = %v", resp)
	}
	waitForCondition(t, 3*time.Second, "relay of the existing stream", func() bool {
		status := h.client.Status()
		return len(status.Sessions) == 1 && status.Sessions[0].State == "relaying"
	})
	stop := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for dts := int64(0); ; dts += labmedia.VideoFrameDurationMs {
			stream.WriteFrame(labmedia.VideoFrame(dts))
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	packets := readCascadeRelay(t, upperRTP, 6)
	close(stop)
	<-writerDone
	if !demuxRelayedVideo(t, packets) {
		t.Fatal("relay of existing stream carries no H.264 video")
	}
	if got := invites.Load(); got != 0 {
		t.Fatalf("downstream INVITEs = %d, want 0 when the channel is already published", got)
	}

	h.client.Close()
	waitForSIPRequest(t, h.sip, sip.BYE, func(req *sip.Request) bool {
		return req.CallID() != nil && req.CallID().Value() == "call-cascade-reuse"
	})
	if stream.Publisher() == nil {
		t.Fatal("cascade teardown removed a publisher it did not own")
	}
}

func TestCascadeSourceWithoutVideoTimesOut(t *testing.T) {
	h := newCascadeHarness(t, nil)
	h.client.sourceTimeout = 100 * time.Millisecond
	stream, err := h.hub.GetOrCreate("gb28181/" + cascadeTestChannelID)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.SetPublisher(&gbOutboundTestPublisher{id: "audio-only", info: &avframe.MediaInfo{
		AudioCodec: avframe.CodecG711A, SampleRate: 8000, Channels: 1,
	}}); err != nil {
		t.Fatal(err)
	}
	upperRTP, upperRTCP, err := listenGBLabUDPPair()
	if err != nil {
		t.Fatal(err)
	}
	defer upperRTP.Close()
	defer upperRTCP.Close()
	invite := upperRequest(sip.INVITE, cascadeTestChannelID, "call-cascade-novideo", upperVideoOffer(upperRTP.LocalAddr().(*net.UDPAddr).Port, false), "application/sdp")
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	if resp := tx.lastResponse(); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("cascade INVITE answer = %v", resp)
	}
	waitForCondition(t, 3*time.Second, "relay failure without video", func() bool {
		status := h.client.Status()
		return status.RelayFailures == 1 && status.ActiveSessions == 0
	})
	if status := h.client.Status(); !strings.Contains(status.LastError, "no video") {
		t.Fatalf("last error = %q", status.LastError)
	}
	waitForSIPRequest(t, h.sip, sip.BYE, nil)
}

func TestCascadeCloseTerminatesSessions(t *testing.T) {
	h := newCascadeHarness(t, nil)
	h.sip.setResponder(func(req *sip.Request) (*sip.Response, error) {
		return sip.NewResponseFromRequest(req, 200, "OK", nil), nil
	})
	device := installDownstreamDevice(t, h)
	upperRTP, upperRTCP, err := listenGBLabUDPPair()
	if err != nil {
		t.Fatal(err)
	}
	defer upperRTP.Close()
	defer upperRTCP.Close()
	if _, err := h.client.register(context.Background()); err != nil {
		t.Fatalf("register: %v", err)
	}
	invite := upperRequest(sip.INVITE, cascadeTestChannelID, "call-cascade-close", upperVideoOffer(upperRTP.LocalAddr().(*net.UDPAddr).Port, false), "application/sdp")
	tx := &captureServerTransaction{}
	h.handler.handleInvite(invite, tx)
	if resp := tx.lastResponse(); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("cascade INVITE answer = %v", resp)
	}
	readCascadeRelay(t, upperRTP, 3)

	h.client.Close()
	if got := h.client.Status().ActiveSessions; got != 0 {
		t.Fatalf("active sessions after Close = %d", got)
	}
	waitForSIPRequest(t, h.sip, sip.BYE, func(req *sip.Request) bool {
		return req.CallID() != nil && req.CallID().Value() == "call-cascade-close"
	})
	if got := device.dialogByes(); got != 1 {
		t.Fatalf("downstream dialog BYEs = %d, want 1", got)
	}
	registers := h.sip.requestsByMethod(sip.REGISTER)
	if last := registers[len(registers)-1]; last.GetHeader("Expires").Value() != "0" {
		t.Fatal("Close did not unregister from the upper platform")
	}
}

func TestBuildCascadeAnswerSDPAndFindVideoMedia(t *testing.T) {
	offer, err := sdp.Parse(upperVideoOffer(30000, true))
	if err != nil {
		t.Fatal(err)
	}
	video := findVideoMedia(offer)
	if video == nil || video.Port != 30000 {
		t.Fatalf("findVideoMedia = %+v", video)
	}
	answer := string(buildCascadeAnswerSDP("192.0.2.1", 31000, offer, 100000001))
	for _, want := range []string{"c=IN IP4 192.0.2.1", "s=Play", "m=video 31000 RTP/AVP 96", "a=sendonly", "a=rtpmap:96 PS/90000", "m=audio 0 RTP/AVP 8", "y=0100000001"} {
		if !strings.Contains(answer, want) {
			t.Fatalf("answer missing %q:\n%s", want, answer)
		}
	}
	if _, err := sdp.Parse([]byte(answer)); err != nil {
		t.Fatalf("answer SDP does not parse: %v", err)
	}

	fallbackOffer, err := sdp.Parse([]byte("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=video 4000 RTP/AVP 98\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if media := findVideoMedia(fallbackOffer); media == nil || media.Port != 4000 {
		t.Fatalf("fallback video media = %+v", media)
	}
	if findVideoMedia(nil) != nil {
		t.Fatal("findVideoMedia(nil) != nil")
	}
	if noSSRC := string(buildCascadeAnswerSDP("192.0.2.1", 31000, nil, 0)); strings.Contains(noSSRC, "y=") {
		t.Fatalf("answer without SSRC has a y= line:\n%s", noSSRC)
	}
}

func TestParseGBSSRC(t *testing.T) {
	cases := []struct {
		name string
		body string
		want uint32
		ok   bool
	}{
		{name: "live ssrc", body: "v=0\r\ny=0100000001\r\n", want: 100000001, ok: true},
		{name: "playback ssrc", body: "v=0\r\ny=1100000002\r\n", want: 1100000002, ok: true},
		{name: "max uint32", body: "y=4294967295\n", want: 4294967295, ok: true},
		{name: "overflow", body: "y=4294967296\n"},
		{name: "zero", body: "y=0000000000\n"},
		{name: "too long", body: "y=01000000011\n"},
		{name: "non digit", body: "y=01000x0001\n"},
		{name: "signed", body: "y=+100000001\n"},
		{name: "empty", body: "y=\n"},
		{name: "missing", body: "v=0\r\ns=Play\r\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseGBSSRC([]byte(tc.body))
			if ok != tc.ok || got != tc.want {
				t.Fatalf("parseGBSSRC(%q) = %d, %v; want %d, %v", tc.body, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestRandomCascadeSSRCIsLiveRange(t *testing.T) {
	for i := 0; i < 64; i++ {
		ssrc, err := randomCascadeSSRC()
		if err != nil {
			t.Fatal(err)
		}
		if ssrc == 0 || ssrc >= 1_000_000_000 {
			t.Fatalf("randomCascadeSSRC() = %d, want 1..999999999", ssrc)
		}
	}
}

func TestIsLivePlaySession(t *testing.T) {
	for name, want := range map[string]bool{"Play": true, "play": true, "": true, "LiveForge": true, "Playback": false, " download ": false} {
		offer := &sdp.SessionDescription{Name: name}
		if got := isLivePlaySession(offer); got != want {
			t.Errorf("isLivePlaySession(%q) = %v, want %v", name, got, want)
		}
	}
	if isLivePlaySession(nil) {
		t.Error("isLivePlaySession(nil) = true")
	}
}

func TestCascadeModuleIntegration(t *testing.T) {
	upper := freeGBLabAddress(t)
	harness := newRealGBLabHarnessWithConfig(t, func(cfg *config.Config) {
		cfg.GB28181.Cascade = config.GB28181CascadeConfig{
			Enabled:           true,
			UpperSIPID:        cascadeTestUpperID,
			UpperSIPAddr:      upper,
			LocalSIPID:        cascadeTestLocalID,
			RegisterExpires:   time.Hour,
			KeepaliveInterval: time.Minute,
		}
	})
	status := harness.module.CascadeStatus()
	if !status.Enabled || status.UpperSIPID != cascadeTestUpperID || status.LocalSIPID != cascadeTestLocalID || status.UpperSIPAddr != upper {
		t.Fatalf("module cascade status = %+v", status)
	}
	if status.UpperSIPDomain != "lab.local" {
		t.Fatalf("upper domain = %q, want SIP domain fallback", status.UpperSIPDomain)
	}
	if harness.module.handler.cascade == nil {
		t.Fatal("cascade client was not attached to the SIP handler")
	}
}
