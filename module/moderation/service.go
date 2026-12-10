package moderation

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/core"
)

var (
	errReviewQueueStatus = errors.New("status must be open, acknowledged, resolved, or all")
	errReviewStatus      = errors.New("status must be open, acknowledged, or resolved")
	errReviewNote        = errors.New("note must not exceed 512 bytes")
	errReviewLimit       = errors.New("limit must be a positive integer")
	errHitIDRequired     = errors.New("hit id must not be empty")
)

// moderationHTTPStatus maps review errors to management HTTP status codes.
func moderationHTTPStatus(err error) int {
	if errors.Is(err, errHitNotFound) {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}

// ModerationReviews implements core.ModerationQueue: it lists retained hits
// newest-first, defaulting to the open review queue.
func (m *Module) ModerationReviews(filter core.ModerationReviewFilter) ([]core.ModerationHit, error) {
	status := strings.ToLower(strings.TrimSpace(filter.Status))
	if status == "" {
		status = statusOpen
	}
	switch status {
	case "", "all", statusOpen, statusAcknowledged, statusResolved:
	default:
		return nil, errReviewQueueStatus
	}
	limit := filter.Limit
	if limit < 0 {
		return nil, errReviewLimit
	}
	if limit == 0 {
		limit = defaultEventsLimit
	}
	if m.hits == nil {
		return []core.ModerationHit{}, nil
	}
	return m.hits.list(strings.TrimSpace(filter.StreamKey), status, limit), nil
}

// ReviewModerationHit implements core.ModerationQueue: it moves one hit
// through the review queue. Reopening clears the review fields; resolving or
// acknowledging keeps a prior note when the new note is empty.
func (m *Module) ReviewModerationHit(hitID, status, note, reviewer string) (core.ModerationHit, error) {
	hitID = strings.TrimSpace(hitID)
	if hitID == "" {
		return core.ModerationHit{}, errHitIDRequired
	}
	status = strings.ToLower(strings.TrimSpace(status))
	switch status {
	case statusOpen, statusAcknowledged, statusResolved:
	default:
		return core.ModerationHit{}, errReviewStatus
	}
	note = strings.TrimSpace(note)
	if len(note) > maxReviewNoteBytes {
		return core.ModerationHit{}, errReviewNote
	}
	reviewer = strings.TrimSpace(reviewer)
	if reviewer == "" {
		reviewer = "api"
	}
	if m.hits == nil {
		return core.ModerationHit{}, errHitNotFound
	}
	now := time.Now().UTC()
	hit, err := m.hits.update(hitID, func(hit *core.ModerationHit) error {
		hit.Status = status
		if status == statusOpen {
			hit.Reviewer = ""
			hit.Note = ""
			hit.ReviewedAt = nil
			return nil
		}
		hit.Reviewer = reviewer
		hit.ReviewedAt = &now
		if note != "" {
			hit.Note = note
		}
		return nil
	})
	if errors.Is(err, errHitNotFound) {
		return core.ModerationHit{}, errHitNotFound
	}
	return hit, err
}
