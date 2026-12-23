package moderation

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

const (
	defaultActionWindow  = 5 * time.Second
	defaultSlateDuration = 30 * time.Second
	slatePublisherPrefix = "slate-"
)

// actionOutcome carries what one moderation rule actually enforced on the
// live stream so the retained hit and emitted event can report it.
type actionOutcome struct {
	action        string
	kicked        bool
	applied       bool
	windowStartMS int64
	windowEndMS   int64
	slateStream   string
}

// actionWindow resolves the stream DTS window [start, end) targeted by a mute
// or cut rule. The analysis event's media bounds win; otherwise the job window
// attached to the analysis result is used, and a rule duration provides the
// fallback window starting at the current live DTS.
func actionWindow(ctx *core.EventContext, event core.AnalysisEvent, rule config.ModerationRule, liveDTS int64) (int64, int64, bool) {
	if event.EndMS > event.StartMS {
		return event.StartMS, event.EndMS, true
	}
	if ctx != nil {
		if window, ok := ctx.Extra["window"].(core.AnalysisWindow); ok && window.EndMS > window.StartMS {
			return window.StartMS, window.EndMS, true
		}
	}
	if liveDTS == math.MinInt64 {
		return 0, 0, false
	}
	duration := rule.Duration
	if duration <= 0 {
		duration = defaultActionWindow
	}
	return liveDTS, liveDTS + duration.Milliseconds(), true
}

// applyOutputDirective installs a viewer-only mute or cut directive on the
// stream that produced the analysis event. Directives never affect internal
// consumers (recording, DVR, analysis). With output delay configured the
// flagged window is still in the ring buffer when the analysis result lands,
// so delayed viewers never see the offending media.
func (m *Module) applyOutputDirective(ctx *core.EventContext, event core.AnalysisEvent, rule config.ModerationRule, action string) (bool, int64, int64) {
	stream, ok := m.server.StreamHub().Find(ctx.StreamKey)
	if !ok || stream.State() == core.StreamStateDestroying {
		return false, 0, 0
	}
	pub := stream.Publisher()
	if pub == nil {
		return false, 0, 0
	}
	if ctx.PublisherID != "" && pub.ID() != ctx.PublisherID {
		return false, 0, 0
	}
	startup := stream.StartupSnapshot()
	if ctx.PublisherGeneration != 0 && startup.Generation != ctx.PublisherGeneration {
		return false, 0, 0
	}
	start, end, ok := actionWindow(ctx, event, rule, stream.LiveDTS())
	if !ok {
		return false, 0, 0
	}
	if !stream.AddOutputDirective(action, start, end) {
		return false, 0, 0
	}
	return true, start, end
}

// slate disconnects the offending publisher and switches the stream to the
// configured backup source for a bounded duration. The backup source is
// republished through an internal publisher so every existing viewer-facing
// consumer (HLS, DASH, RTMP, RTSP, WebRTC, SRT) follows the new generation
// without protocol-specific code.
func (m *Module) slate(ctx *core.EventContext, policy config.ModerationPolicy) (bool, string) {
	slateKey := strings.TrimSpace(policy.SlateStream)
	if slateKey == "" || slateKey == ctx.StreamKey {
		return false, ""
	}
	target, ok := m.server.StreamHub().Find(ctx.StreamKey)
	if !ok || target.State() == core.StreamStateDestroying {
		return false, ""
	}
	source, ok := m.server.StreamHub().Find(slateKey)
	if !ok || source.State() != core.StreamStatePublishing {
		slog.Warn("moderation slate source unavailable", "module", "moderation",
			"stream", ctx.StreamKey, "slate_stream", slateKey)
		return false, ""
	}
	sourceSnapshot := source.ViewerSnapshot()
	if !sourceSnapshot.Ready || !source.IsPublisherGeneration(sourceSnapshot.Generation) {
		return false, ""
	}
	baseDTS := target.LiveDTS()
	if !m.kick(ctx) {
		return false, ""
	}
	duration := policy.SlateDuration
	if duration <= 0 {
		duration = defaultSlateDuration
	}
	info := sourceSnapshot.MediaInfo
	pub := newSlatePublisher(ctx.StreamKey, &info)
	if err := target.SetPublisher(pub); err != nil {
		slog.Warn("moderation slate publisher rejected", "module", "moderation",
			"stream", ctx.StreamKey, "slate_stream", slateKey, "error", err)
		return false, ""
	}
	startup := target.StartupSnapshot()
	if err := m.server.GetEventBus().EmitAsync(core.EventPublish, &core.EventContext{
		StreamKey:           ctx.StreamKey,
		StreamInstanceID:    startup.StreamInstanceID,
		PublisherGeneration: startup.Generation,
		PublisherID:         pub.ID(),
		Protocol:            "moderation",
		Extra: map[string]any{
			"slate":              true,
			"slate_stream":       slateKey,
			"slate_duration_ms":  duration.Milliseconds(),
			"replaced_publisher": ctx.PublisherID,
		},
	}); err != nil {
		target.RemovePublisherIf(pub)
		slog.Warn("moderation slate lifecycle admission failed", "module", "moderation",
			"stream", ctx.StreamKey, "error", err)
		return false, ""
	}
	go m.runSlate(pub, target, source, baseDTS, duration)
	return true, slateKey
}

func (m *Module) runSlate(pub *slatePublisher, target, source *core.Stream, baseDTS int64, duration time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), duration)
	defer cancel()
	go func() {
		select {
		case <-pub.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	defer m.finishSlate(pub, target)

	var (
		dtsOffset  int64
		haveOffset bool
	)
	rebase := func(frame *avframe.AVFrame) *avframe.AVFrame {
		cloned := *frame
		cloned.Payload = append([]byte(nil), frame.Payload...)
		cloned.AudioCodecEpoch = 0
		cloned.AudioProvenance = avframe.FrameProvenanceSource
		if frame.FrameType == avframe.FrameTypeSequenceHeader {
			cloned.DTS = 0
			cloned.PTS = 0
			return &cloned
		}
		if !haveOffset {
			haveOffset = true
			if baseDTS != math.MinInt64 {
				dtsOffset = baseDTS + 1 - frame.DTS
			}
		}
		cloned.DTS += dtsOffset
		cloned.PTS += dtsOffset
		return &cloned
	}

	for ctx.Err() == nil {
		snapshot, ok := waitSlateSource(ctx, source)
		if !ok {
			return
		}
		if vsh := snapshot.VideoSequenceHeader; vsh != nil && target.WriteFrameForPublisher(pub, rebase(vsh)) == false && target.Publisher() != pub {
			return
		}
		if ash := snapshot.AudioSequenceHeader; ash != nil && target.WriteFrameForPublisher(pub, rebase(ash)) == false && target.Publisher() != pub {
			return
		}
		for _, frame := range snapshot.ReplayFrames {
			if frame == nil || frame.FrameType == avframe.FrameTypeSequenceHeader {
				continue
			}
			if !target.WriteFrameForPublisher(pub, rebase(frame)) && target.Publisher() != pub {
				return
			}
		}
		reader := source.ViewerReaderAt(snapshot.LiveCursor)
		for {
			result := reader.ReadResultContext(ctx)
			if result.Overwritten > 0 {
				reader.AdvanceToLive()
				break
			}
			if !result.OK {
				break
			}
			frame := result.Value
			if frame == nil {
				continue
			}
			if !target.WriteFrameForPublisher(pub, rebase(frame)) && target.Publisher() != pub {
				reader.Close()
				return
			}
		}
		reader.Close()
	}
}

// waitSlateSource waits until the backup stream has a ready viewer generation
// that matches the captured generation, or until ctx ends.
func waitSlateSource(ctx context.Context, source *core.Stream) (core.StreamStartupSnapshot, bool) {
	pending := source.ViewerSnapshot()
	if pending.Generation == 0 || pending.GenerationDone == nil {
		return core.StreamStartupSnapshot{}, false
	}
	if pending.Ready {
		if !source.IsPublisherGeneration(pending.Generation) {
			return core.StreamStartupSnapshot{}, false
		}
		return pending, true
	}
	waitCtx, cancel := context.WithCancel(ctx)
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-pending.GenerationDone:
			cancel()
		case <-waitCtx.Done():
		}
	}()
	snapshot, ok := source.WaitForViewerStartup(waitCtx)
	cancel()
	<-watcherDone
	if !ok || snapshot.Generation != pending.Generation {
		return core.StreamStartupSnapshot{}, false
	}
	return snapshot, source.IsPublisherGeneration(snapshot.Generation)
}

func (m *Module) finishSlate(pub *slatePublisher, target *core.Stream) {
	_ = pub.Close()
	startup := target.StartupSnapshot()
	if !target.RemovePublisherIf(pub) {
		return
	}
	if err := m.server.GetEventBus().EmitAsync(core.EventPublishStop, &core.EventContext{
		StreamKey:           target.Key(),
		StreamInstanceID:    startup.StreamInstanceID,
		PublisherGeneration: startup.Generation,
		PublisherID:         pub.ID(),
		Protocol:            "moderation",
		Extra:               map[string]any{"slate": true},
	}); err != nil {
		slog.Error("slate publisher terminal lifecycle admission failed", "module", "moderation",
			"stream", target.Key(), "error", err)
	}
}

// slatePublisher is the internal core.Publisher that carries a backup stream
// into a moderated stream. Frames are cloned and rebased before writing so
// the backup stream's ring frames are never mutated.
type slatePublisher struct {
	id   string
	info *avframe.MediaInfo
	done chan struct{}
	once sync.Once
}

var slatePublisherSequence atomic.Uint64

func newSlatePublisher(targetKey string, info *avframe.MediaInfo) *slatePublisher {
	seq := slatePublisherSequence.Add(1)
	return &slatePublisher{
		id:   fmt.Sprintf("%s%s-%d", slatePublisherPrefix, targetKey, seq),
		info: info,
		done: make(chan struct{}),
	}
}

func (p *slatePublisher) ID() string { return p.id }

func (p *slatePublisher) MediaInfo() *avframe.MediaInfo { return p.info }

func (p *slatePublisher) Close() error {
	p.once.Do(func() { close(p.done) })
	return nil
}

var _ core.Publisher = (*slatePublisher)(nil)
