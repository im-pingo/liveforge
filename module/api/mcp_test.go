package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type bearerRoundTripper struct{ token string }

func (b bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(clone)
}

func newMCPTestServer(t *testing.T, cfg *config.Config) (*httptest.Server, *core.Server, *AuditStore) {
	t.Helper()
	if cfg == nil {
		cfg = newTestConfig()
	}
	s := core.NewServer(cfg)
	audit := NewAuditStore(cfg.API.Audit.MaxEntries)
	mux := http.NewServeMux()
	registerRoutes(mux, s, audit)
	ts := httptest.NewServer(buildSecurityHandler(mux, s, audit))
	t.Cleanup(ts.Close)
	return ts, s, audit
}

func acceptMCPElicitation(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "accept"}, nil
}

func connectMCP(t *testing.T, addr, token string) *mcp.ClientSession {
	t.Helper()
	return connectMCPWithOptions(t, addr, token, &mcp.ClientOptions{ElicitationHandler: acceptMCPElicitation})
}

func connectMCPWithOptions(t *testing.T, addr, token string, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "liveforge-test", Version: "test"}, opts)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             addr + mcpPath,
		HTTPClient:           &http.Client{Transport: bearerRoundTripper{token: token}},
		DisableStandaloneSSE: true,
	}
	session, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("connect MCP: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func mcpTestAuthConfig() *config.Config {
	cfg := newTestConfig()
	cfg.API.Auth.Tokens = []config.APIAuthToken{
		{Name: "viewer", Token: "viewer-token", Role: "viewer"},
		{Name: "operator", Token: "operator-token", Role: "operator"},
	}
	return cfg
}

func mcpToolNames(t *testing.T, session *mcp.ClientSession) map[string]bool {
	t.Helper()
	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	names := make(map[string]bool, len(res.Tools))
	for _, tool := range res.Tools {
		names[tool.Name] = true
	}
	return names
}

func TestMCPRequiresAuthentication(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())

	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	req, err := http.NewRequest(http.MethodPost, ts.URL+mcpPath, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without credentials, got %d", resp.StatusCode)
	}
}

// TestMCPStatelessRawToolsList verifies the documented curl sequence without an
// SDK client: initialize, then tools/list, with no session ID.
func TestMCPStatelessRawToolsList(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())

	post := func(body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, ts.URL+mcpPath, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer viewer-token")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(data)
	}

	status, body := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"raw-test","version":"1"}}}`)
	if status != http.StatusOK {
		t.Fatalf("initialize: status %d body %s", status, body)
	}

	status, body = post(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	if status != http.StatusOK {
		t.Fatalf("tools/list: status %d body %s", status, body)
	}
	if !strings.Contains(body, "liveforge_list_streams") {
		t.Fatalf("tools/list response does not advertise liveforge_list_streams: %s", body)
	}
}

func TestMCPViewerSeesOnlyReadTools(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())
	session := connectMCP(t, ts.URL, "viewer-token")

	names := mcpToolNames(t, session)
	for _, want := range []string{"liveforge_list_streams", "liveforge_get_stream", "liveforge_server_info"} {
		if !names[want] {
			t.Errorf("viewer tool set is missing %q", want)
		}
	}
	if names["liveforge_kick_publisher"] {
		t.Error("viewer tool set must not advertise liveforge_kick_publisher")
	}
}

func TestMCPOperatorCanKickPublisherAndAudits(t *testing.T) {
	ts, s, audit := newMCPTestServer(t, mcpTestAuthConfig())

	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "pub-1",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC},
	}); err != nil {
		t.Fatal(err)
	}

	session := connectMCP(t, ts.URL, "operator-token")
	names := mcpToolNames(t, session)
	if !names["liveforge_kick_publisher"] {
		t.Fatal("operator tool set must advertise liveforge_kick_publisher")
	}

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "liveforge_kick_publisher",
		Arguments: map[string]any{"key": "live/test"},
	})
	if err != nil {
		t.Fatalf("call kick: %v", err)
	}
	if res.IsError {
		t.Fatalf("kick returned a tool error: %+v", res.Content)
	}

	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out mcpKickPublisherOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode structured content: %v", err)
	}
	if !out.Kicked || out.Key != "live/test" || out.Publisher != "pub-1" {
		t.Fatalf("unexpected kick output: %+v", out)
	}
	if stream.Publisher() != nil {
		t.Fatal("publisher is still attached after kick")
	}

	var found bool
	for _, entry := range audit.Entries() {
		if entry.Action == mcpPermissionStreamsKick && entry.Result == "success" && entry.Role == "operator" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing successful streams:kick audit entry: %+v", audit.Entries())
	}
}

func TestMCPListStreamsReturnsLiveStream(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())

	stream, err := s.StreamHub().GetOrCreate("live/demo")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "pub-2",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecAAC},
	}); err != nil {
		t.Fatal(err)
	}
	stream.WriteFrame(avframe.NewAVFrame(
		avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0x00, 0x00, 0x00, 0x01},
	))

	session := connectMCP(t, ts.URL, "viewer-token")
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "liveforge_list_streams",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("call list: %v", err)
	}
	if res.IsError {
		t.Fatalf("list returned a tool error: %+v", res.Content)
	}

	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out mcpListStreamsOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode streams: %v", err)
	}
	if out.Total != 1 || len(out.Streams) != 1 {
		t.Fatalf("expected one stream, got total=%d streams=%d", out.Total, len(out.Streams))
	}
	if out.Streams[0].Key != "live/demo" || out.Streams[0].Publisher != "pub-2" {
		t.Fatalf("unexpected stream summary: %+v", out.Streams[0])
	}
}

func TestMCPGetStreamMissingIsToolError(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())
	session := connectMCP(t, ts.URL, "viewer-token")

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "liveforge_get_stream",
		Arguments: map[string]any{"key": "live/missing"},
	})
	if err != nil {
		t.Fatalf("call get: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected a tool error for a missing stream")
	}
}
