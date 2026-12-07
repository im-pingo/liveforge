package cluster

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestAuthorizePeerRequestPrefersRelayToken(t *testing.T) {
	cfg := config.Defaults()
	cfg.Cluster.RelayToken = "relay-token"
	cfg.API.Auth.BearerToken = "management-token"
	server := core.NewServer(cfg)

	req := httptest.NewRequest(http.MethodPost, "http://peer/api/relay/push", nil)
	if err := authorizePeerRequest(req, server); err != nil {
		t.Fatalf("authorizePeerRequest: %v", err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer relay-token" {
		t.Fatalf("Authorization = %q, want the dedicated relay token", got)
	}
}

func TestPeerSignalingSchemeFollowsAPITLS(t *testing.T) {
	falseValue := false
	trueValue := true
	tests := []struct {
		name   string
		tls    config.TLSConfig
		apiTLS *bool
		want   string
	}{
		{name: "plain by default", want: "http"},
		{name: "global certificate", tls: config.TLSConfig{CertFile: "cert.pem", KeyFile: "key.pem"}, want: "https"},
		{name: "global auto certificate", tls: config.TLSConfig{Auto: true}, want: "https"},
		{name: "api forces TLS off", tls: config.TLSConfig{Auto: true}, apiTLS: &falseValue, want: "http"},
		{name: "api forces TLS on", apiTLS: &trueValue, want: "https"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.TLS = tt.tls
			cfg.API.TLS = tt.apiTLS
			if got := peerSignalingScheme(core.NewServer(cfg)); got != tt.want {
				t.Fatalf("peerSignalingScheme = %q, want %q", got, tt.want)
			}
		})
	}
	if got := peerSignalingScheme(nil); got != "http" {
		t.Fatalf("peerSignalingScheme(nil) = %q, want http", got)
	}
}

func TestSchedulerEnforcesAllowedHosts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(scheduleResponse{Targets: []string{
			"rtp://10.0.0.1:8090/live/a",
			"rtp://10.0.0.2:8090/live/a",
		}}); err != nil {
			t.Errorf("encode schedule response: %v", err)
		}
	}))
	defer srv.Close()

	s := NewScheduler(srv.URL, nil, "schedule_first", time.Second)
	s.SetAllowedHosts([]string{"10.0.0.1:8090"})
	targets, err := s.Resolve("forward", "live/a")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(targets) != 1 || targets[0] != "rtp://10.0.0.1:8090/live/a" {
		t.Fatalf("targets = %v, want the allowlisted host only", targets)
	}
}

func TestSchedulerAllowedHostsAppliesToStaticTargets(t *testing.T) {
	s := NewScheduler("", []string{
		"rtmp://10.0.0.1:1935/live/a",
		"rtmp://10.0.0.2:1935/live/a",
	}, "schedule_first", time.Second)
	s.SetAllowedHosts([]string{"rtmp://10.0.0.1:1935"})
	targets, err := s.Resolve("forward", "live/a")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(targets) != 1 || targets[0] != "rtmp://10.0.0.1:1935/live/a" {
		t.Fatalf("targets = %v, want the allowlisted host only", targets)
	}
}
