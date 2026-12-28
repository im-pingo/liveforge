package core

import (
	"context"
	"time"
)

// AnalyzeSession is the management view of one analysis session.
type AnalyzeSession struct {
	ID                  string     `json:"id"`
	StreamKey           string     `json:"stream_key"`
	Backend             string     `json:"backend"`
	Trigger             string     `json:"trigger,omitempty"`
	Mode                string     `json:"mode"`
	Manual              bool       `json:"manual"`
	State               string     `json:"state"`
	Sampling            string     `json:"sampling"`
	Format              string     `json:"format"`
	AudioFormat         string     `json:"audio_format"`
	VAD                 bool       `json:"vad"`
	PublisherID         string     `json:"publisher_id,omitempty"`
	StreamInstanceID    uint64     `json:"stream_instance_id"`
	PublisherGeneration uint64     `json:"publisher_generation"`
	StartedAt           time.Time  `json:"started_at"`
	ExpiresAt           *time.Time `json:"expires_at,omitempty"`
	WindowsSent         uint64     `json:"windows_sent"`
	WindowsDropped      uint64     `json:"windows_dropped"`
	WindowsSkipped      uint64     `json:"windows_skipped"`
	EventsReceived      uint64     `json:"events_received"`
	MediaBytes          uint64     `json:"media_bytes"`
	DecodeErrors        uint64     `json:"decode_errors"`
	LastError           string     `json:"last_error,omitempty"`
}

// AnalyzeSessionRequest starts a manual analysis session. Backend, interval,
// track, sampling, format, audio format, VAD, and duration overrides are
// optional; zero and nil values use the resolved backend policy.
type AnalyzeSessionRequest struct {
	StreamKey   string
	Backend     string
	IntervalMS  int64
	Video       *bool
	Audio       *bool
	Sampling    string
	Format      string
	AudioFormat string
	VAD         *bool
	DurationMS  int64
}

// AnalyzeSessionController exposes analysis sessions to the management plane
// without importing the analyze module.
type AnalyzeSessionController interface {
	AnalyzeSessions() []AnalyzeSession
	StartAnalyzeSession(ctx context.Context, req AnalyzeSessionRequest) (AnalyzeSession, error)
	StopAnalyzeSession(sessionID string) error
}
