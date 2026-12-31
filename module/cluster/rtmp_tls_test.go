package cluster

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func newTestTLSCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

func trustTestRTMPTLS(t *testing.T, pool *x509.CertPool) {
	t.Helper()
	previous := rtmpTLSConfig
	rtmpTLSConfig = func(serverName string) *tls.Config {
		return &tls.Config{ServerName: serverName, RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	t.Cleanup(func() { rtmpTLSConfig = previous })
}

func startMockRTMPTLS(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	cert, pool := newTestTLSCertificate(t)
	trustTestRTMPTLS(t, pool)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	tlsLn := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	var accepted atomic.Int64
	go func() {
		for {
			conn, err := tlsLn.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			go handleMockRTMP(conn)
		}
	}()
	t.Cleanup(func() { _ = tlsLn.Close() })
	return tlsLn.Addr().String(), &accepted
}

func TestParseRTMPURLWithScheme(t *testing.T) {
	cases := []struct {
		name       string
		url        string
		wantScheme string
		wantHost   string
		wantApp    string
		wantStream string
		wantErr    bool
	}{
		{
			name:       "rtmps default port",
			url:        "rtmps://a.rtmp.youtube.com/live2/SECRET",
			wantScheme: "rtmps",
			wantHost:   "a.rtmp.youtube.com:443",
			wantApp:    "live2",
			wantStream: "SECRET",
		},
		{
			name:       "rtmps explicit port",
			url:        "rtmps://live-api-s.twitch.com:443/app/live_123",
			wantScheme: "rtmps",
			wantHost:   "live-api-s.twitch.com:443",
			wantApp:    "app",
			wantStream: "live_123",
		},
		{
			name:       "rtmp default port",
			url:        "rtmp://example.com/live/stream",
			wantScheme: "rtmp",
			wantHost:   "example.com:1935",
			wantApp:    "live",
			wantStream: "stream",
		},
		{name: "srt unsupported", url: "srt://example.com:6000/live", wantErr: true},
		{name: "rtmps missing stream", url: "rtmps://example.com/live2", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scheme, host, app, stream, err := parseRTMPURLWithScheme(tc.url)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if scheme != tc.wantScheme || host != tc.wantHost || app != tc.wantApp || stream != tc.wantStream {
				t.Fatalf("parse = (%q,%q,%q,%q), want (%q,%q,%q,%q)",
					scheme, host, app, stream, tc.wantScheme, tc.wantHost, tc.wantApp, tc.wantStream)
			}
		})
	}
}

func TestDialRTMPSchemeUsesTLS(t *testing.T) {
	addr, accepted := startMockRTMPTLS(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	rc, err := dialRTMPScheme(ctx, "rtmps", addr)
	if err != nil {
		t.Fatalf("dialRTMPScheme: %v", err)
	}
	defer rc.conn.Close()
	if rc.scheme != "rtmps" {
		t.Fatalf("scheme = %q, want rtmps", rc.scheme)
	}
	if _, ok := rc.conn.(*tls.Conn); !ok {
		t.Fatalf("conn type = %T, want *tls.Conn", rc.conn)
	}
	if accepted.Load() != 1 {
		t.Fatalf("accepted = %d, want 1", accepted.Load())
	}
}

func TestRTMPTransportPushRTMPS(t *testing.T) {
	addr, accepted := startMockRTMPTLS(t)
	hub, _ := newTestHub()
	stream, _ := hub.GetOrCreate("live/tls")
	pub := &originPublisher{id: "pub-tls", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatalf("SetPublisher: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	connected := make(chan struct{}, 1)
	ctx = WithRelayConnectedCallback(ctx, func() {
		select {
		case connected <- struct{}{}:
		default:
		}
	})
	ctx = WithRedactedRelayEndpointLogs(ctx)
	done := make(chan error, 1)
	go func() {
		done <- NewRTMPTransport().Push(ctx, "rtmps://"+addr+"/live/tls", stream)
	}()

	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("RTMPS push did not connect")
	}
	if accepted.Load() != 1 {
		cancel()
		t.Fatalf("accepted = %d, want 1", accepted.Load())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("RTMPS push did not stop after cancel")
	}
}
