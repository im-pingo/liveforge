package core

import "time"

// ModerationHit is one retained moderation match and its review state.
type ModerationHit struct {
	ID            string     `json:"id"`
	Time          time.Time  `json:"time"`
	StreamKey     string     `json:"stream_key"`
	PublisherID   string     `json:"publisher_id,omitempty"`
	Rule          string     `json:"rule"`
	Label         string     `json:"label,omitempty"`
	EventType     string     `json:"event_type,omitempty"`
	Confidence    float64    `json:"confidence,omitempty"`
	Text          string     `json:"text,omitempty"`
	Action        string     `json:"action"`
	Kicked        bool       `json:"kicked"`
	Applied       bool       `json:"applied,omitempty"`
	WindowStartMS int64      `json:"window_start_ms,omitempty"`
	WindowEndMS   int64      `json:"window_end_ms,omitempty"`
	SlateStream   string     `json:"slate_stream,omitempty"`
	Policy        string     `json:"policy,omitempty"`
	Status        string     `json:"status"`
	Reviewer      string     `json:"reviewer,omitempty"`
	Note          string     `json:"note,omitempty"`
	ReviewedAt    *time.Time `json:"reviewed_at,omitempty"`
}

// ModerationReviewFilter selects retained moderation hits. Status values are
// open, acknowledged, resolved, or all; an empty status defaults to open.
type ModerationReviewFilter struct {
	Status    string
	StreamKey string
	Limit     int
}

// ModerationQueue exposes the moderation review queue to the management plane
// without importing the moderation module.
type ModerationQueue interface {
	ModerationReviews(filter ModerationReviewFilter) ([]ModerationHit, error)
	ReviewModerationHit(hitID, status, note, reviewer string) (ModerationHit, error)
}
