package highlight

import (
	"math"
	"time"

	"github.com/im-pingo/liveforge/config"
)

const (
	// maxTrackedStreams bounds the per-stream cooldown map.
	maxTrackedStreams = 1024
	// defaultDVRSegment mirrors the DVR segment default used when the server
	// configuration is unavailable.
	defaultDVRSegment = 6 * time.Second
	// rewindSettleMargin covers keyframe alignment: a DVR segment closes on
	// the first keyframe after its target duration.
	rewindSettleMargin = 2 * time.Second
)

// clipWindow converts an event's media DTS span into a rewind clip window.
// It adds the configured pre- and post-roll, clamps the start at zero, and
// enforces max_clip while keeping the event start in the clip: post-roll is
// trimmed first, then pre-roll, and only then the tail of the event itself.
// ok is false when the event carries no usable window.
func clipWindow(startMS, endMS int64, preRoll, postRoll, maxClip time.Duration) (fromMS, toMS int64, ok bool) {
	if startMS < 0 || endMS <= startMS {
		return 0, 0, false
	}
	fromMS = max(0, startMS-max(0, preRoll.Milliseconds()))
	toMS = saturatingAdd(endMS, max(0, postRoll.Milliseconds()))
	maxMS := maxClip.Milliseconds()
	if maxMS <= 0 || toMS-fromMS <= maxMS {
		return fromMS, toMS, true
	}
	// Trim post-roll beyond the event end.
	toMS = max(endMS, fromMS+maxMS)
	if toMS-fromMS > maxMS {
		// The event plus pre-roll is still too long: trim pre-roll.
		fromMS = min(startMS, toMS-maxMS)
		if toMS-fromMS > maxMS {
			// The event alone exceeds max_clip: keep its first max_clip.
			toMS = fromMS + maxMS
		}
	}
	return fromMS, toMS, true
}

func saturatingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// rewindSettle is how long a rewind job waits after its trigger before it
// asks the DVR for the window. The DVR indexes a segment only once it closes,
// so the wait covers the post-roll plus one segment and its keyframe
// alignment. A clip that is still short is reported as truncated.
func (m *Module) rewindSettle(cfg *config.HighlightConfig) time.Duration {
	segment := defaultDVRSegment
	if m.server != nil {
		if current := m.server.Config(); current != nil && current.DVR.SegmentDuration > 0 {
			segment = current.DVR.SegmentDuration
		}
	}
	return max(0, cfg.PostRoll) + segment + rewindSettleMargin
}

// reserveCooldown claims the cooldown slot for one stream. It returns false
// while the previous trigger is still cooling down. The map is bounded:
// expired entries are pruned first, then the oldest entry is evicted.
func (m *Module) reserveCooldown(streamKey string, now time.Time, cooldown time.Duration) bool {
	m.cooldownMu.Lock()
	defer m.cooldownMu.Unlock()
	if last, seen := m.cooldown[streamKey]; seen && now.Sub(last) < cooldown {
		return false
	}
	if _, seen := m.cooldown[streamKey]; !seen && len(m.cooldown) >= maxTrackedStreams {
		m.pruneCooldownLocked(now, cooldown)
	}
	m.cooldown[streamKey] = now
	return true
}

// releaseCooldown returns a reserved slot when the trigger did not produce a
// queued job, so a dropped trigger does not suppress the next one.
func (m *Module) releaseCooldown(streamKey string, reservedAt time.Time) {
	m.cooldownMu.Lock()
	defer m.cooldownMu.Unlock()
	if last, seen := m.cooldown[streamKey]; seen && last.Equal(reservedAt) {
		delete(m.cooldown, streamKey)
	}
}

func (m *Module) pruneCooldownLocked(now time.Time, cooldown time.Duration) {
	for key, last := range m.cooldown {
		if now.Sub(last) >= cooldown {
			delete(m.cooldown, key)
		}
	}
	if len(m.cooldown) < maxTrackedStreams {
		return
	}
	var (
		oldestKey string
		oldest    time.Time
	)
	for key, last := range m.cooldown {
		if oldestKey == "" || last.Before(oldest) {
			oldestKey, oldest = key, last
		}
	}
	delete(m.cooldown, oldestKey)
}
