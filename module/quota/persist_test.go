package quota

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

// testQuotaState mirrors the on-disk quota state schema independently of the
// implementation types so the file format stays stable.
type testQuotaState struct {
	Version     int                        `json:"version"`
	SavedAt     time.Time                  `json:"saved_at"`
	BucketNanos int64                      `json:"bucket_nanos"`
	Tenants     map[string]testQuotaTenant `json:"tenants"`
}

type testQuotaTenant struct {
	Counters core.QuotaCounters `json:"counters"`
	Buckets  []testQuotaBucket  `json:"buckets"`
}

type testQuotaBucket struct {
	Slot         int64 `json:"slot"`
	CaptureBytes int64 `json:"capture_bytes"`
	AnalyzeBytes int64 `json:"analyze_bytes"`
	VoiceSeconds int64 `json:"voice_seconds"`
}

func newPersistModule(t *testing.T, cfg config.QuotaConfig, now func() time.Time) (*Module, *core.Server) {
	t.Helper()
	full := config.Defaults()
	full.Stream.IdleTimeout = time.Hour
	full.Stream.NoPublisherTimeout = time.Hour
	full.Quota = cfg
	server := core.NewServer(full)
	m := NewModule()
	if now != nil {
		m.now = now
	}
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	for _, hook := range m.Hooks() {
		server.GetEventBus().Register(hook)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, server
}

func persistConfig(t *testing.T, path string, interval time.Duration) config.QuotaConfig {
	t.Helper()
	tenant := quotaTenant("a", "a/*")
	tenant.MaxPublishers = 1
	tenant.MaxSubscribers = 1
	tenant.MaxAnalyzeSessions = 1
	tenant.MaxVoiceCalls = 1
	tenant.MaxCaptureBytes = 1000
	tenant.MaxRestreamDestinations = 1
	return config.QuotaConfig{
		Enabled: true,
		Window:  time.Hour,
		Tenants: []config.QuotaTenantConfig{tenant},
		Persist: config.QuotaPersistConfig{Enabled: true, Path: path, Interval: interval},
	}
}

func initPersistErr(t *testing.T, cfg config.QuotaConfig) error {
	t.Helper()
	full := config.Defaults()
	full.Stream.IdleTimeout = time.Hour
	full.Stream.NoPublisherTimeout = time.Hour
	full.Quota = cfg
	server := core.NewServer(full)
	m := NewModule()
	if err := m.Init(server); err != nil {
		return err
	}
	t.Cleanup(func() { _ = m.Close() })
	return nil
}

func tenantStatus(t *testing.T, m *Module, name string) core.QuotaTenantStatus {
	t.Helper()
	for _, status := range m.status().Tenants {
		if status.Name == name {
			return status
		}
	}
	t.Fatalf("tenant %q missing from status", name)
	return core.QuotaTenantStatus{}
}

func readQuotaStateFile(t *testing.T, path string) testQuotaState {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	var state testQuotaState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("decode state file: %v", err)
	}
	return state
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestQuotaPersistSavesAndRestoresState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "quota-state.json")
	cfg := persistConfig(t, path, time.Hour)
	m, server := newPersistModule(t, cfg, nil)

	st := m.status().Persist
	if st == nil || !st.Enabled || !st.Healthy || st.LastSavedAt != nil || st.LastError != "" {
		t.Fatalf("initial persist status = %+v", st)
	}

	stream, _ := mustPublish(t, server, "a/live", "p1")
	if _, _, err := publish(t, server, "a/second", "p2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second publish error = %v, want ErrQuotaExceeded", err)
	}
	release, err := subscribe(t, server, stream, "rtmp")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if _, err := subscribe(t, server, stream, "flv"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second subscribe error = %v, want ErrQuotaExceeded", err)
	}
	release()
	if err := m.AcquireAnalyzeSession("a/live", "s1"); err != nil {
		t.Fatalf("analyze s1: %v", err)
	}
	if err := m.AcquireAnalyzeSession("a/live", "s2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("analyze s2 error = %v, want ErrQuotaExceeded", err)
	}
	m.ReleaseAnalyzeSession("s1")
	if err := m.AcquireVoiceCall("a/live", "c1"); err != nil {
		t.Fatalf("voice c1: %v", err)
	}
	if err := m.AcquireVoiceCall("a/live", "c2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("voice c2 error = %v, want ErrQuotaExceeded", err)
	}
	m.ReleaseVoiceCall("c1")
	m.RecordCaptureBytes("a/live", 1234)
	m.RecordAnalyzeBytes("a/live", 500)
	m.RecordVoiceSeconds("a/live", 7)
	if err := m.AllowCapture("a/live"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("AllowCapture error = %v, want ErrQuotaExceeded", err)
	}
	if err := m.AllowRestream("a/live", 2); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("AllowRestream error = %v, want ErrQuotaExceeded", err)
	}

	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("state file mode = %o, want 0600", info.Mode().Perm())
	}
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary state file left behind: %v", err)
	}
	saved := m.status().Persist
	if saved == nil || !saved.Healthy || saved.LastSavedAt == nil || saved.LastError != "" {
		t.Fatalf("persist status after Close = %+v", saved)
	}
	onDisk := readQuotaStateFile(t, path)
	if onDisk.Version != 1 || onDisk.SavedAt.IsZero() || onDisk.BucketNanos != int64(time.Hour/windowBuckets) {
		t.Fatalf("state file header = %+v", onDisk)
	}
	if onDisk.Tenants["a"].Counters.AdmittedPublishers != 1 {
		t.Fatalf("saved counters = %+v", onDisk.Tenants["a"].Counters)
	}

	restored, server2 := newPersistModule(t, cfg, nil)
	st = restored.status().Persist
	if st == nil || !st.Enabled || !st.Healthy || st.LastSavedAt == nil || st.LastError != "" {
		t.Fatalf("persist status after restore = %+v", st)
	}
	got := tenantStatus(t, restored, "a")
	wantCounters := core.QuotaCounters{
		AdmittedPublishers:  1,
		AdmittedSubscribers: 1,
		RejectedPublishers:  1,
		RejectedSubscribers: 1,
		RejectedAnalyze:     1,
		RejectedVoice:       1,
		RejectedCapture:     1,
		RejectedRestream:    1,
	}
	if got.Counters != wantCounters {
		t.Fatalf("restored counters = %+v, want %+v", got.Counters, wantCounters)
	}
	if got.Usage.Publishers != 0 || got.Usage.Subscribers != 0 || got.Usage.AnalyzeSessions != 0 || got.Usage.VoiceCalls != 0 {
		t.Fatalf("live usage must not be restored: %+v", got.Usage)
	}
	if got.Usage.CaptureBytes != 1234 || got.Usage.AnalyzeBytes != 500 || got.Usage.VoiceSeconds != 7 {
		t.Fatalf("restored window usage = %+v", got.Usage)
	}
	if totals := restored.status().Totals; totals != (core.QuotaTotals{
		AdmittedPublishers:  1,
		AdmittedSubscribers: 1,
		RejectedPublishers:  1,
		RejectedSubscribers: 1,
		RejectedAnalyze:     1,
		RejectedVoice:       1,
		RejectedCapture:     1,
		RejectedRestream:    1,
	}) {
		t.Fatalf("restored totals = %+v", totals)
	}

	// Restored counters continue from the persisted values.
	mustPublish(t, server2, "a/live", "p1")
	if _, _, err := publish(t, server2, "a/second", "p2"); !errors.Is(err, core.ErrQuotaExceeded) {
		t.Fatalf("second publish after restore error = %v, want ErrQuotaExceeded", err)
	}
	if got := tenantStatus(t, restored, "a"); got.Counters.AdmittedPublishers != 2 || got.Counters.RejectedPublishers != 2 {
		t.Fatalf("counters after restore = %+v", got.Counters)
	}
}

func TestQuotaPersistPeriodicFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota-state.json")
	cfg := persistConfig(t, path, 20*time.Millisecond)
	m, _ := newPersistModule(t, cfg, nil)
	m.RecordCaptureBytes("a/live", 4321)

	waitFor(t, 3*time.Second, "periodic quota state flush", func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		var state testQuotaState
		if json.Unmarshal(data, &state) != nil {
			return false
		}
		return state.Tenants["a"].Counters.AdmittedPublishers == 0 && len(state.Tenants["a"].Buckets) == 1 &&
			state.Tenants["a"].Buckets[0].CaptureBytes == 4321
	})
	if st := m.status().Persist; st == nil || st.LastSavedAt == nil || !st.Healthy {
		t.Fatalf("persist status after periodic flush = %+v", st)
	}

	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state after Close: %v", err)
	}
	m.RecordCaptureBytes("a/live", 99)
	time.Sleep(100 * time.Millisecond)
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state after Close wait: %v", err)
	}
	if string(before) != string(after) {
		t.Fatal("state file kept changing after Close")
	}
}

func TestQuotaPersistWriteFailureAndRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota-state.json")
	cfg := persistConfig(t, path, time.Hour)
	m, _ := newPersistModule(t, cfg, nil)

	// Block the target path with a directory so the atomic write fails.
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := m.persist.save(m); err == nil {
		t.Fatal("save over a directory succeeded")
	}
	st := m.status().Persist
	if st == nil || !st.Enabled || st.Healthy || st.LastError == "" {
		t.Fatalf("persist status after failed write = %+v", st)
	}
	if st.LastSavedAt != nil {
		t.Fatalf("last saved set after failed write: %v", st.LastSavedAt)
	}

	if err := os.Remove(path); err != nil {
		t.Fatalf("remove blocking directory: %v", err)
	}
	if err := m.persist.save(m); err != nil {
		t.Fatalf("save after unblocking: %v", err)
	}
	st = m.status().Persist
	if st == nil || !st.Healthy || st.LastSavedAt == nil || st.LastError != "" {
		t.Fatalf("persist status after recovery = %+v", st)
	}
}

func TestQuotaPersistDisabledStatusOmitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota-state.json")
	cfg := persistConfig(t, path, time.Hour)
	cfg.Persist.Enabled = false
	m, _ := testModule(t, cfg)
	if st := m.status().Persist; st != nil {
		t.Fatalf("persist status = %+v, want nil when disabled", st)
	}
	raw, err := json.Marshal(m.status())
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	if strings.Contains(string(raw), `"persist"`) {
		t.Fatalf("disabled persist leaked into status JSON: %s", raw)
	}

	inertCfg := persistConfig(t, path, time.Hour)
	inertCfg.Enabled = false
	inert, _ := testModule(t, inertCfg)
	if inert.status().Persist != nil {
		t.Fatalf("persist status for disabled quota = %+v, want nil", inert.status().Persist)
	}
	if err := inert.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled quota wrote state file: %v", err)
	}
}

func TestQuotaPersistRejectsInvalidState(t *testing.T) {
	dir := t.TempDir()
	validBucket := int64(time.Hour / windowBuckets)
	tests := []struct {
		name  string
		setup func(t *testing.T, path string)
		want  string
	}{
		{"empty file", func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}, "decode"},
		{"corrupt json", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("{not json"), 0600); err != nil {
				t.Fatal(err)
			}
		}, "decode"},
		{"unsupported version", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(`{"version":99,"tenants":{}}`), 0600); err != nil {
				t.Fatal(err)
			}
		}, "version"},
		{"negative bucket metric", func(t *testing.T, path string) {
			state := testQuotaState{Version: 1, BucketNanos: validBucket, Tenants: map[string]testQuotaTenant{
				"a": {Buckets: []testQuotaBucket{{Slot: 1, CaptureBytes: -1}}},
			}}
			writeTestState(t, path, state)
		}, "negative"},
		{"duplicate bucket slot", func(t *testing.T, path string) {
			state := testQuotaState{Version: 1, BucketNanos: validBucket, Tenants: map[string]testQuotaTenant{
				"a": {Buckets: []testQuotaBucket{{Slot: 1, CaptureBytes: 1}, {Slot: 1, CaptureBytes: 2}}},
			}}
			writeTestState(t, path, state)
		}, "duplicate"},
		{"path is a directory", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		}, "regular"},
		{"path is a symlink", func(t *testing.T, path string) {
			target := filepath.Join(dir, "target.json")
			if err := os.WriteFile(target, []byte(`{"version":1}`), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}, "regular"},
		{"oversized file", func(t *testing.T, path string) {
			data := make([]byte, quotaStateFileMaxBytes+1)
			for i := range data {
				data[i] = ' '
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
		}, "exceeds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "quota-state.json")
			tt.setup(t, path)
			err := initPersistErr(t, persistConfig(t, path, time.Hour))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Init error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func writeTestState(t *testing.T, path string, state testQuotaState) {
	t.Helper()
	if state.SavedAt.IsZero() {
		state.SavedAt = time.Now()
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal test state: %v", err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatalf("write test state: %v", err)
	}
}

func TestQuotaPersistExpiredBucketsAreDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota-state.json")
	cfg := persistConfig(t, path, time.Hour)
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	now := start
	m, server := newPersistModule(t, cfg, func() time.Time { return now })
	mustPublish(t, server, "a/live", "p1")
	m.RecordCaptureBytes("a/live", 1000)
	m.RecordAnalyzeBytes("a/live", 200)
	m.RecordVoiceSeconds("a/live", 3)
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	later := start.Add(2*time.Hour + time.Minute)
	restored, _ := newPersistModule(t, cfg, func() time.Time { return later })
	got := tenantStatus(t, restored, "a")
	if got.Usage.CaptureBytes != 0 || got.Usage.AnalyzeBytes != 0 || got.Usage.VoiceSeconds != 0 {
		t.Fatalf("expired window usage restored: %+v", got.Usage)
	}
	if got.Counters.AdmittedPublishers != 1 {
		t.Fatalf("restored counters = %+v", got.Counters)
	}
	if st := restored.status().Persist; st == nil || st.LastSavedAt == nil || !st.LastSavedAt.Equal(start) {
		t.Fatalf("persist status restored LastSavedAt = %+v, want %v", st, start)
	}
}

func TestQuotaPersistWindowChangeKeepsCounters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota-state.json")
	cfg := persistConfig(t, path, time.Hour)
	m, server := newPersistModule(t, cfg, nil)
	mustPublish(t, server, "a/live", "p1")
	m.RecordCaptureBytes("a/live", 1000)
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	narrow := cfg
	narrow.Window = 15 * time.Minute
	restored, _ := newPersistModule(t, narrow, nil)
	got := tenantStatus(t, restored, "a")
	if got.Counters.AdmittedPublishers != 1 {
		t.Fatalf("counters after window change = %+v", got.Counters)
	}
	if got.Usage.CaptureBytes != 0 {
		t.Fatalf("buckets from a different window restored: %+v", got.Usage)
	}
}

func TestQuotaPersistIgnoresRemovedTenants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota-state.json")
	state := testQuotaState{
		Version:     1,
		SavedAt:     time.Now(),
		BucketNanos: int64(time.Hour / windowBuckets),
		Tenants: map[string]testQuotaTenant{
			"a":    {Counters: core.QuotaCounters{AdmittedPublishers: 5}},
			"gone": {Counters: core.QuotaCounters{AdmittedPublishers: 9}},
		},
	}
	writeTestState(t, path, state)
	cfg := persistConfig(t, path, time.Hour)
	m, _ := newPersistModule(t, cfg, nil)
	st := m.status()
	if len(st.Tenants) != 1 || st.Tenants[0].Name != "a" {
		t.Fatalf("tenants = %+v", st.Tenants)
	}
	if st.Totals.AdmittedPublishers != 5 {
		t.Fatalf("totals = %+v", st.Totals)
	}
}

func TestQuotaPersistReloadKeepsRestartSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "quota-state.json")
	other := filepath.Join(dir, "other.json")
	cfg := persistConfig(t, path, time.Hour)
	m, server := newPersistModule(t, cfg, nil)

	next := *server.Config()
	next.Quota = persistConfig(t, other, time.Minute)
	next.Quota.Persist.Enabled = false
	server.UpdateConfig(&next)
	if err := m.OnReload(server); err != nil {
		t.Fatal(err)
	}
	if st := m.status().Persist; st == nil || !st.Enabled {
		t.Fatalf("persist settings changed on reload: %+v", st)
	}
	m.RecordCaptureBytes("a/live", 77)
	if err := m.persist.save(m); err != nil {
		t.Fatalf("save after reload: %v", err)
	}
	if _, err := os.Stat(other); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reload switched state path: %v", err)
	}
	state := readQuotaStateFile(t, path)
	if len(state.Tenants["a"].Buckets) != 1 || state.Tenants["a"].Buckets[0].CaptureBytes != 77 {
		t.Fatalf("state after reload = %+v", state.Tenants["a"])
	}
}
