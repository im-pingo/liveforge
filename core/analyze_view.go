package core

import (
	"context"
	"time"
)

// AnalyzeSession is the management view of one analysis session.
type AnalyzeSession struct {
	ID                  string    `json:"id"`
	StreamKey           string    `json:"stream_key"`
	Mode                string    `json:"mode"`
	Manual              bool      `json:"manual"`
	State               string    `json:"state"`
	PublisherID         string    `json:"publisher_id,omitempty"`
	StreamInstanceID    uint64    `json:"stream_instance_id"`
	PublisherGeneration uint64    `json:"publisher_generation"`
	StartedAt           time.Time `json:"started_at"`
	WindowsSent         uint64    `json:"windows_sent"`
	WindowsDropped      uint64    `json:"windows_dropped"`
	EventsReceived      uint64    `json:"events_received"`
	MediaBytes          uint64    `json:"media_bytes"`
	LastError           string    `json:"last_error,omitempty"`
}

// AnalyzeSessionRequest starts a manual analysis session. Interval, video, and
// audio overrides are optional; zero and nil values use the module policy.
type AnalyzeSessionRequest struct {
	StreamKey  string
	IntervalMS int64
	Video      *bool
	Audio      *bool
}

// AnalyzeSessionController exposes analysis sessions to the management plane
// without importing the analyze module.
type AnalyzeSessionController interface {
	AnalyzeSessions() []AnalyzeSession
	StartAnalyzeSession(ctx context.Context, req AnalyzeSessionRequest) (AnalyzeSession, error)
	StopAnalyzeSession(sessionID string) error
}
