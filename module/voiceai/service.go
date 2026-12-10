package voiceai

import (
	"context"

	"github.com/im-pingo/liveforge/core"
)

// VoiceCalls implements core.VoiceCallController: it lists active bridges.
func (m *Module) VoiceCalls() []core.VoiceCall {
	calls := m.calls()
	out := make([]core.VoiceCall, 0, len(calls))
	for _, call := range calls {
		out = append(out, core.VoiceCall{
			StreamKey:   call.StreamKey,
			CallID:      call.CallID,
			Direction:   call.Direction,
			PublisherID: call.PublisherID,
			State:       call.State,
			StartedAt:   call.StartedAt,
			Reconnects:  call.Reconnects,
			FramesSent:  call.FramesSent,
		})
	}
	return out
}

// DialVoiceCall implements core.VoiceCallController by starting an outbound
// SIP call and attaching a voice bridge to it.
func (m *Module) DialVoiceCall(ctx context.Context, target, streamKey string) (string, string, error) {
	return m.dialOutbound(ctx, target, streamKey)
}

// HangupVoiceCall implements core.VoiceCallController.
func (m *Module) HangupVoiceCall(callID string) error {
	return m.hangupCall(callID)
}
