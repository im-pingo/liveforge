package config

import (
	"strings"
	"testing"
	"time"
)

func TestClusterPeersDefaults(t *testing.T) {
	peers := Defaults().Cluster.Peers
	if peers.Enabled {
		t.Fatal("cluster.peers must be disabled by default")
	}
	if peers.SyncInterval != 5*time.Second {
		t.Fatalf("sync_interval = %s, want 5s", peers.SyncInterval)
	}
	if peers.Timeout != 2*time.Second {
		t.Fatalf("timeout = %s, want 2s", peers.Timeout)
	}
	if peers.StaleAfter != 15*time.Second {
		t.Fatalf("stale_after = %s, want 15s", peers.StaleAfter)
	}
	if peers.EventBuffer != 256 {
		t.Fatalf("event_buffer = %d, want 256", peers.EventBuffer)
	}
	if peers.MaxEventBytes != 8192 {
		t.Fatalf("max_event_bytes = %d, want 8192", peers.MaxEventBytes)
	}
	if Defaults().Quota.Scope != "local" {
		t.Fatalf("quota.scope = %q, want local", Defaults().Quota.Scope)
	}
}

func clusterPeersTestConfig() *Config {
	cfg := Defaults()
	cfg.Cluster.Forward.Enabled = true
	cfg.Cluster.Forward.Targets = []string{"rtmp://10.0.0.2:1935/live"}
	cfg.Cluster.RelayToken = "relay-secret"
	cfg.Cluster.Peers.Enabled = true
	cfg.Cluster.Peers.NodeID = "edge-1"
	cfg.Cluster.Peers.Members = []string{"https://10.0.0.2:8090", "10.0.0.3:8090"}
	return cfg
}

func TestValidateClusterPeers(t *testing.T) {
	if err := Validate(clusterPeersTestConfig()); err != nil {
		t.Fatalf("valid cluster.peers rejected: %v", err)
	}

	disabled := Defaults()
	disabled.Cluster.Peers.Members = []string{"::bad"}
	if err := Validate(disabled); err != nil {
		t.Fatalf("disabled cluster.peers must not be validated: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"no cluster manager", func(c *Config) { c.Cluster.Forward.Enabled = false }, "cluster.forward or cluster.origin"},
		{"no relay token", func(c *Config) { c.Cluster.RelayToken = "" }, "cluster.relay_token"},
		{"no members", func(c *Config) { c.Cluster.Peers.Members = nil }, "cluster.peers.members"},
		{"too many members", func(c *Config) {
			members := make([]string, 65)
			for i := range members {
				members[i] = "10.0.0.1:" + string(rune('0'+i%10)) + "000"
			}
			c.Cluster.Peers.Members = members
		}, "at most 64"},
		{"blank member", func(c *Config) { c.Cluster.Peers.Members = []string{" "} }, "must not be empty"},
		{"member with path", func(c *Config) { c.Cluster.Peers.Members = []string{"https://10.0.0.2:8090/api"} }, "host:port"},
		{"member with query", func(c *Config) { c.Cluster.Peers.Members = []string{"https://10.0.0.2:8090?x=1"} }, "host:port"},
		{"member with credentials", func(c *Config) { c.Cluster.Peers.Members = []string{"https://user:pw@10.0.0.2:8090"} }, "credentials"},
		{"member bad scheme", func(c *Config) { c.Cluster.Peers.Members = []string{"rtmp://10.0.0.2:1935"} }, "http or https"},
		{"duplicate member", func(c *Config) { c.Cluster.Peers.Members = []string{"10.0.0.2:8090", "http://10.0.0.2:8090"} }, "duplicate"},
		{"member outside allowed hosts", func(c *Config) { c.Cluster.AllowedHosts = []string{"10.0.0.9:8090"} }, "cluster.allowed_hosts"},
		{"long node id", func(c *Config) { c.Cluster.Peers.NodeID = strings.Repeat("n", 65) }, "node_id"},
		{"node id with spaces", func(c *Config) { c.Cluster.Peers.NodeID = "edge 1" }, "node_id"},
		{"short interval", func(c *Config) { c.Cluster.Peers.SyncInterval = 500 * time.Millisecond }, "sync_interval"},
		{"long interval", func(c *Config) { c.Cluster.Peers.SyncInterval = 2 * time.Minute }, "sync_interval"},
		{"short timeout", func(c *Config) { c.Cluster.Peers.Timeout = 50 * time.Millisecond }, "timeout"},
		{"timeout above interval", func(c *Config) { c.Cluster.Peers.Timeout = 10 * time.Second }, "timeout"},
		{"stale below interval", func(c *Config) { c.Cluster.Peers.StaleAfter = 4 * time.Second }, "stale_after"},
		{"stale too long", func(c *Config) { c.Cluster.Peers.StaleAfter = 11 * time.Minute }, "stale_after"},
		{"buffer too large", func(c *Config) { c.Cluster.Peers.EventBuffer = 4097 }, "event_buffer"},
		{"negative buffer", func(c *Config) { c.Cluster.Peers.EventBuffer = -1 }, "event_buffer"},
		{"event bytes too small", func(c *Config) { c.Cluster.Peers.MaxEventBytes = 100 }, "max_event_bytes"},
		{"event bytes too large", func(c *Config) { c.Cluster.Peers.MaxEventBytes = 70000 }, "max_event_bytes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := clusterPeersTestConfig()
			tc.mutate(cfg)
			err := Validate(cfg)
			if err == nil {
				t.Fatal("invalid cluster.peers was accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func TestValidateClusterPeersAllowsZeroEventBuffer(t *testing.T) {
	cfg := clusterPeersTestConfig()
	cfg.Cluster.Peers.EventBuffer = 0
	if err := Validate(cfg); err != nil {
		t.Fatalf("event_buffer 0 must disable AI event recording: %v", err)
	}
}

func TestValidateClusterPeersAllowedHostsMatch(t *testing.T) {
	cfg := clusterPeersTestConfig()
	cfg.Cluster.AllowedHosts = []string{"10.0.0.2:8090", "10.0.0.3:8090"}
	if err := Validate(cfg); err != nil {
		t.Fatalf("members inside allowed_hosts rejected: %v", err)
	}
}

func TestValidateQuotaScope(t *testing.T) {
	for _, scope := range []string{"", "local"} {
		cfg := Defaults()
		cfg.Quota = quotaTestConfig()
		cfg.Quota.Scope = scope
		if err := Validate(cfg); err != nil {
			t.Fatalf("scope %q rejected: %v", scope, err)
		}
	}

	cfg := Defaults()
	cfg.Quota = quotaTestConfig()
	cfg.Quota.Scope = "global"
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "quota.scope") {
		t.Fatalf("unknown scope error = %v", err)
	}

	cluster := clusterPeersTestConfig()
	cluster.Quota = quotaTestConfig()
	cluster.Quota.Scope = "cluster"
	if err := Validate(cluster); err != nil {
		t.Fatalf("cluster scope with peers rejected: %v", err)
	}

	noPeers := clusterPeersTestConfig()
	noPeers.Cluster.Peers.Enabled = false
	noPeers.Quota = quotaTestConfig()
	noPeers.Quota.Scope = "cluster"
	if err := Validate(noPeers); err == nil || !strings.Contains(err.Error(), "cluster.peers") {
		t.Fatalf("cluster scope without peers error = %v", err)
	}

	// Scope only matters while quota is enforced.
	inactive := Defaults()
	inactive.Quota.Scope = "cluster"
	if err := Validate(inactive); err != nil {
		t.Fatalf("cluster scope with quota disabled rejected: %v", err)
	}
}

func TestSampleConfigClusterPeersSection(t *testing.T) {
	cfg, err := Load("../configs/liveforge.yaml")
	if err != nil {
		t.Fatalf("load sample: %v", err)
	}
	if cfg.Cluster.Peers.Enabled {
		t.Fatal("sample cluster.peers must stay disabled")
	}
	if cfg.Quota.Scope != "local" {
		t.Fatalf("sample quota.scope = %q, want local", cfg.Quota.Scope)
	}
}
