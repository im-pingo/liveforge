package moderation

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	minManualActionDurationMS = 100
	maxManualActionDurationMS = 300000
)

var (
	errManualHitRequired       = errors.New("hit_id must not be empty")
	errManualActionInvalid     = errors.New("action must be mute, cut, or slate")
	errManualDurationInvalid   = errors.New("duration_ms must be between 100 and 300000")
	errManualSlateOnly         = errors.New("slate_stream is only valid for the slate action")
	errManualStreamOffline     = errors.New("stream is not publishing")
	errManualSlateUnconfigured = errors.New("slate stream is not configured")
	errManualSlateNotReady     = errors.New("slate stream is not ready")
	errManualActionRejected    = errors.New("moderation action could not be applied")
)

// ManualActionRequest is an operator-triggered action on a retained hit.
// DurationMS and SlateStream override the defaults; zero values select the
// configured rule duration (5s for mute/cut) or the slate duration.
type ManualActionRequest struct {
	HitID       string `json:"hit_id"`
	Action      string `json:"action"`
	DurationMS  int64  `json:"duration_ms,omitempty"`
	SlateStream string `json:"slate_stream,omitempty"`
}

// ManualActionOutcome reports what one manual action actually enforced.
type ManualActionOutcome struct {
	HitID         string `json:"hit_id"`
	StreamKey     string `json:"stream_key"`
	Action        string `json:"action"`
	Applied       bool   `json:"applied"`
	Kicked        bool   `json:"kicked"`
	WindowStartMS int64  `json:"window_start_ms,omitempty"`
	WindowEndMS   int64  `json:"window_end_ms,omitempty"`
	DurationMS    int64  `json:"duration_ms,omitempty"`
	SlateStream   string `json:"slate_stream,omitempty"`
	Manual        bool   `json:"manual"`
	Operator      string `json:"operator,omitempty"`
}

// manualActionHTTPStatus maps manual action errors to management HTTP status
// codes. Conflicts mean the live stream cannot accept the action right now.
func manualActionHTTPStatus(err error) int {
	switch {
	case errors.Is(err, errHitNotFound):
		return http.StatusNotFound
	case errors.Is(err, errManualStreamOffline), errors.Is(err, errManualSlateNotReady), errors.Is(err, errManualActionRejected):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

func writeManualActionError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// handleAction applies an operator-triggered mute, cut, or slate to the live
// stream referenced by a retained moderation hit. The operator is the
// authenticated management principal; the management middleware also writes
// an audit entry for the mutation.
func (m *Module) handleAction(w http.ResponseWriter, r *http.Request) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReviewRequestBytes))
	decoder.DisallowUnknownFields()
	var request ManualActionRequest
	if err := decoder.Decode(&request); err != nil {
		writeManualActionError(w, http.StatusBadRequest, "invalid action request body")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeManualActionError(w, http.StatusBadRequest, "invalid action request body")
		return
	}
	operator := "api"
	if principal, ok := core.PrincipalFrom(r.Context()); ok && principal.Name != "" {
		operator = principal.Name
	}
	outcome, err := m.ManualModerationAction(request, operator)
	if err != nil {
		writeManualActionError(w, manualActionHTTPStatus(err), err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(outcome)
}

// ManualModerationAction applies mute, cut, or slate to the current live
// publisher of the stream referenced by a retained hit. Unlike automatic
// actions that target the analyzed media window, manual mute and cut start at
// the stream's current live DTS (or the analysis window stays untouched) so
// the operator's action takes effect from now on.
func (m *Module) ManualModerationAction(request ManualActionRequest, operator string) (ManualActionOutcome, error) {
	hitID := strings.TrimSpace(request.HitID)
	if hitID == "" {
		return ManualActionOutcome{}, errManualHitRequired
	}
	action := strings.ToLower(strings.TrimSpace(request.Action))
	switch action {
	case "mute", "cut", "slate":
	default:
		return ManualActionOutcome{}, errManualActionInvalid
	}
	if request.DurationMS != 0 && (request.DurationMS < minManualActionDurationMS || request.DurationMS > maxManualActionDurationMS) {
		return ManualActionOutcome{}, errManualDurationInvalid
	}
	slateOverride := strings.TrimSpace(request.SlateStream)
	if slateOverride != "" && action != "slate" {
		return ManualActionOutcome{}, errManualSlateOnly
	}
	if m.hits == nil {
		return ManualActionOutcome{}, errHitNotFound
	}
	hit, err := m.hits.get(hitID)
	if err != nil {
		return ManualActionOutcome{}, err
	}
	if m.server == nil {
		return ManualActionOutcome{}, errManualStreamOffline
	}
	operator = strings.TrimSpace(operator)
	if operator == "" {
		operator = "api"
	}

	outcome := ManualActionOutcome{
		HitID:     hit.ID,
		StreamKey: hit.StreamKey,
		Action:    action,
		Manual:    true,
		Operator:  operator,
	}
	switch action {
	case "mute", "cut":
		start, end, ok := m.applyManualDirective(hit, action, request.DurationMS)
		if !ok {
			return ManualActionOutcome{}, errManualStreamOffline
		}
		outcome.Applied = true
		outcome.WindowStartMS = start
		outcome.WindowEndMS = end
		outcome.DurationMS = end - start
		if action == "mute" {
			m.mutes.Add(1)
		} else {
			m.cuts.Add(1)
		}
	case "slate":
		policy := m.manualPolicy(hit.StreamKey)
		if slateOverride != "" {
			policy.SlateStream = slateOverride
		}
		if request.DurationMS > 0 {
			policy.SlateDuration = time.Duration(request.DurationMS) * time.Millisecond
		}
		if err := m.manualSlate(hit, policy); err != nil {
			return ManualActionOutcome{}, err
		}
		outcome.Applied = true
		outcome.Kicked = true
		outcome.SlateStream = strings.TrimSpace(policy.SlateStream)
		outcome.DurationMS = policy.SlateDuration.Milliseconds()
		if outcome.DurationMS <= 0 {
			outcome.DurationMS = defaultSlateDuration.Milliseconds()
		}
		m.slates.Add(1)
	}

	m.emitManualAction(hit, outcome)
	return outcome, nil
}

// applyManualDirective installs a viewer-only mute or cut directive on the
// current live stream starting at its live DTS. A stream without a live
// publisher cannot be muted or cut.
func (m *Module) applyManualDirective(hit Hit, action string, durationMS int64) (int64, int64, bool) {
	stream, ok := m.server.StreamHub().Find(hit.StreamKey)
	if !ok || stream.State() == core.StreamStateDestroying {
		return 0, 0, false
	}
	if stream.Publisher() == nil {
		return 0, 0, false
	}
	liveDTS := stream.LiveDTS()
	if liveDTS == math.MinInt64 {
		return 0, 0, false
	}
	if durationMS <= 0 {
		durationMS = defaultActionWindow.Milliseconds()
	}
	end := liveDTS + durationMS
	if !stream.AddOutputDirective(action, liveDTS, end) {
		return 0, 0, false
	}
	return liveDTS, end, true
}

// manualPolicy resolves the slate stream and duration for a manual slate,
// falling back to the top-level moderation settings when no rules apply.
func (m *Module) manualPolicy(streamKey string) config.ModerationPolicy {
	cfg := m.cfg.Load()
	if cfg == nil {
		return config.ModerationPolicy{}
	}
	if policy, ok := policyFor(cfg, streamKey); ok {
		return policy
	}
	return config.ModerationPolicy{
		StreamPattern: cfg.StreamPattern,
		SlateStream:   cfg.SlateStream,
		SlateDuration: cfg.SlateDuration,
	}
}

// manualSlate disconnects the current publisher and switches the stream to
// the configured backup source. The kick is pinned to the publisher and
// generation observed when the action started, so a replacement publisher is
// never disconnected by a stale request.
func (m *Module) manualSlate(hit Hit, policy config.ModerationPolicy) error {
	slateKey := strings.TrimSpace(policy.SlateStream)
	if slateKey == "" || slateKey == hit.StreamKey {
		return errManualSlateUnconfigured
	}
	stream, ok := m.server.StreamHub().Find(hit.StreamKey)
	if !ok || stream.State() == core.StreamStateDestroying {
		return errManualStreamOffline
	}
	pub := stream.Publisher()
	if pub == nil {
		return errManualStreamOffline
	}
	source, ok := m.server.StreamHub().Find(slateKey)
	if !ok || source.State() != core.StreamStatePublishing {
		return errManualSlateNotReady
	}
	snapshot := source.ViewerSnapshot()
	if !snapshot.Ready || !source.IsPublisherGeneration(snapshot.Generation) {
		return errManualSlateNotReady
	}
	startup := stream.StartupSnapshot()
	ctx := &core.EventContext{
		StreamKey:           hit.StreamKey,
		PublisherID:         pub.ID(),
		PublisherGeneration: startup.Generation,
		Protocol:            "moderation",
	}
	if applied, _ := m.slate(ctx, policy); !applied {
		return errManualActionRejected
	}
	return nil
}

// emitManualAction publishes the moderation event for an operator action so
// alarms, webhooks, and the unified event timeline see it like rule hits.
func (m *Module) emitManualAction(hit Hit, outcome ManualActionOutcome) {
	extra := map[string]any{
		"hit_id":     hit.ID,
		"rule":       hit.Rule,
		"label":      hit.Label,
		"event_type": hit.EventType,
		"confidence": hit.Confidence,
		"text":       hit.Text,
		"action":     outcome.Action,
		"kicked":     outcome.Kicked,
		"applied":    outcome.Applied,
		"manual":     true,
		"operator":   outcome.Operator,
	}
	if outcome.WindowEndMS > outcome.WindowStartMS {
		extra["window_start_ms"] = outcome.WindowStartMS
		extra["window_end_ms"] = outcome.WindowEndMS
	}
	if outcome.SlateStream != "" {
		extra["slate_stream"] = outcome.SlateStream
	}
	if outcome.DurationMS > 0 {
		extra["duration_ms"] = outcome.DurationMS
	}
	if err := m.server.GetEventBus().EmitAsync(core.EventModeration, &core.EventContext{
		StreamKey:   hit.StreamKey,
		PublisherID: hit.PublisherID,
		Protocol:    "moderation",
		Extra:       extra,
	}); err != nil {
		m.setLastError("emit moderation action: " + err.Error())
		slog.Warn("moderation action event admission failed", "module", "moderation",
			"hit_id", hit.ID, "action", outcome.Action, "error", err)
	}
}
