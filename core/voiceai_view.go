package core

import (
	"context"
	"time"
)

// VoiceCall is the management view of one active voice AI bridge.
type VoiceCall struct {
	StreamKey   string    `json:"stream_key"`
	CallID      string    `json:"call_id,omitempty"`
	Direction   string    `json:"direction"`
	PublisherID string    `json:"publisher_id,omitempty"`
	State       string    `json:"state"`
	StartedAt   time.Time `json:"started_at"`
	Reconnects  uint64    `json:"reconnects"`
	FramesSent  uint64    `json:"frames_sent"`
}

// VoiceCallController exposes outbound voice calls and hangup to the
// management plane without importing the voiceai module.
type VoiceCallController interface {
	VoiceCalls() []VoiceCall
	DialVoiceCall(ctx context.Context, target, streamKey string) (callID, resolvedStreamKey string, err error)
	HangupVoiceCall(callID string) error
}
