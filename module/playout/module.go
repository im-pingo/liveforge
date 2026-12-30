// Package playout implements 24/7 scheduled playout channels (VOD-as-live).
// Each enabled channel runs an external ffmpeg process that reads a concat
// list of playlist items at native frame rate and publishes it to the local
// RTMP listener, so recording, DVR, restream, and AI pipelines see an
// ordinary live publisher. LiveForge never decodes media in-process.
package playout

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	apiPrefix = "/api/v1/playout"

	// maxControlBodyBytes bounds switch request bodies.
	maxControlBodyBytes = 4 << 10
	// maxStderrBytes bounds the ffmpeg stderr tail retained for last_error.
	maxStderrBytes = 4 << 10
	// ffmpegWaitDelay bounds how long Wait blocks on inherited pipes after
	// the process is cancelled.
	ffmpegWaitDelay = 2 * time.Second
)

// commandFunc builds the ffmpeg command for a channel launch. Tests replace
// it to run a stub process.
type commandFunc func(ctx context.Context, name string, args ...string) *exec.Cmd

// Module owns playout channel configuration, channel supervisors, and the
// status and EPG endpoints. Playout configuration is restart-required.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.PlayoutConfig]

	mediaDir string
	tempDir  string
	seq      atomic.Uint64

	runners []*channelRunner
	byName  map[string]*channelRunner

	now     func() time.Time
	command commandFunc

	stopCh    chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// NewModule creates a playout module. It is inert until Init loads an enabled
// playout section.
func NewModule() *Module { return &Module{} }

// Name returns the module name.
func (m *Module) Name() string { return "playout" }

// Hooks returns the module's event hooks (none for the playout module).
func (m *Module) Hooks() []core.HookRegistration { return nil }

var _ core.Module = (*Module)(nil)

// Init stores the configuration, registers the API handlers, and starts one
// supervisor per enabled channel. Handlers are registered even when the
// module is disabled so the management API can report the disabled state.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Playout
	m.cfg.Store(&cfg)
	if m.now == nil {
		m.now = time.Now
	}
	if m.command == nil {
		m.command = exec.CommandContext
	}
	m.stopCh = make(chan struct{})
	m.byName = make(map[string]*channelRunner, len(cfg.Channels))

	if cfg.Enabled {
		resolved, err := config.ResolveUserPath(mediaDirValue(&cfg))
		if err != nil {
			return fmt.Errorf("playout media_dir: %w", err)
		}
		abs, err := filepath.Abs(resolved)
		if err != nil {
			return fmt.Errorf("playout media_dir: %w", err)
		}
		tempDir, err := os.MkdirTemp("", "liveforge-playout-*")
		if err != nil {
			return fmt.Errorf("playout temp dir: %w", err)
		}
		m.mediaDir = abs
		m.tempDir = tempDir
	}

	now := m.now()
	for _, chCfg := range cfg.Channels {
		r := newChannelRunner(m, chCfg, !cfg.Enabled || !chCfg.ChannelEnabled(), now)
		m.runners = append(m.runners, r)
		m.byName[chCfg.Name] = r
	}
	registerAPI(s, m)

	if !cfg.Enabled {
		slog.Info("playout disabled", "module", "playout")
		return nil
	}
	for _, r := range m.runners {
		if r.disabled {
			continue
		}
		m.wg.Add(1)
		go func(r *channelRunner) {
			defer m.wg.Done()
			r.run()
		}(r)
	}
	slog.Info("playout enabled", "module", "playout",
		"channels", len(m.runners), "media_dir", m.mediaDir, "publish_base_url", publishBaseValue(&cfg))
	return nil
}

// Close stops every channel process and removes the temporary concat lists.
func (m *Module) Close() error {
	m.closeOnce.Do(func() {
		if m.stopCh != nil {
			close(m.stopCh)
		}
		m.wg.Wait()
		if m.tempDir != "" {
			if err := os.RemoveAll(m.tempDir); err != nil {
				slog.Warn("failed to remove playout temp dir", "module", "playout", "dir", m.tempDir, "error", err)
			}
		}
	})
	return nil
}

// Status is the /api/v1/playout/status response.
type Status struct {
	Enabled        bool            `json:"enabled"`
	MediaDir       string          `json:"media_dir,omitempty"`
	FFmpegPath     string          `json:"ffmpeg_path,omitempty"`
	PublishBaseURL string          `json:"publish_base_url,omitempty"`
	RestartDelayMS int64           `json:"restart_delay_ms"`
	EPGWindowSec   int64           `json:"epg_window_seconds"`
	Running        int             `json:"running"`
	Channels       []ChannelStatus `json:"channels"`
}

// Status returns a point-in-time snapshot of every configured channel.
func (m *Module) Status() Status {
	cfg := m.cfg.Load()
	if cfg == nil {
		return Status{Channels: make([]ChannelStatus, 0)}
	}
	st := Status{
		Enabled:        cfg.Enabled,
		MediaDir:       m.mediaDir,
		FFmpegPath:     ffmpegPathValue(cfg),
		PublishBaseURL: publishBaseValue(cfg),
		RestartDelayMS: m.restartDelay(cfg).Milliseconds(),
		EPGWindowSec:   int64(m.epgWindow(cfg) / time.Second),
		Channels:       make([]ChannelStatus, 0, len(m.runners)),
	}
	for _, r := range m.runners {
		cs := r.status()
		if cs.State == stateRunning {
			st.Running++
		}
		st.Channels = append(st.Channels, cs)
	}
	return st
}

func mediaDirValue(cfg *config.PlayoutConfig) string {
	if strings.TrimSpace(cfg.MediaDir) != "" {
		return cfg.MediaDir
	}
	return config.PlayoutDefaultMediaDir
}

func ffmpegPathValue(cfg *config.PlayoutConfig) string {
	if strings.TrimSpace(cfg.FFmpegPath) != "" {
		return cfg.FFmpegPath
	}
	return config.PlayoutDefaultFFmpegPath
}

func publishBaseValue(cfg *config.PlayoutConfig) string {
	if strings.TrimSpace(cfg.PublishBaseURL) != "" {
		return cfg.PublishBaseURL
	}
	return config.PlayoutDefaultPublishBaseURL
}

func (m *Module) epgWindow(cfg *config.PlayoutConfig) time.Duration {
	if cfg.EPGWindow > 0 {
		return cfg.EPGWindow
	}
	return config.PlayoutDefaultEPGWindow
}

func (m *Module) restartDelay(cfg *config.PlayoutConfig) time.Duration {
	if cfg.RestartDelay > 0 {
		return cfg.RestartDelay
	}
	return config.PlayoutDefaultRestartDelay
}

// recordingPathSource is the optional record-module accessor used to play
// completed local recordings. Recordings stored on remote storage are not
// playable.
type recordingPathSource interface {
	LocalRecordingPath(id string) (string, error)
}

// resolveItems resolves the media files for one launch in playback order,
// starting at startIndex and wrapping for looping channels.
func (m *Module) resolveItems(sched *schedule, startIndex int) ([]string, error) {
	order := rotateOrder(len(sched.items), startIndex, sched.loop)
	paths := make([]string, 0, len(order))
	for _, idx := range order {
		item := sched.items[idx]
		switch item.PlayoutSource() {
		case "file":
			p, err := m.resolveMediaFile(item.File)
			if err != nil {
				return nil, err
			}
			paths = append(paths, p)
		case "recording":
			p, err := m.resolveRecording(item.Recording)
			if err != nil {
				return nil, err
			}
			paths = append(paths, p)
		case "dvr":
			segs, err := m.resolveDVR(item.DVR)
			if err != nil {
				return nil, err
			}
			paths = append(paths, segs...)
		default:
			return nil, fmt.Errorf("playout: item %d has no media source", idx)
		}
	}
	return paths, nil
}

func (m *Module) resolveMediaFile(rel string) (string, error) {
	clean := path.Clean(filepath.ToSlash(rel))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
		return "", fmt.Errorf("playout: invalid media file %q", rel)
	}
	full := filepath.Join(m.mediaDir, filepath.FromSlash(clean))
	if inside, err := filepath.Rel(m.mediaDir, full); err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("playout: media file %q escapes the media directory", rel)
	}
	info, err := os.Stat(full)
	if err != nil {
		return "", fmt.Errorf("playout: media file %q: %w", rel, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("playout: media file %q is a directory", rel)
	}
	return full, nil
}

func (m *Module) resolveRecording(id string) (string, error) {
	src, ok := m.server.ModuleByName("record").(recordingPathSource)
	if !ok || src == nil {
		return "", fmt.Errorf("playout: recording %q unavailable: record module is not enabled", id)
	}
	p, err := src.LocalRecordingPath(id)
	if err != nil {
		return "", fmt.Errorf("playout: recording %q: %w", id, err)
	}
	return absPath(p)
}

func (m *Module) resolveDVR(streamKey string) ([]string, error) {
	src, ok := m.server.ModuleByName("dvr").(core.DVRClipSource)
	if !ok || src == nil {
		return nil, fmt.Errorf("playout: dvr source %q unavailable: dvr module is not enabled", streamKey)
	}
	segments, ok := src.DVRClipSegments(streamKey)
	if !ok || len(segments) == 0 {
		return nil, fmt.Errorf("playout: dvr source %q has no retained segments", streamKey)
	}
	paths := make([]string, 0, len(segments))
	for _, seg := range segments {
		if seg.Path == "" {
			continue
		}
		p, err := absPath(seg.Path)
		if err != nil {
			continue
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("playout: dvr source %q has no readable segments", streamKey)
	}
	return paths, nil
}

func absPath(p string) (string, error) {
	if filepath.IsAbs(p) {
		return p, nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("playout: resolve path %q: %w", p, err)
	}
	return abs, nil
}

func (m *Module) writeConcatList(name, content string) (string, error) {
	seq := m.seq.Add(1)
	file := filepath.Join(m.tempDir, fmt.Sprintf("%s-%d.ffconcat", name, seq))
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		return "", fmt.Errorf("playout: write concat list: %w", err)
	}
	return file, nil
}

// tailBuffer retains the last max bytes written to it. ffmpeg stderr is
// attached to it so a failed launch can report the most recent diagnostic.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newTailBuffer(max int) *tailBuffer { return &tailBuffer{max: max} }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.max {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-b.max:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
