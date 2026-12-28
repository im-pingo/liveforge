package core

import "context"

// VoiceBroadcastRequest asks a voice-broadcast capable module to play text or
// audio through a device speaker. Target resolution order is ChannelID,
// StreamKey, then DeviceID: ChannelID addresses one camera channel, StreamKey
// resolves the channel suffix of a published stream, and DeviceID addresses the
// whole device (for example a single-channel intercom speaker).
type VoiceBroadcastRequest struct {
	ChannelID   string `json:"channel_id,omitempty"`
	StreamKey   string `json:"stream_key,omitempty"`
	DeviceID    string `json:"device_id,omitempty"`
	Text        string `json:"text,omitempty"`
	Audio       []byte `json:"-"`
	ContentType string `json:"content_type,omitempty"`
}

// VoiceBroadcastResult reports an accepted voice broadcast. Accepted
// broadcasts keep streaming after the call returns; State is "streaming" once
// the device answered the audio dialog.
type VoiceBroadcastResult struct {
	ID         string `json:"id"`
	DeviceID   string `json:"device_id"`
	ChannelID  string `json:"channel_id"`
	Text       string `json:"text,omitempty"`
	Codec      string `json:"codec"`
	AudioBytes int    `json:"audio_bytes"`
	DurationMS int64  `json:"duration_ms"`
	State      string `json:"state"`
}

// VoiceBroadcastService plays text (through an external TTS endpoint) or raw
// WAV/PCM audio on a device speaker without importing the broadcasting module.
type VoiceBroadcastService interface {
	Broadcast(ctx context.Context, req VoiceBroadcastRequest) (VoiceBroadcastResult, error)
}
