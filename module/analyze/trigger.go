package analyze

import (
	"log/slog"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	triggerEventAlarm      = "alarm"
	triggerEventModeration = "moderation"
	maxTriggerCooldowns    = 1024
)

// onAlarmTrigger starts a bounded analysis session when a GB28181 alarm names
// a device whose stream is publishing. The alarm event itself carries no
// stream key, so it is resolved through the gb28181 alarm stream resolver.
func (m *Module) onAlarmTrigger(ctx *core.EventContext) error {
	streamKey := strings.TrimSpace(ctx.StreamKey)
	if streamKey == "" && ctx.Extra != nil {
		deviceID, _ := ctx.Extra["device_id"].(string)
		streamKey = m.resolveAlarmStream(strings.TrimSpace(deviceID))
	}
	return m.handleTrigger(triggerEventAlarm, streamKey)
}

func (m *Module) onModerationTrigger(ctx *core.EventContext) error {
	return m.handleTrigger(triggerEventModeration, ctx.StreamKey)
}

func (m *Module) resolveAlarmStream(deviceID string) string {
	if deviceID == "" || m.server == nil {
		return ""
	}
	module := m.server.ModuleByName("gb28181")
	resolver, ok := module.(core.AlarmStreamResolver)
	if !ok {
		return ""
	}
	for _, key := range resolver.StreamKeysForDevice(deviceID) {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		stream, found := m.server.StreamHub().Find(key)
		if !found || stream.State() != core.StreamStatePublishing {
			continue
		}
		return key
	}
	return ""
}

func (m *Module) handleTrigger(eventName, streamKey string) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || !cfg.Triggers.Enabled {
		return nil
	}
	if !triggerEventEnabled(cfg.Triggers.Events, eventName) {
		return nil
	}
	streamKey = strings.TrimSpace(streamKey)
	if streamKey == "" {
		return nil
	}
	pattern := strings.TrimSpace(cfg.Triggers.StreamPattern)
	if pattern == "" {
		pattern = cfg.StreamPattern
	}
	if !matchPattern(pattern, streamKey) {
		return nil
	}
	backend, ok := config.ResolveAnalyzeTrigger(*cfg)
	if !ok {
		m.triggerSkipped.Add(1)
		slog.Warn("analysis trigger backend is not configured", "module", "analyze", "backend", cfg.Triggers.Backend)
		return nil
	}
	if !matchPattern(backend.Config.StreamPattern, streamKey) {
		return nil
	}
	stream, found := m.server.StreamHub().Find(streamKey)
	if !found || stream.State() != core.StreamStatePublishing {
		return nil
	}
	snapshot := stream.StartupSnapshot()
	publisherID := snapshot.PublisherID
	if publisherID == "" {
		if pub := stream.Publisher(); pub != nil {
			publisherID = pub.ID()
		}
	}
	if publisherID == "" {
		return nil
	}
	if !m.consentAllowed(streamKey, core.ConsentAnalyze) {
		m.consentSkips.Add(1)
		return nil
	}
	policy, err := newSamplingPolicy(backend.Config)
	if err != nil {
		m.triggerSkipped.Add(1)
		slog.Warn("analysis trigger policy invalid", "module", "analyze", "error", err)
		return nil
	}
	if policy.audioFormat == config.AnalyzeAudioFormatPCM16K && backend.Config.Audio &&
		snapshot.MediaInfo.HasAudio() && !audioCodecToPCM16KSupported(snapshot.MediaInfo.AudioCodec) {
		m.triggerSkipped.Add(1)
		return nil
	}
	cooldownKey := streamKey + "|" + eventName
	if !m.allowTrigger(cooldownKey, cfg.Triggers.Cooldown) {
		m.triggerSkipped.Add(1)
		return nil
	}
	duration := cfg.Triggers.Duration
	if duration <= 0 {
		duration = config.DefaultAnalyzeTriggerDuration
	}
	if _, err := m.startSession(stream, streamKey, publisherID, snapshot.Generation, backend.Config, sessionOptions{
		backend:  backend.Name,
		trigger:  eventName,
		duration: duration,
	}); err != nil {
		m.triggerSkipped.Add(1)
		slog.Warn("analysis trigger session not started", "module", "analyze", "stream", streamKey,
			"event", eventName, "backend", backend.Name, "error", err)
		return nil
	}
	m.triggerStarted.Add(1)
	return nil
}

func triggerEventEnabled(events []string, name string) bool {
	for _, event := range events {
		if strings.EqualFold(strings.TrimSpace(event), name) {
			return true
		}
	}
	return false
}

// allowTrigger applies the per-stream, per-event cooldown and keeps the
// cooldown map bounded.
func (m *Module) allowTrigger(key string, cooldown time.Duration) bool {
	if cooldown <= 0 {
		return true
	}
	now := time.Now()
	m.cooldownMu.Lock()
	defer m.cooldownMu.Unlock()
	if m.cooldowns == nil {
		m.cooldowns = make(map[string]time.Time)
	}
	if last, ok := m.cooldowns[key]; ok && now.Sub(last) < cooldown {
		return false
	}
	if len(m.cooldowns) >= maxTriggerCooldowns {
		for k, at := range m.cooldowns {
			if now.Sub(at) >= cooldown {
				delete(m.cooldowns, k)
			}
		}
		if len(m.cooldowns) >= maxTriggerCooldowns {
			var oldestKey string
			var oldest time.Time
			for k, at := range m.cooldowns {
				if oldestKey == "" || at.Before(oldest) {
					oldestKey, oldest = k, at
				}
			}
			delete(m.cooldowns, oldestKey)
		}
	}
	m.cooldowns[key] = now
	return true
}
