package moderation

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/docstore"
)

const (
	apiPrefix             = "/api/v1/moderation"
	hookConsumer          = "moderation"
	maxHitText            = 512
	maxCooldownEntries    = 1024
	defaultEventsLimit    = 100
	defaultReviewLimit    = 100
	maxReviewRequestBytes = 4 << 10
	maxReviewNoteBytes    = 512
	analysisEventsExtra   = "events"
)

// Module turns bounded analysis results into moderation hits. Rules are
// evaluated against events produced by module/analyze; the module never
// decodes media or calls a model itself.
type Module struct {
	server *core.Server
	cfg    atomic.Pointer[config.ModerationConfig]
	hits   *hitStore

	docs        docstore.Store
	persistCfg  config.PersistConfig
	persistMu   sync.Mutex
	restored    int
	expired     atomic.Uint64
	lastPersist atomic.Value
	sweepCancel context.CancelFunc
	sweepDone   chan struct{}

	mu        sync.Mutex
	cooldowns map[string]time.Time
	closing   bool

	hitsTotal  atomic.Uint64
	kicks      atomic.Uint64
	mutes      atomic.Uint64
	cuts       atomic.Uint64
	slates     atomic.Uint64
	suppressed atomic.Uint64
	redacted   atomic.Uint64
	lastError  atomic.Value
}

// Status is the bounded operator view of the moderation policy.
type Status struct {
	Enabled       bool          `json:"enabled"`
	StreamPattern string        `json:"stream_pattern"`
	Rules         int           `json:"rules"`
	Policies      int           `json:"policies"`
	Hits          uint64        `json:"hits"`
	Kicks         uint64        `json:"kicks"`
	Mutes         uint64        `json:"mutes"`
	Cuts          uint64        `json:"cuts"`
	Slates        uint64        `json:"slates"`
	Suppressed    uint64        `json:"suppressed"`
	Redacted      uint64        `json:"redacted"`
	Retained      int           `json:"retained"`
	Open          int           `json:"open"`
	Reviewed      int           `json:"reviewed"`
	LastError     string        `json:"last_error,omitempty"`
	Persist       PersistStatus `json:"persist"`
}

// NewModule creates a new moderation module.
func NewModule() *Module {
	m := &Module{cooldowns: make(map[string]time.Time)}
	m.lastError.Store("")
	m.lastPersist.Store("")
	return m
}

// Name returns the module name.
func (m *Module) Name() string { return "moderation" }

// Init binds the module to the server and publishes its read-only endpoints.
func (m *Module) Init(s *core.Server) error {
	m.server = s
	cfg := s.Config().Moderation
	m.cfg.Store(&cfg)
	m.hits = newHitStore(cfg.HistorySize)
	if cfg.Enabled && cfg.Persist.Enabled {
		if err := m.openPersist(s, cfg.Persist); err != nil {
			return err
		}
	}
	s.RegisterAPIHandler("POST "+apiPrefix+"/actions", core.WithAPIPermission("moderation:review", http.HandlerFunc(m.handleAction)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/events", core.WithAPIPermission("server:read", http.HandlerFunc(m.handleEvents)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/reviews", core.WithAPIPermission("server:read", http.HandlerFunc(m.handleReviews)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/reviews", core.WithAPIPermission("moderation:review", http.HandlerFunc(m.handleEraseAllHits)))
	s.RegisterAPIHandler("POST "+apiPrefix+"/reviews/{hit_id}", core.WithAPIPermission("moderation:review", http.HandlerFunc(m.handleReviewUpdate)))
	s.RegisterAPIHandler("DELETE "+apiPrefix+"/reviews/{hit_id}", core.WithAPIPermission("moderation:review", http.HandlerFunc(m.handleHitDelete)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/export", core.WithAPIPermission("moderation:review", http.HandlerFunc(m.handleExport)))
	s.RegisterAPIHandler("GET "+apiPrefix+"/status", core.WithAPIPermission("server:read", http.HandlerFunc(m.handleStatus)))
	slog.Info("enabled", "module", "moderation", "pattern", cfg.StreamPattern,
		"rules", len(cfg.Rules), "cooldown", cfg.Cooldown,
		"persist", m.persistCfg.Enabled, "backend", m.persistStatus().Backend, "restored", m.restored)
	return nil
}

// Hooks returns the async analysis-result hook.
func (m *Module) Hooks() []core.HookRegistration {
	return []core.HookRegistration{
		{
			Event:    core.EventAnalysisResult,
			Mode:     core.HookAsync,
			Priority: 60,
			Consumer: hookConsumer,
			Handler:  m.onAnalysisResult,
		},
	}
}

// PrepareReload validates and constructs the candidate policy before any
// module is mutated. The commit is an atomic pointer swap.
func (m *Module) PrepareReload(s *core.Server) (func(), error) {
	cfg := s.Config().Moderation
	return func() { m.cfg.Store(&cfg) }, nil
}

// OnReload applies policy changes to future analysis results.
func (m *Module) OnReload(s *core.Server) error {
	commit, err := m.PrepareReload(s)
	if err != nil {
		return err
	}
	commit()
	return nil
}

// Close stops accepting new hits and releases durable storage. In-flight
// async hooks finish on their own.
func (m *Module) Close() error {
	m.mu.Lock()
	m.closing = true
	m.mu.Unlock()
	if m.sweepCancel != nil {
		m.sweepCancel()
		<-m.sweepDone
		m.sweepCancel = nil
		m.sweepDone = nil
	}
	if m.docs != nil {
		return m.docs.Close()
	}
	return nil
}

func (m *Module) onAnalysisResult(ctx *core.EventContext) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled || !matchStreamPattern(cfg.StreamPattern, ctx.StreamKey) {
		return nil
	}
	events, ok := ctx.Extra[analysisEventsExtra].([]core.AnalysisEvent)
	if !ok || len(events) == 0 {
		return nil
	}
	policy, ok := policyFor(cfg, ctx.StreamKey)
	if !ok {
		return nil
	}
	for _, event := range events {
		rule, ok := matchRule(policy.Rules, event)
		if !ok {
			continue
		}
		m.handleHit(policy, ctx, event, rule)
	}
	return nil
}

// policyFor returns the first per-room policy whose glob matches the stream,
// falling back to the top-level rules. ok is false when no policy applies.
func policyFor(cfg *config.ModerationConfig, streamKey string) (config.ModerationPolicy, bool) {
	for _, policy := range cfg.Policies {
		if matchStreamPattern(policy.StreamPattern, streamKey) {
			if strings.TrimSpace(policy.SlateStream) == "" {
				policy.SlateStream = cfg.SlateStream
			}
			if policy.SlateDuration <= 0 {
				policy.SlateDuration = cfg.SlateDuration
			}
			return policy, true
		}
	}
	if len(cfg.Rules) == 0 {
		return config.ModerationPolicy{}, false
	}
	return config.ModerationPolicy{
		StreamPattern: cfg.StreamPattern,
		Cooldown:      cfg.Cooldown,
		Rules:         cfg.Rules,
		SlateStream:   cfg.SlateStream,
		SlateDuration: cfg.SlateDuration,
	}, true
}

// handleHit records one rule match, optionally disconnecting the publisher
// that produced the matching window, and emits the moderation event.
func (m *Module) handleHit(policy config.ModerationPolicy, ctx *core.EventContext, event core.AnalysisEvent, rule config.ModerationRule) {
	now := time.Now().UTC()
	cooldownKey := strings.ToLower(ctx.StreamKey) + "\x00" + strings.ToLower(rule.Type) + "\x00" + strings.ToLower(rule.Label)

	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return
	}
	if policy.Cooldown > 0 {
		if last, ok := m.cooldowns[cooldownKey]; ok && now.Sub(last) < policy.Cooldown {
			m.mu.Unlock()
			m.suppressed.Add(1)
			return
		}
	}
	m.cooldowns[cooldownKey] = now
	if len(m.cooldowns) > maxCooldownEntries {
		for key, at := range m.cooldowns {
			if now.Sub(at) >= policy.Cooldown {
				delete(m.cooldowns, key)
			}
		}
	}
	m.mu.Unlock()

	action := rule.Action
	if action == "" {
		action = "event"
	}
	outcome := actionOutcome{action: action}
	switch action {
	case "kick":
		outcome.kicked = m.kick(ctx)
	case "mute", "cut":
		outcome.applied, outcome.windowStartMS, outcome.windowEndMS = m.applyOutputDirective(ctx, event, rule, action)
		if outcome.applied {
			if action == "mute" {
				m.mutes.Add(1)
			} else {
				m.cuts.Add(1)
			}
		}
	case "slate":
		outcome.applied, outcome.slateStream = m.slate(ctx, policy)
		if outcome.applied {
			m.slates.Add(1)
		}
	}

	hit := m.recordHit(Hit{
		Time:          now,
		StreamKey:     ctx.StreamKey,
		PublisherID:   ctx.PublisherID,
		Rule:          rule.Type,
		Label:         rule.Label,
		EventType:     event.Type,
		Confidence:    event.Confidence,
		Text:          m.redactText(truncateText(event.Text, maxHitText)),
		Action:        action,
		Kicked:        outcome.kicked,
		Applied:       outcome.applied,
		WindowStartMS: outcome.windowStartMS,
		WindowEndMS:   outcome.windowEndMS,
		SlateStream:   outcome.slateStream,
		Policy:        policy.StreamPattern,
	})
	m.hitsTotal.Add(1)
	if outcome.kicked {
		m.kicks.Add(1)
	}

	slog.Warn("moderation hit", "module", "moderation",
		"hit_id", hit.ID, "stream", hit.StreamKey, "rule", hit.Rule,
		"event_type", hit.EventType, "action", hit.Action, "kicked", hit.Kicked,
		"applied", hit.Applied, "slate_stream", hit.SlateStream)

	extra := map[string]any{
		"hit_id":     hit.ID,
		"rule":       hit.Rule,
		"label":      hit.Label,
		"event_type": hit.EventType,
		"confidence": hit.Confidence,
		"text":       hit.Text,
		"action":     hit.Action,
		"kicked":     hit.Kicked,
		"applied":    hit.Applied,
	}
	if hit.WindowEndMS > hit.WindowStartMS {
		extra["window_start_ms"] = hit.WindowStartMS
		extra["window_end_ms"] = hit.WindowEndMS
	}
	if hit.SlateStream != "" {
		extra["slate_stream"] = hit.SlateStream
	}
	if err := m.server.GetEventBus().EmitAsync(core.EventModeration, &core.EventContext{
		StreamKey:           ctx.StreamKey,
		PublisherID:         ctx.PublisherID,
		PublisherGeneration: ctx.PublisherGeneration,
		Protocol:            "moderation",
		Extra:               extra,
	}); err != nil {
		m.setLastError("emit moderation hit: " + err.Error())
		slog.Warn("moderation event admission failed", "module", "moderation", "hit_id", hit.ID, "error", err)
	}
}

// kick disconnects the publisher identified by the analysis event. It never
// kicks a replacement publisher or a newer generation.
func (m *Module) kick(ctx *core.EventContext) bool {
	stream, ok := m.server.StreamHub().Find(ctx.StreamKey)
	if !ok || stream.State() == core.StreamStateDestroying {
		return false
	}
	pub := stream.Publisher()
	if pub == nil {
		return false
	}
	if ctx.PublisherID != "" && pub.ID() != ctx.PublisherID {
		return false
	}
	startup := stream.StartupSnapshot()
	if ctx.PublisherGeneration != 0 && startup.Generation != ctx.PublisherGeneration {
		return false
	}

	pub.Close()
	stream.RemovePublisherIf(pub)
	if err := m.server.GetEventBus().Emit(core.EventPublishStop, &core.EventContext{
		StreamKey:           ctx.StreamKey,
		StreamInstanceID:    startup.StreamInstanceID,
		PublisherGeneration: startup.Generation,
		PublisherID:         pub.ID(),
		Protocol:            "moderation",
	}); err != nil {
		slog.Error("publisher terminal lifecycle admission failed", "module", "moderation",
			"stream", ctx.StreamKey, "error", err)
	}
	return true
}

func (m *Module) status() Status {
	cfg := m.cfg.Load()
	st := Status{}
	if cfg != nil {
		st.Enabled = cfg.Enabled
		st.StreamPattern = cfg.StreamPattern
		st.Rules = len(cfg.Rules)
		st.Policies = len(cfg.Policies)
	}
	st.Hits = m.hitsTotal.Load()
	st.Kicks = m.kicks.Load()
	st.Mutes = m.mutes.Load()
	st.Cuts = m.cuts.Load()
	st.Slates = m.slates.Load()
	st.Suppressed = m.suppressed.Load()
	st.Redacted = m.redacted.Load()
	if m.hits != nil {
		st.Retained = m.hits.len()
		st.Open, st.Reviewed = m.hits.stats()
	}
	if value, ok := m.lastError.Load().(string); ok {
		st.LastError = value
	}
	st.Persist = m.persistStatus()
	return st
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(m.status())
}

func (m *Module) handleEvents(w http.ResponseWriter, r *http.Request) {
	hits, ok := m.listHits(w, r, "all")
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(hits)
}

// handleReviews returns the review queue, defaulting to open hits.
func (m *Module) handleReviews(w http.ResponseWriter, r *http.Request) {
	hits, ok := m.listHits(w, r, statusOpen)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(hits)
}

func (m *Module) listHits(w http.ResponseWriter, r *http.Request, defaultStatus string) ([]core.ModerationHit, bool) {
	query := r.URL.Query()
	status := strings.ToLower(strings.TrimSpace(query.Get("status")))
	if status == "" {
		status = defaultStatus
	}
	limit := defaultEventsLimit
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			http.Error(w, "limit must be a positive integer", http.StatusBadRequest)
			return nil, false
		}
		limit = parsed
	}
	hits, err := m.ModerationReviews(core.ModerationReviewFilter{
		Status:    status,
		StreamKey: strings.TrimSpace(query.Get("stream_key")),
		Limit:     limit,
	})
	if err != nil {
		http.Error(w, err.Error(), moderationHTTPStatus(err))
		return nil, false
	}
	return hits, true
}

// handleReviewUpdate moves one hit through the review queue. The reviewer is
// the authenticated management principal; the management middleware also
// writes an audit entry for the mutation.
func (m *Module) handleReviewUpdate(w http.ResponseWriter, r *http.Request) {
	hitID := strings.TrimSpace(r.PathValue("hit_id"))
	if hitID == "" {
		http.Error(w, errHitIDRequired.Error(), http.StatusBadRequest)
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReviewRequestBytes))
	decoder.DisallowUnknownFields()
	var request struct {
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "invalid review request body", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		http.Error(w, "invalid review request body", http.StatusBadRequest)
		return
	}
	reviewer := "api"
	if principal, ok := core.PrincipalFrom(r.Context()); ok && principal.Name != "" {
		reviewer = principal.Name
	}
	hit, err := m.ReviewModerationHit(hitID, request.Status, request.Note, reviewer)
	if err != nil {
		writeModerationError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(hit)
}

// redactText applies the privacy module's PII patterns when it is loaded.
func (m *Module) redactText(text string) string {
	if m.server == nil {
		return text
	}
	module := m.server.ModuleByName("privacy")
	if module == nil {
		return text
	}
	redactor, _ := module.(core.TextRedactor)
	if redactor == nil {
		return text
	}
	cleaned, count := redactor.Redact(text)
	if count > 0 {
		m.redacted.Add(uint64(count))
	}
	return cleaned
}

func (m *Module) setLastError(message string) {
	m.lastError.Store(truncateText(message, 512))
}

// matchStreamPattern reports whether a stream key matches the configured
// glob pattern.
func matchStreamPattern(pattern, streamKey string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return true
	}
	matched, err := path.Match(pattern, streamKey)
	return err == nil && matched
}

// matchRule returns the first rule matching an analysis event.
func matchRule(rules []config.ModerationRule, event core.AnalysisEvent) (config.ModerationRule, bool) {
	for _, rule := range rules {
		if !strings.EqualFold(strings.TrimSpace(rule.Type), event.Type) {
			continue
		}
		if rule.Label != "" && !hasLabel(event.Labels, rule.Label) {
			continue
		}
		if rule.MinScore > 0 && event.Confidence < rule.MinScore {
			continue
		}
		return rule, true
	}
	return config.ModerationRule{}, false
}

func hasLabel(labels []string, want string) bool {
	for _, label := range labels {
		if strings.EqualFold(label, want) {
			return true
		}
	}
	return false
}

func truncateText(text string, limit int) string {
	if limit <= 0 || len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && (text[cut]&0xC0) == 0x80 {
		cut--
	}
	return text[:cut]
}

var (
	_ core.Reloadable     = (*Module)(nil)
	_ core.ReloadPreparer = (*Module)(nil)
)
