package api

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func manualMRTCOptions() *mcp.ClientOptions {
	return &mcp.ClientOptions{
		ElicitationHandler: acceptMCPElicitation,
		MultiRoundTrip:     &mcp.MultiRoundTripOptions{Disabled: true},
	}
}

func requireConfirmInput(t *testing.T, res *mcp.CallToolResult) *mcp.ElicitParams {
	t.Helper()
	if res.IsError {
		t.Fatalf("expected an input-required result, got a tool error: %s", toolResultText(res))
	}
	if !res.NeedsInput() {
		t.Fatalf("expected an input-required result, got content=%v", res.Content)
	}
	request, ok := res.InputRequests[mcpConfirmInputID]
	if !ok {
		t.Fatalf("input-required result is missing the %q request: %v", mcpConfirmInputID, res.InputRequests)
	}
	params, ok := request.(*mcp.ElicitParams)
	if !ok {
		t.Fatalf("input request type = %T, want *mcp.ElicitParams", request)
	}
	if params.Mode != "form" || strings.TrimSpace(params.Message) == "" {
		t.Fatalf("unexpected elicitation params: %+v", params)
	}
	if res.RequestState == "" {
		t.Fatal("input-required result is missing request state")
	}
	return params
}

func TestMCPConfirmationStateBindsActionAndTarget(t *testing.T) {
	base := mcpConfirmationState("liveforge_dial_voice_call", "sip:1001@example.com")
	if !strings.HasPrefix(base, "confirm:") {
		t.Fatalf("state = %q, want confirm: prefix", base)
	}
	if again := mcpConfirmationState("liveforge_dial_voice_call", "sip:1001@example.com"); again != base {
		t.Fatalf("state is not deterministic: %q != %q", again, base)
	}
	if other := mcpConfirmationState("liveforge_hangup_voice_call", "sip:1001@example.com"); other == base {
		t.Fatal("state must bind the action")
	}
	if other := mcpConfirmationState("liveforge_dial_voice_call", "sip:1002@example.com"); other == base {
		t.Fatal("state must bind the target")
	}
}

func TestMCPDialVoiceCallRoundTripConfirmation(t *testing.T) {
	ts, s, audit := newMCPTestServer(t, mcpTestAuthConfig())
	_, _, voice := registerMCPViewModules(s)
	session := connectMCPWithOptions(t, ts.URL, "operator-token", manualMRTCOptions())
	args := map[string]any{"target": "sip:1001@example.com", "stream_key": "live/out"}

	first, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "liveforge_dial_voice_call", Arguments: args})
	if err != nil {
		t.Fatalf("first dial call: %v", err)
	}
	params := requireConfirmInput(t, first)
	if !strings.Contains(params.Message, "sip:1001@example.com") {
		t.Fatalf("confirmation message does not name the target: %q", params.Message)
	}
	if len(voice.dialed) != 0 {
		t.Fatalf("the first round must not dial: %v", voice.dialed)
	}
	if mcpAuditHas(audit, mcpPermissionVoiceAICall, "success") || mcpAuditHas(audit, mcpPermissionVoiceAICall, "error") {
		t.Fatal("the first round must not be audited as an executed action")
	}

	accepted, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:           "liveforge_dial_voice_call",
		Arguments:      args,
		InputResponses: mcp.InputResponseMap{mcpConfirmInputID: &mcp.ElicitResult{Action: "accept"}},
		RequestState:   first.RequestState,
	})
	if err != nil {
		t.Fatalf("retry dial call: %v", err)
	}
	if accepted.IsError || accepted.NeedsInput() {
		t.Fatalf("accepted dial failed: needsInput=%v text=%s", accepted.NeedsInput(), toolResultText(accepted))
	}
	out := decodeToolOutput[mcpDialVoiceCallOutput](t, accepted)
	if out.CallID != "call-2" || out.StreamKey != "outbound/abc" {
		t.Fatalf("unexpected dial output: %+v", out)
	}
	if len(voice.dialed) != 1 || voice.dialed[0] != "sip:1001@example.com|live/out" {
		t.Fatalf("dial was not called with the confirmed arguments: %v", voice.dialed)
	}
	if !mcpAuditHas(audit, mcpPermissionVoiceAICall, "success") {
		t.Fatal("accepted dial was not audited")
	}

	// A declined confirmation keeps the call from happening.
	declineArgs := map[string]any{"target": "sip:1002@example.com"}
	first, err = session.CallTool(context.Background(), &mcp.CallToolParams{Name: "liveforge_dial_voice_call", Arguments: declineArgs})
	if err != nil {
		t.Fatalf("first declined dial call: %v", err)
	}
	requireConfirmInput(t, first)
	declined, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:           "liveforge_dial_voice_call",
		Arguments:      declineArgs,
		InputResponses: mcp.InputResponseMap{mcpConfirmInputID: &mcp.ElicitResult{Action: "decline"}},
		RequestState:   first.RequestState,
	})
	if err != nil {
		t.Fatalf("declined retry: %v", err)
	}
	if !declined.IsError || !strings.Contains(toolResultText(declined), errMCPConfirmationDeclined.Error()) {
		t.Fatalf("declined dial result = error:%v text:%q", declined.IsError, toolResultText(declined))
	}
	if len(voice.dialed) != 1 {
		t.Fatalf("declined confirmation reached the voice controller: %v", voice.dialed)
	}
}

func TestMCPConfirmationRejectsTamperingAndMissingResponse(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
	_, _, voice := registerMCPViewModules(s)
	session := connectMCPWithOptions(t, ts.URL, "operator-token", manualMRTCOptions())

	first, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "liveforge_dial_voice_call",
		Arguments: map[string]any{"target": "sip:1001@example.com"},
	})
	if err != nil {
		t.Fatalf("first dial call: %v", err)
	}
	requireConfirmInput(t, first)
	accept := mcp.InputResponseMap{mcpConfirmInputID: &mcp.ElicitResult{Action: "accept"}}

	// The confirmation is bound to the original arguments: replaying the state
	// for a different target is refused.
	tamperedArgs, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:           "liveforge_dial_voice_call",
		Arguments:      map[string]any{"target": "sip:2002@example.com"},
		InputResponses: accept,
		RequestState:   first.RequestState,
	})
	if err != nil {
		t.Fatalf("tampered arguments retry: %v", err)
	}
	if !tamperedArgs.IsError || !strings.Contains(toolResultText(tamperedArgs), errMCPConfirmationInvalid.Error()) {
		t.Fatalf("tampered arguments result = error:%v text:%q", tamperedArgs.IsError, toolResultText(tamperedArgs))
	}

	// A forged request state is refused.
	tamperedState, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:           "liveforge_dial_voice_call",
		Arguments:      map[string]any{"target": "sip:1001@example.com"},
		InputResponses: accept,
		RequestState:   "confirm:00000000000000000000000000000000",
	})
	if err != nil {
		t.Fatalf("tampered state retry: %v", err)
	}
	if !tamperedState.IsError || !strings.Contains(toolResultText(tamperedState), errMCPConfirmationInvalid.Error()) {
		t.Fatalf("tampered state result = error:%v text:%q", tamperedState.IsError, toolResultText(tamperedState))
	}

	// State without a response is treated as declined.
	missing, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:         "liveforge_dial_voice_call",
		Arguments:    map[string]any{"target": "sip:1001@example.com"},
		RequestState: first.RequestState,
	})
	if err != nil {
		t.Fatalf("missing response retry: %v", err)
	}
	if !missing.IsError || !strings.Contains(toolResultText(missing), errMCPConfirmationDeclined.Error()) {
		t.Fatalf("missing response result = error:%v text:%q", missing.IsError, toolResultText(missing))
	}
	if len(voice.dialed) != 0 {
		t.Fatalf("rejected confirmations reached the voice controller: %v", voice.dialed)
	}
}

func TestMCPKickPublisherRoundTripConfirmation(t *testing.T) {
	ts, s, audit := newMCPTestServer(t, mcpTestAuthConfig())
	stream, err := s.StreamHub().GetOrCreate("live/kick")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "pub-9",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC},
	}); err != nil {
		t.Fatal(err)
	}
	session := connectMCPWithOptions(t, ts.URL, "operator-token", manualMRTCOptions())

	first, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "liveforge_kick_publisher",
		Arguments: map[string]any{"key": "live/kick"},
	})
	if err != nil {
		t.Fatalf("first kick call: %v", err)
	}
	params := requireConfirmInput(t, first)
	if !strings.Contains(params.Message, "live/kick") {
		t.Fatalf("confirmation message does not name the stream: %q", params.Message)
	}
	if stream.Publisher() == nil {
		t.Fatal("publisher was disconnected before confirmation")
	}
	if mcpAuditHas(audit, mcpPermissionStreamsKick, "success") {
		t.Fatal("unconfirmed kick must not be audited as executed")
	}

	accepted, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:           "liveforge_kick_publisher",
		Arguments:      map[string]any{"key": "live/kick"},
		InputResponses: mcp.InputResponseMap{mcpConfirmInputID: &mcp.ElicitResult{Action: "accept"}},
		RequestState:   first.RequestState,
	})
	if err != nil {
		t.Fatalf("accepted kick call: %v", err)
	}
	if accepted.IsError || accepted.NeedsInput() {
		t.Fatalf("accepted kick failed: %s", toolResultText(accepted))
	}
	out := decodeToolOutput[mcpKickPublisherOutput](t, accepted)
	if !out.Kicked || out.Publisher != "pub-9" {
		t.Fatalf("unexpected kick output: %+v", out)
	}
	if stream.Publisher() != nil {
		t.Fatal("publisher is still attached after a confirmed kick")
	}
	if !mcpAuditHas(audit, mcpPermissionStreamsKick, "success") {
		t.Fatal("confirmed kick was not audited")
	}
}
