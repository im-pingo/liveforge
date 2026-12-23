package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/core"
)

func TestSupportedMCPSubscriptionURI(t *testing.T) {
	cases := []struct {
		uri  string
		want bool
	}{
		{uri: mcpResourceStreams, want: true},
		{uri: mcpResourceCaptures, want: true},
		{uri: mcpResourceStreamsPrefix + "live/demo", want: true},
		{uri: mcpResourceTranscriptsPrefix + "live/demo", want: true},
		{uri: mcpResourceCapturesPrefix + "cap_1", want: true},
		{uri: mcpResourceStreamsPrefix, want: false},
		{uri: mcpResourceTranscriptsPrefix, want: false},
		{uri: mcpResourceCapturesPrefix, want: false},
		{uri: "liveforge://other", want: false},
		{uri: "", want: false},
	}
	for _, tc := range cases {
		if got := supportedMCPSubscriptionURI(tc.uri); got != tc.want {
			t.Errorf("supportedMCPSubscriptionURI(%q) = %v, want %v", tc.uri, got, tc.want)
		}
	}
}

func connectMCPSubscriber(t *testing.T, ts *httptest.Server, token string) (*mcp.ClientSession, <-chan string) {
	t.Helper()
	updates := make(chan string, 64)
	opts := &mcp.ClientOptions{
		ElicitationHandler: acceptMCPElicitation,
		ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			if req == nil || req.Params == nil {
				return
			}
			select {
			case updates <- req.Params.URI:
			default:
			}
		},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "liveforge-sub-test", Version: "test"}, opts)
	transport := &mcp.StreamableClientTransport{
		Endpoint:   ts.URL + mcpPath,
		HTTPClient: &http.Client{Transport: bearerRoundTripper{token: token}},
	}
	session, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("connect MCP: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, updates
}

// cleanupMCPSubscriptions unblocks the stateless subscriptions/listen handler.
// The handler blocks on its request context and only unwinds when the next SSE
// write fails, so after dropping the connection we drive updates until it
// exits; otherwise httptest.Server.Close would wait on it.
func cleanupMCPSubscriptions(t *testing.T, ts *httptest.Server, session *mcp.ClientSession, drive func()) {
	t.Helper()
	t.Cleanup(func() {
		_ = session.Close()
		ts.CloseClientConnections()
		for i := 0; i < 20; i++ {
			drive()
			time.Sleep(10 * time.Millisecond)
		}
	})
}

func drainMCPUpdates(updates <-chan string) {
	for {
		select {
		case <-updates:
		default:
			return
		}
	}
}

// waitForMCPUpdates repeatedly drives change events until every wanted URI has
// produced a notifications/resources/updated.
func waitForMCPUpdates(t *testing.T, updates <-chan string, drive func(), want ...string) {
	t.Helper()
	remaining := make(map[string]bool, len(want))
	for _, uri := range want {
		remaining[uri] = true
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for len(remaining) > 0 {
		drive()
		select {
		case uri := <-updates:
			delete(remaining, uri)
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("timed out waiting for MCP resource updates %v, still waiting for %v", want, remaining)
		}
	}
}

// assertNoMCPUpdateFor drives change events for a short window and fails if
// the forbidden URI is notified. Updates for other subscribed URIs are
// ignored.
func assertNoMCPUpdateFor(t *testing.T, updates <-chan string, drive func(), forbidden string) {
	t.Helper()
	deadline := time.NewTimer(150 * time.Millisecond)
	defer deadline.Stop()
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		drive()
		select {
		case uri := <-updates:
			if uri == forbidden {
				t.Fatalf("received unexpected MCP resource update %q", uri)
			}
		case <-ticker.C:
		case <-deadline.C:
			return
		}
	}
}

func TestMCPStreamSubscriptionReceivesUpdates(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
	stream, err := s.StreamHub().GetOrCreate("live/watch")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{id: "pub-1"}); err != nil {
		t.Fatal(err)
	}

	session, updates := connectMCPSubscriber(t, ts, "viewer-token")
	driveWatch := func() {
		_ = s.GetEventBus().Emit(core.EventStreamCreate, &core.EventContext{StreamKey: "live/watch"})
	}
	cleanupMCPSubscriptions(t, ts, session, driveWatch)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := session.Subscribe(ctx, &mcp.SubscribeParams{URI: mcpResourceStreams}); err != nil {
		t.Fatalf("subscribe streams: %v", err)
	}
	waitForMCPUpdates(t, updates, driveWatch, mcpResourceStreams)

	// A fresh session reads the list once; the read is cached until an
	// update notification invalidates it.
	var before mcpListStreamsOutput
	if err := json.Unmarshal([]byte(readMCPResourceText(t, session, mcpResourceStreams)), &before); err != nil {
		t.Fatalf("decode streams resource: %v", err)
	}
	if before.Total != 1 {
		t.Fatalf("expected 1 stream before change, got %d", before.Total)
	}

	if _, err := s.StreamHub().GetOrCreate("live/second"); err != nil {
		t.Fatal(err)
	}
	driveSecond := func() {
		_ = s.GetEventBus().Emit(core.EventStreamCreate, &core.EventContext{StreamKey: "live/second"})
	}
	waitForMCPUpdates(t, updates, driveSecond, mcpResourceStreams)

	var after mcpListStreamsOutput
	if err := json.Unmarshal([]byte(readMCPResourceText(t, session, mcpResourceStreams)), &after); err != nil {
		t.Fatalf("decode streams resource after update: %v", err)
	}
	if after.Total != 2 {
		t.Fatalf("expected 2 streams after update notification, got %d", after.Total)
	}

	// The detail template is subscribable per stream key and only fires for
	// that key.
	detailURI := mcpResourceStreamsPrefix + "live/watch"
	if err := session.Subscribe(ctx, &mcp.SubscribeParams{URI: detailURI}); err != nil {
		t.Fatalf("subscribe stream detail: %v", err)
	}
	drainMCPUpdates(updates)
	waitForMCPUpdates(t, updates, driveWatch, detailURI)

	drainMCPUpdates(updates)
	assertNoMCPUpdateFor(t, updates, func() {
		_ = s.GetEventBus().Emit(core.EventStreamCreate, &core.EventContext{StreamKey: "live/other"})
	}, mcpResourceStreamsPrefix+"live/other")
}

func TestMCPTranscriptAndCaptureSubscriptions(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
	session, updates := connectMCPSubscriber(t, ts, "viewer-token")

	transcriptURI := mcpResourceTranscriptsPrefix + "live/watch"
	captureURI := mcpResourceCapturesPrefix + "cap_42"
	driveTranscript := func() {
		_ = s.GetEventBus().Emit(core.EventTranscript, &core.EventContext{StreamKey: "live/watch"})
	}
	driveCapture := func() {
		_ = s.GetEventBus().Emit(core.EventCapture, &core.EventContext{
			StreamKey: "live/watch",
			Extra:     map[string]any{"capture_id": "cap_42"},
		})
	}
	drive := func() {
		driveTranscript()
		driveCapture()
	}
	cleanupMCPSubscriptions(t, ts, session, drive)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	for _, uri := range []string{transcriptURI, mcpResourceCaptures, captureURI} {
		if err := session.Subscribe(ctx, &mcp.SubscribeParams{URI: uri}); err != nil {
			t.Fatalf("subscribe %s: %v", uri, err)
		}
	}
	waitForMCPUpdates(t, updates, drive, transcriptURI, mcpResourceCaptures, captureURI)

	// Transcript events for a different key do not reach this subscription.
	drainMCPUpdates(updates)
	assertNoMCPUpdateFor(t, updates, func() {
		_ = s.GetEventBus().Emit(core.EventTranscript, &core.EventContext{StreamKey: "live/other"})
	}, mcpResourceTranscriptsPrefix+"live/other")
}
