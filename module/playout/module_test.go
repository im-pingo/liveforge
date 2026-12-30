package playout

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

type fakeCall struct {
	name string
	args []string
}

type fakeCommands struct {
	mu      sync.Mutex
	calls   []fakeCall
	handler func(ctx context.Context, call fakeCall, n int) *exec.Cmd
}

func (f *fakeCommands) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	f.mu.Lock()
	call := fakeCall{name: name, args: append([]string(nil), args...)}
	f.calls = append(f.calls, call)
	n := len(f.calls) - 1
	f.mu.Unlock()
	if f.handler != nil {
		if cmd := f.handler(ctx, call, n); cmd != nil {
			return cmd
		}
	}
	return exec.CommandContext(ctx, "/bin/sleep", "60")
}

func (f *fakeCommands) snapshot() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *fakeCommands) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func sleepCommand(ctx context.Context) *exec.Cmd {
	return exec.CommandContext(ctx, "/bin/sleep", "60")
}

func writeMediaFile(t *testing.T, dir, rel string) string {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte("media"), 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
	return full
}

func testPlayoutConfig(mediaDir string) config.PlayoutConfig {
	return config.PlayoutConfig{
		Enabled:        true,
		MediaDir:       mediaDir,
		FFmpegPath:     "ffmpeg",
		PublishBaseURL: "rtmp://127.0.0.1:1935",
		RestartDelay:   20 * time.Millisecond,
		EPGWindow:      24 * time.Hour,
		Channels: []config.PlayoutChannelConfig{
			{
				Name: "news",
				Items: []config.PlayoutItemConfig{
					{Title: "Headlines", File: "news/headlines.mp4", Duration: time.Hour},
					{Title: "Recap", File: "news/recap.mp4", Duration: 30 * time.Minute},
					{Title: "Promo", File: "news/promo.mp4", Duration: 30 * time.Minute},
				},
			},
		},
	}
}

func setupTestPlayout(t *testing.T, mutate func(*config.PlayoutConfig), fake *fakeCommands, extra ...core.Module) (*Module, *core.Server) {
	t.Helper()
	mediaDir := t.TempDir()
	for _, rel := range []string{"news/headlines.mp4", "news/recap.mp4", "news/promo.mp4"} {
		writeMediaFile(t, mediaDir, rel)
	}
	cfg := config.Defaults()
	cfg.Playout = testPlayoutConfig(mediaDir)
	if mutate != nil {
		mutate(&cfg.Playout)
	}
	server := core.NewServer(cfg)
	for _, mod := range extra {
		server.RegisterModule(mod)
	}
	m := NewModule()
	if fake != nil {
		m.command = fake.command
	}
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m, server
}

func waitFor(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func channelStatusOf(t *testing.T, m *Module, name string) ChannelStatus {
	t.Helper()
	for _, ch := range m.Status().Channels {
		if ch.Name == name {
			return ch
		}
	}
	t.Fatalf("channel %q not in status", name)
	return ChannelStatus{}
}

func waitForChannel(t *testing.T, m *Module, name string, desc string, cond func(ChannelStatus) bool) ChannelStatus {
	t.Helper()
	var last ChannelStatus
	waitFor(t, 3*time.Second, desc, func() bool {
		last = channelStatusOf(t, m, name)
		return cond(last)
	})
	return last
}

func apiMux(server *core.Server) *http.ServeMux {
	mux := http.NewServeMux()
	for pattern, handler := range server.APIHandlers() {
		mux.Handle(pattern, handler)
	}
	return mux
}

func doRequest(t *testing.T, mux http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func decodeJSON[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func listPathFromArgs(t *testing.T, args []string) string {
	t.Helper()
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-i" {
			return args[i+1]
		}
	}
	t.Fatalf("no -i argument in %q", args)
	return ""
}

func concatFiles(t *testing.T, listPath string) []string {
	t.Helper()
	data, err := os.ReadFile(listPath)
	if err != nil {
		t.Fatalf("read concat list %s: %v", listPath, err)
	}
	var files []string
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "file '"); ok {
			files = append(files, strings.TrimSuffix(rest, "'"))
		}
	}
	return files
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

func TestModuleAutoStartsLoopingChannel(t *testing.T) {
	fake := &fakeCommands{}
	m, server := setupTestPlayout(t, nil, fake)
	st := waitForChannel(t, m, "news", "channel running", func(cs ChannelStatus) bool {
		return cs.State == stateRunning
	})
	if st.StreamKey != "playout/news" || !st.Loop || !st.Enabled || st.ItemCount != 3 {
		t.Errorf("channel identity = %+v", st)
	}
	if st.ItemIndex != 0 || st.Current == nil || st.Current.Title != "Headlines" {
		t.Errorf("current = index %d program %+v, want index 0 Headlines", st.ItemIndex, st.Current)
	}
	if st.Next == nil || st.Next.Title != "Recap" || !st.Next.Start.Equal(st.Current.End) {
		t.Errorf("next = %+v, want Recap starting at current end", st.Next)
	}
	if st.PID <= 0 || st.StartedAt == nil || st.LastError != "" || st.Restarts != 0 || st.Switches != 0 {
		t.Errorf("runtime fields = %+v", st)
	}

	calls := fake.snapshot()
	if len(calls) != 1 {
		t.Fatalf("command calls = %d, want 1", len(calls))
	}
	if calls[0].name != "ffmpeg" {
		t.Errorf("command name = %q, want ffmpeg", calls[0].name)
	}
	args := calls[0].args
	listPath := listPathFromArgs(t, args)
	if !strings.HasPrefix(listPath, m.tempDir) {
		t.Errorf("concat list %q is not in module temp dir %q", listPath, m.tempDir)
	}
	if args[len(args)-1] != "rtmp://127.0.0.1:1935/playout/news" {
		t.Errorf("publish url = %q", args[len(args)-1])
	}
	if !strings.Contains(strings.Join(args, " "), "-re -stream_loop -1 -f concat") {
		t.Errorf("args missing realtime loop concat: %q", args)
	}
	mediaDir := m.mediaDir
	wantFiles := []string{
		filepath.Join(mediaDir, "news", "headlines.mp4"),
		filepath.Join(mediaDir, "news", "recap.mp4"),
		filepath.Join(mediaDir, "news", "promo.mp4"),
	}
	gotFiles := concatFiles(t, listPath)
	if strings.Join(gotFiles, "|") != strings.Join(wantFiles, "|") {
		t.Errorf("concat files = %q, want %q", gotFiles, wantFiles)
	}
	data, _ := os.ReadFile(listPath)
	if strings.Contains(string(data), "duration") {
		t.Errorf("concat list declares duration: %q", data)
	}

	status := m.Status()
	if !status.Enabled || status.Running != 1 || len(status.Channels) != 1 {
		t.Errorf("module status = %+v", status)
	}
	if status.PublishBaseURL != "rtmp://127.0.0.1:1935" || status.RestartDelayMS != 20 {
		t.Errorf("status config echo = %+v", status)
	}

	// The status endpoint serves the same snapshot.
	rec := doRequest(t, apiMux(server), http.MethodGet, "/api/v1/playout/status", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status endpoint code = %d body=%s", rec.Code, rec.Body.String())
	}
	apiStatus := decodeJSON[Status](t, rec)
	if !apiStatus.Enabled || len(apiStatus.Channels) != 1 || apiStatus.Channels[0].Name != "news" {
		t.Errorf("api status = %+v", apiStatus)
	}
}

func TestModuleSwitchRestartsFromChosenItem(t *testing.T) {
	fake := &fakeCommands{}
	m, server := setupTestPlayout(t, nil, fake)
	first := waitForChannel(t, m, "news", "channel running", func(cs ChannelStatus) bool {
		return cs.State == stateRunning
	})
	mux := apiMux(server)

	before := time.Now()
	rec := doRequest(t, mux, http.MethodPost, "/api/v1/playout/channels/news/switch", `{"index":2}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("switch code = %d body=%s", rec.Code, rec.Body.String())
	}
	switched := decodeJSON[ChannelStatus](t, rec)
	if switched.State != stateRunning || switched.ItemIndex != 2 || switched.Current == nil || switched.Current.Title != "Promo" {
		t.Errorf("switched status = %+v", switched)
	}
	if switched.Switches != 1 {
		t.Errorf("switches = %d, want 1", switched.Switches)
	}
	wantAnchor := before.Add(-90 * time.Minute) // prefix before item 2
	if d := switched.Anchor.Sub(wantAnchor); d < -time.Second || d > 2*time.Second {
		t.Errorf("anchor = %s, want about %s", switched.Anchor, wantAnchor)
	}
	if processAlive(first.PID) {
		waitFor(t, time.Second, "old process reaped", func() bool { return !processAlive(first.PID) })
	}

	calls := fake.snapshot()
	if len(calls) != 2 {
		t.Fatalf("command calls = %d, want 2", len(calls))
	}
	mediaDir := m.mediaDir
	gotFiles := concatFiles(t, listPathFromArgs(t, calls[1].args))
	wantFiles := []string{
		filepath.Join(mediaDir, "news", "promo.mp4"),
		filepath.Join(mediaDir, "news", "headlines.mp4"),
		filepath.Join(mediaDir, "news", "recap.mp4"),
	}
	if strings.Join(gotFiles, "|") != strings.Join(wantFiles, "|") {
		t.Errorf("rotated concat files = %q, want %q", gotFiles, wantFiles)
	}

	rec = doRequest(t, mux, http.MethodPost, "/api/v1/playout/channels/news/switch", `{"next":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("next code = %d body=%s", rec.Code, rec.Body.String())
	}
	next := decodeJSON[ChannelStatus](t, rec)
	if next.ItemIndex != 0 || next.Current == nil || next.Current.Title != "Headlines" || next.Switches != 2 {
		t.Errorf("next status = %+v", next)
	}
	calls = fake.snapshot()
	if len(calls) != 3 {
		t.Fatalf("command calls = %d, want 3", len(calls))
	}
	gotFiles = concatFiles(t, listPathFromArgs(t, calls[2].args))
	if len(gotFiles) != 3 || filepath.Base(gotFiles[0]) != "headlines.mp4" {
		t.Errorf("next concat files = %q, want the list to start with headlines.mp4", gotFiles)
	}
}

func TestModuleStopAndStart(t *testing.T) {
	fake := &fakeCommands{}
	m, server := setupTestPlayout(t, nil, fake)
	running := waitForChannel(t, m, "news", "channel running", func(cs ChannelStatus) bool {
		return cs.State == stateRunning
	})
	mux := apiMux(server)

	rec := doRequest(t, mux, http.MethodPost, "/api/v1/playout/channels/news/stop", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("stop code = %d body=%s", rec.Code, rec.Body.String())
	}
	stopped := decodeJSON[ChannelStatus](t, rec)
	if stopped.State != stateStopped || stopped.ItemIndex != -1 || stopped.Current != nil || stopped.Next != nil || stopped.PID != 0 || stopped.StartedAt != nil {
		t.Errorf("stopped status = %+v", stopped)
	}
	if processAlive(running.PID) {
		waitFor(t, time.Second, "stopped process reaped", func() bool { return !processAlive(running.PID) })
	}
	if got := m.Status().Running; got != 0 {
		t.Errorf("running after stop = %d, want 0", got)
	}

	rec = doRequest(t, mux, http.MethodPost, "/api/v1/playout/channels/news/stop", "")
	if rec.Code != http.StatusOK || fake.count() != 1 {
		t.Errorf("second stop code=%d calls=%d, want 200 and 1 call", rec.Code, fake.count())
	}

	rec = doRequest(t, mux, http.MethodPost, "/api/v1/playout/channels/news/start", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("start code = %d body=%s", rec.Code, rec.Body.String())
	}
	started := decodeJSON[ChannelStatus](t, rec)
	if started.State != stateRunning || started.ItemIndex != 0 || started.PID <= 0 || started.StartedAt == nil {
		t.Errorf("started status = %+v", started)
	}
	if fake.count() != 2 {
		t.Errorf("command calls after start = %d, want 2", fake.count())
	}

	rec = doRequest(t, mux, http.MethodPost, "/api/v1/playout/channels/news/start", "")
	if rec.Code != http.StatusOK || fake.count() != 2 {
		t.Errorf("second start code=%d calls=%d, want 200 and 2 calls", rec.Code, fake.count())
	}
}

func TestModuleRestartsAfterProcessFailure(t *testing.T) {
	fake := &fakeCommands{handler: func(ctx context.Context, _ fakeCall, n int) *exec.Cmd {
		if n == 0 {
			return exec.CommandContext(ctx, "/bin/sh", "-c", "echo boom-missing-file >&2; exit 1")
		}
		return sleepCommand(ctx)
	}}
	m, _ := setupTestPlayout(t, func(cfg *config.PlayoutConfig) {
		cfg.RestartDelay = 150 * time.Millisecond
	}, fake)

	failed := waitForChannel(t, m, "news", "channel restarting after failure", func(cs ChannelStatus) bool {
		return cs.State == stateRestarting
	})
	if !strings.Contains(failed.LastError, "boom-missing-file") {
		t.Errorf("last_error = %q, want stderr text", failed.LastError)
	}
	if failed.Restarts != 0 {
		t.Errorf("restarts before retry = %d, want 0", failed.Restarts)
	}
	recovered := waitForChannel(t, m, "news", "channel running after retry", func(cs ChannelStatus) bool {
		return cs.State == stateRunning
	})
	if recovered.Restarts != 1 || recovered.PID <= 0 || recovered.LastError != "" {
		t.Errorf("recovered status = %+v, want restarts 1 and empty last_error", recovered)
	}
	if fake.count() != 2 {
		t.Errorf("command calls = %d, want 2", fake.count())
	}
}

func TestModuleStartFailureRetries(t *testing.T) {
	fake := &fakeCommands{handler: func(ctx context.Context, _ fakeCall, n int) *exec.Cmd {
		if n == 0 {
			return exec.CommandContext(ctx, filepath.Join(t.TempDir(), "missing-ffmpeg"))
		}
		return exec.CommandContext(ctx, "/bin/sleep", "60")
	}}
	m, _ := setupTestPlayout(t, func(cfg *config.PlayoutConfig) {
		cfg.RestartDelay = 30 * time.Millisecond
	}, fake)

	failed := waitForChannel(t, m, "news", "channel restarting after start failure", func(cs ChannelStatus) bool {
		return cs.State == stateRestarting
	})
	if failed.LastError == "" {
		t.Errorf("last_error empty after start failure")
	}
	recovered := waitForChannel(t, m, "news", "channel running after start retry", func(cs ChannelStatus) bool {
		return cs.State == stateRunning && cs.Restarts >= 1
	})
	if recovered.PID <= 0 {
		t.Errorf("pid = %d after recovery", recovered.PID)
	}
}

func TestModuleNonLoopingFinishesAfterCleanExit(t *testing.T) {
	fake := &fakeCommands{handler: func(ctx context.Context, _ fakeCall, _ int) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	}}
	m, server := setupTestPlayout(t, func(cfg *config.PlayoutConfig) {
		cfg.Channels[0].Loop = playoutBool(false)
	}, fake)
	finished := waitForChannel(t, m, "news", "non-looping channel finished", func(cs ChannelStatus) bool {
		return cs.State == stateFinished
	})
	if finished.ItemIndex != -1 || finished.Current != nil || finished.LastError != "" || finished.Restarts != 0 {
		t.Errorf("finished status = %+v", finished)
	}
	if fake.count() != 1 {
		t.Errorf("command calls = %d, want 1", fake.count())
	}

	rec := doRequest(t, apiMux(server), http.MethodPost, "/api/v1/playout/channels/news/start", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("start after finish code = %d body=%s", rec.Code, rec.Body.String())
	}
	started := decodeJSON[ChannelStatus](t, rec)
	if started.State != stateFinished && started.State != stateRunning {
		t.Errorf("state after manual start = %q", started.State)
	}
	if fake.count() != 2 {
		t.Errorf("command calls after manual start = %d, want 2", fake.count())
	}
	waitForChannel(t, m, "news", "channel finished again", func(cs ChannelStatus) bool {
		return cs.State == stateFinished
	})
}

func TestModuleNonLoopingScheduledStart(t *testing.T) {
	var anchor time.Time
	fake := &fakeCommands{}
	m, _ := setupTestPlayout(t, func(cfg *config.PlayoutConfig) {
		anchor = time.Now().UTC().Add(150 * time.Millisecond).Truncate(time.Millisecond)
		cfg.Channels[0].Loop = playoutBool(false)
		cfg.Channels[0].Anchor = anchor.Format(time.RFC3339Nano)
	}, fake)

	scheduled := channelStatusOf(t, m, "news")
	if scheduled.State != stateScheduled {
		t.Fatalf("initial state = %q, want scheduled", scheduled.State)
	}
	if scheduled.Current != nil || scheduled.Next == nil || scheduled.Next.Title != "Headlines" || !scheduled.Next.Start.Equal(anchor) {
		t.Errorf("scheduled programs = current %+v next %+v, want next Headlines at %s", scheduled.Current, scheduled.Next, anchor)
	}
	if fake.count() != 0 {
		t.Fatalf("command calls before anchor = %d, want 0", fake.count())
	}
	waitForChannel(t, m, "news", "scheduled channel running at anchor", func(cs ChannelStatus) bool {
		return cs.State == stateRunning
	})
	if fake.count() != 1 {
		t.Errorf("command calls after anchor = %d, want 1", fake.count())
	}
}

func TestModuleNonLoopingAlreadyFinished(t *testing.T) {
	fake := &fakeCommands{}
	m, _ := setupTestPlayout(t, func(cfg *config.PlayoutConfig) {
		cfg.Channels[0].Loop = playoutBool(false)
		cfg.Channels[0].Anchor = time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339)
	}, fake)
	cs := channelStatusOf(t, m, "news")
	if cs.State != stateFinished || cs.ItemIndex != -1 || cs.Current != nil {
		t.Errorf("status = %+v, want finished", cs)
	}
	if fake.count() != 0 {
		t.Errorf("command calls = %d, want 0", fake.count())
	}
}

func TestModuleDisabledChannel(t *testing.T) {
	fake := &fakeCommands{}
	m, server := setupTestPlayout(t, func(cfg *config.PlayoutConfig) {
		cfg.Channels = append(cfg.Channels, config.PlayoutChannelConfig{
			Name:    "off",
			Enabled: playoutBool(false),
			Items: []config.PlayoutItemConfig{
				{Title: "Off Air", File: "news/headlines.mp4", Duration: time.Hour},
			},
		})
	}, fake)
	waitForChannel(t, m, "news", "enabled channel running", func(cs ChannelStatus) bool {
		return cs.State == stateRunning
	})
	off := channelStatusOf(t, m, "off")
	if off.State != stateDisabled || off.Enabled || off.ItemIndex != -1 {
		t.Errorf("disabled channel status = %+v", off)
	}
	if fake.count() != 1 {
		t.Errorf("command calls = %d, want 1 (disabled channel must not launch)", fake.count())
	}
	mux := apiMux(server)
	for _, path := range []string{"/start", "/stop", "/switch"} {
		rec := doRequest(t, mux, http.MethodPost, "/api/v1/playout/channels/off"+path, `{"index":0}`)
		if rec.Code != http.StatusConflict {
			t.Errorf("POST %s on disabled channel = %d, want 409 (body %s)", path, rec.Code, rec.Body.String())
		}
	}
	rec := doRequest(t, mux, http.MethodPost, "/api/v1/playout/channels/missing/start", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown channel = %d, want 404", rec.Code)
	}
	rec = doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg?channel=off", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("epg for disabled channel = %d, want 404", rec.Code)
	}
	rec = doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("epg code = %d", rec.Code)
	}
	epg := decodeJSON[EPGResponse](t, rec)
	for _, p := range epg.Programs {
		if p.Channel != "news" {
			t.Errorf("default EPG includes disabled channel program %+v", p)
		}
	}
}

func TestModuleDisabled(t *testing.T) {
	fake := &fakeCommands{}
	m, server := setupTestPlayout(t, func(cfg *config.PlayoutConfig) {
		cfg.Enabled = false
	}, fake)
	status := m.Status()
	if status.Enabled || status.Running != 0 || len(status.Channels) != 1 || status.Channels[0].State != stateDisabled {
		t.Errorf("disabled module status = %+v", status)
	}
	if fake.count() != 0 {
		t.Errorf("command calls = %d, want 0", fake.count())
	}
	mux := apiMux(server)
	rec := doRequest(t, mux, http.MethodPost, "/api/v1/playout/channels/news/start", "")
	if rec.Code != http.StatusConflict {
		t.Errorf("start on disabled module = %d, want 409", rec.Code)
	}
	rec = doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg?hours=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("epg on disabled module = %d", rec.Code)
	}
	epg := decodeJSON[EPGResponse](t, rec)
	if len(epg.Programs) != 0 {
		t.Errorf("epg programs on disabled module = %d, want 0", len(epg.Programs))
	}
	rec = doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg.xml", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<tv") {
		t.Errorf("epg.xml on disabled module = %d %q", rec.Code, rec.Body.String())
	}
}

type fakeRecordModule struct {
	path string
	err  error
}

func (f *fakeRecordModule) Name() string                   { return "record" }
func (f *fakeRecordModule) Init(*core.Server) error        { return nil }
func (f *fakeRecordModule) Hooks() []core.HookRegistration { return nil }
func (f *fakeRecordModule) Close() error                   { return nil }
func (f *fakeRecordModule) LocalRecordingPath(string) (string, error) {
	return f.path, f.err
}

type fakeDVRModule struct {
	segments []core.DVRClipSegment
	ok       bool
}

func (f *fakeDVRModule) Name() string                   { return "dvr" }
func (f *fakeDVRModule) Init(*core.Server) error        { return nil }
func (f *fakeDVRModule) Hooks() []core.HookRegistration { return nil }
func (f *fakeDVRModule) Close() error                   { return nil }
func (f *fakeDVRModule) DVRClipSegments(string) ([]core.DVRClipSegment, bool) {
	return f.segments, f.ok
}

func TestModuleResolvesRecordingAndDVRItems(t *testing.T) {
	dir := t.TempDir()
	recPath := writeMediaFile(t, dir, "recordings/live-show.mp4")
	segA := writeMediaFile(t, dir, "dvr/seg-0.ts")
	segB := writeMediaFile(t, dir, "dvr/seg-1.ts")
	rec := &fakeRecordModule{path: recPath}
	dvr := &fakeDVRModule{ok: true, segments: []core.DVRClipSegment{
		{SeqNum: 0, Path: segA},
		{SeqNum: 1, Path: segB},
		{SeqNum: 2, Path: ""},
		{SeqNum: 3, Path: filepath.Join(dir, "dvr", "missing.ts")},
	}}
	fake := &fakeCommands{}
	m, _ := setupTestPlayout(t, func(cfg *config.PlayoutConfig) {
		cfg.Channels[0].Items = []config.PlayoutItemConfig{
			{Title: "Recorded", Recording: "live-show.mp4", Duration: 30 * time.Minute},
			{Title: "DVR", DVR: "live/studio", Duration: 30 * time.Minute},
		}
	}, fake, rec, dvr)
	waitForChannel(t, m, "news", "channel running", func(cs ChannelStatus) bool {
		return cs.State == stateRunning && cs.ItemCount == 2
	})
	calls := fake.snapshot()
	if len(calls) != 1 {
		t.Fatalf("command calls = %d, want 1", len(calls))
	}
	got := concatFiles(t, listPathFromArgs(t, calls[0].args))
	want := []string{recPath, segA, segB}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("concat files = %q, want %q", got, want)
	}
}

func TestModuleReportsUnresolvableItems(t *testing.T) {
	fake := &fakeCommands{}
	m, _ := setupTestPlayout(t, func(cfg *config.PlayoutConfig) {
		cfg.RestartDelay = 50 * time.Millisecond
		cfg.Channels[0].Items = []config.PlayoutItemConfig{
			{Title: "Missing", File: "news/missing.mp4", Duration: time.Hour},
		}
	}, fake)
	cs := waitForChannel(t, m, "news", "channel restarting on missing media", func(cs ChannelStatus) bool {
		return cs.State == stateRestarting
	})
	if !strings.Contains(cs.LastError, "missing.mp4") {
		t.Errorf("last_error = %q, want missing file path", cs.LastError)
	}

	fake2 := &fakeCommands{}
	m2, _ := setupTestPlayout(t, func(cfg *config.PlayoutConfig) {
		cfg.RestartDelay = 50 * time.Millisecond
		cfg.Channels[0].Items = []config.PlayoutItemConfig{
			{Title: "Recorded", Recording: "live-show.mp4", Duration: time.Hour},
		}
	}, fake2)
	cs = waitForChannel(t, m2, "news", "channel restarting without record module", func(cs ChannelStatus) bool {
		return cs.State == stateRestarting
	})
	if !strings.Contains(cs.LastError, "record") {
		t.Errorf("last_error = %q, want mention of the record module", cs.LastError)
	}
}

func fixedClockModule(t *testing.T, now time.Time, mutate func(*config.PlayoutConfig), fake *fakeCommands) (*Module, *core.Server) {
	t.Helper()
	mediaDir := t.TempDir()
	for _, rel := range []string{"news/headlines.mp4", "news/recap.mp4", "news/promo.mp4"} {
		writeMediaFile(t, mediaDir, rel)
	}
	cfg := config.Defaults()
	cfg.Playout = testPlayoutConfig(mediaDir)
	if mutate != nil {
		mutate(&cfg.Playout)
	}
	server := core.NewServer(cfg)
	m := NewModule()
	m.command = fake.command
	m.now = func() time.Time { return now }
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	waitForChannel(t, m, "news", "channel running", func(cs ChannelStatus) bool { return cs.State == stateRunning })
	return m, server
}

func TestEPGJSONEndpoint(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	_, server := fixedClockModule(t, now, nil, &fakeCommands{})
	mux := apiMux(server)

	rec := doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg?hours=2", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("epg code = %d body=%s", rec.Code, rec.Body.String())
	}
	epg := decodeJSON[EPGResponse](t, rec)
	if !epg.From.Equal(now) || !epg.To.Equal(now.Add(2*time.Hour)) || epg.Truncated {
		t.Errorf("epg window = %s..%s truncated=%v, want %s..%s", epg.From, epg.To, epg.Truncated, now, now.Add(2*time.Hour))
	}
	if len(epg.Programs) != 3 {
		t.Fatalf("programs = %d, want 3: %+v", len(epg.Programs), epg.Programs)
	}
	if epg.Programs[0].Title != "Headlines" || !epg.Programs[0].Start.Equal(now) || !epg.Programs[0].End.Equal(now.Add(time.Hour)) {
		t.Errorf("first program = %+v", epg.Programs[0])
	}
	if epg.Programs[2].Title != "Promo" || !epg.Programs[2].End.Equal(now.Add(2*time.Hour)) {
		t.Errorf("last program = %+v", epg.Programs[2])
	}

	rec = doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("default epg code = %d", rec.Code)
	}
	full := decodeJSON[EPGResponse](t, rec)
	if !full.To.Equal(now.Add(24*time.Hour)) || len(full.Programs) != 36 {
		t.Errorf("default window to=%s programs=%d, want +24h and 36", full.To, len(full.Programs))
	}
	for i := 1; i < len(full.Programs); i++ {
		if full.Programs[i].Start.Before(full.Programs[i-1].Start) {
			t.Errorf("programs not sorted at %d", i)
		}
		if !full.Programs[i].Start.Equal(full.Programs[i-1].End) {
			t.Errorf("gap or overlap between %d and %d", i-1, i)
		}
	}

	rec = doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg?channel=news&hours=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("channel epg code = %d", rec.Code)
	}
	one := decodeJSON[EPGResponse](t, rec)
	if len(one.Programs) != 1 || one.Programs[0].Title != "Headlines" {
		t.Errorf("channel epg programs = %+v", one.Programs)
	}

	for _, q := range []string{"hours=0", "hours=25", "hours=abc", "hours=-1"} {
		rec = doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg?"+q, "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("epg?%s code = %d, want 400", q, rec.Code)
		}
	}
	rec = doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg?channel=missing", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("epg for unknown channel = %d, want 404", rec.Code)
	}
}

func TestEPGXMLTVEndpoint(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	_, server := fixedClockModule(t, now, func(cfg *config.PlayoutConfig) {
		cfg.Channels[0].Items[0].Description = "Top stories"
	}, &fakeCommands{})
	mux := apiMux(server)

	rec := doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg.xml?hours=2", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("epg.xml code = %d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/xml") {
		t.Errorf("content type = %q", ct)
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, xml.Header) {
		t.Errorf("missing xml header: %q", body[:min(len(body), 80)])
	}
	var tv struct {
		XMLName   xml.Name `xml:"tv"`
		Generator string   `xml:"generator-info-name,attr"`
		Channels  []struct {
			ID          string `xml:"id,attr"`
			DisplayName string `xml:"display-name"`
		} `xml:"channel"`
		Programmes []struct {
			Start   string `xml:"start,attr"`
			Stop    string `xml:"stop,attr"`
			Channel string `xml:"channel,attr"`
			Title   string `xml:"title"`
			Desc    string `xml:"desc"`
		} `xml:"programme"`
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &tv); err != nil {
		t.Fatalf("xml decode: %v body=%s", err, body)
	}
	if tv.Generator != "LiveForge" || len(tv.Channels) != 1 || tv.Channels[0].ID != "playout/news" || tv.Channels[0].DisplayName != "news" {
		t.Errorf("xml channels = %+v generator=%q", tv.Channels, tv.Generator)
	}
	if len(tv.Programmes) != 3 {
		t.Fatalf("xml programmes = %d, want 3", len(tv.Programmes))
	}
	first := tv.Programmes[0]
	if first.Channel != "playout/news" || first.Title != "Headlines" || first.Desc != "Top stories" {
		t.Errorf("first programme = %+v", first)
	}
	if first.Start != "20261230120000 +0000" || first.Stop != "20261230130000 +0000" {
		t.Errorf("first programme times = %q..%q", first.Start, first.Stop)
	}
	if tv.Programmes[1].Desc != "" {
		t.Errorf("second programme desc = %q, want empty", tv.Programmes[1].Desc)
	}

	rec = doRequest(t, mux, http.MethodGet, "/api/v1/playout/epg.xml?channel=news&hours=1", "")
	var single struct {
		Channels []struct {
			ID string `xml:"id,attr"`
		} `xml:"channel"`
		Programmes []struct {
			Title string `xml:"title"`
		} `xml:"programme"`
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &single); err != nil {
		t.Fatalf("xml decode single: %v", err)
	}
	if len(single.Programmes) != 1 || len(single.Channels) != 1 {
		t.Errorf("single-channel xml = %+v", single)
	}
}

func TestEPGTruncated(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	_, server := fixedClockModule(t, now, func(cfg *config.PlayoutConfig) {
		cfg.Channels[0].Items = []config.PlayoutItemConfig{
			{Title: "Second", File: "news/headlines.mp4", Duration: time.Second},
		}
	}, &fakeCommands{})
	rec := doRequest(t, apiMux(server), http.MethodGet, "/api/v1/playout/epg?hours=24", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("epg code = %d", rec.Code)
	}
	epg := decodeJSON[EPGResponse](t, rec)
	if !epg.Truncated || len(epg.Programs) != maxEPGPrograms {
		t.Errorf("truncated=%v programs=%d, want true and %d", epg.Truncated, len(epg.Programs), maxEPGPrograms)
	}
}

func TestSwitchValidation(t *testing.T) {
	fake := &fakeCommands{}
	m, server := setupTestPlayout(t, nil, fake)
	waitForChannel(t, m, "news", "channel running", func(cs ChannelStatus) bool { return cs.State == stateRunning })
	mux := apiMux(server)
	cases := []struct {
		body string
		want int
	}{
		{"", http.StatusBadRequest},
		{"not json", http.StatusBadRequest},
		{"{}", http.StatusBadRequest},
		{`{"index":3}`, http.StatusBadRequest},
		{`{"index":-1}`, http.StatusBadRequest},
		{`{"index":1,"next":true}`, http.StatusBadRequest},
		{`{"next":false}`, http.StatusBadRequest},
		{`{"index":"one"}`, http.StatusBadRequest},
		{`{"index":1,"extra":true}`, http.StatusBadRequest},
		{`{"index":1} trailing`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		rec := doRequest(t, mux, http.MethodPost, "/api/v1/playout/channels/news/switch", tc.body)
		if rec.Code != tc.want {
			t.Errorf("switch body %q = %d, want %d (body %s)", tc.body, rec.Code, tc.want, rec.Body.String())
		}
	}
	if fake.count() != 1 {
		t.Errorf("invalid switches launched ffmpeg: calls = %d", fake.count())
	}
}

func TestRoutesAndPermissions(t *testing.T) {
	m, server := setupTestPlayout(t, nil, &fakeCommands{})
	waitForChannel(t, m, "news", "channel running", func(cs ChannelStatus) bool { return cs.State == stateRunning })
	want := map[string]string{
		"GET /api/v1/playout/status":                  "server:read",
		"GET /api/v1/playout/epg":                     "streams:read",
		"GET /api/v1/playout/epg.xml":                 "streams:read",
		"POST /api/v1/playout/channels/{name}/start":  "playout:control",
		"POST /api/v1/playout/channels/{name}/stop":   "playout:control",
		"POST /api/v1/playout/channels/{name}/switch": "playout:control",
	}
	handlers := server.APIHandlers()
	for pattern, permission := range want {
		h, ok := handlers[pattern]
		if !ok {
			t.Errorf("missing route %q", pattern)
			continue
		}
		ph, ok := h.(core.APIPermissionHandler)
		if !ok {
			t.Errorf("route %q has no API permission metadata", pattern)
			continue
		}
		if got := ph.APIPermission(); got != permission {
			t.Errorf("route %q permission = %q, want %q", pattern, got, permission)
		}
	}
	if len(handlers) != len(want) {
		t.Errorf("registered routes = %d, want %d", len(handlers), len(want))
	}
}

func TestModuleCloseStopsProcesses(t *testing.T) {
	fake := &fakeCommands{}
	cfg := config.Defaults()
	mediaDir := t.TempDir()
	writeMediaFile(t, mediaDir, "news/headlines.mp4")
	cfg.Playout = testPlayoutConfig(mediaDir)
	cfg.Playout.Channels[0].Items = cfg.Playout.Channels[0].Items[:1]
	server := core.NewServer(cfg)
	m := NewModule()
	m.command = fake.command
	if err := m.Init(server); err != nil {
		t.Fatalf("Init: %v", err)
	}
	running := waitForChannel(t, m, "news", "channel running", func(cs ChannelStatus) bool { return cs.State == stateRunning })
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if processAlive(running.PID) {
		t.Errorf("process %d still alive after Close", running.PID)
	}
	if _, err := os.Stat(m.tempDir); !os.IsNotExist(err) {
		t.Errorf("temp dir %s still exists after Close (err=%v)", m.tempDir, err)
	}
	// Close is idempotent.
	if err := m.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	rec := doRequest(t, apiMux(server), http.MethodPost, "/api/v1/playout/channels/news/start", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("control after Close = %d, want 503", rec.Code)
	}
}
