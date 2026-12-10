package analyze

import (
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestOnPublishSkipsVerifiedClusterRelay(t *testing.T) {
	cfg := config.Defaults()
	cfg.Analyze.Enabled = true
	cfg.Analyze.StreamPattern = "*"
	cfg.Analyze.ClusterDedup = true
	m := NewModule()
	m.server = core.NewServer(cfg)
	m.cfg.Store(&cfg.Analyze)

	ctx := &core.EventContext{
		StreamKey:   "live/relay",
		PublisherID: "pub-1",
		Extra:       map[string]any{"cluster_relay": true},
	}
	if err := m.onPublish(ctx); err != nil {
		t.Fatalf("onPublish: %v", err)
	}
	if got := m.clusterSkips.Load(); got != 1 {
		t.Fatalf("cluster skips = %d, want 1", got)
	}
	if len(m.sessions) != 0 {
		t.Fatalf("sessions = %d, want none", len(m.sessions))
	}

	cfg.Analyze.ClusterDedup = false
	m.cfg.Store(&cfg.Analyze)
	plain := &core.EventContext{
		StreamKey:   "live/relay",
		PublisherID: "pub-1",
		Extra:       map[string]any{"cluster_relay": true},
	}
	if err := m.onPublish(plain); err != nil {
		t.Fatalf("onPublish: %v", err)
	}
	if got := m.clusterSkips.Load(); got != 1 {
		t.Fatalf("cluster skips = %d, want 1 when dedup is disabled", got)
	}
}
