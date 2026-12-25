package api

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func listMCPResourceURIs(t *testing.T, session *mcp.ClientSession) map[string]*mcp.Resource {
	t.Helper()
	res, err := session.ListResources(context.Background(), nil)
	if err != nil {
		t.Fatalf("list resources: %v", err)
	}
	out := make(map[string]*mcp.Resource, len(res.Resources))
	for _, r := range res.Resources {
		out[r.URI] = r
	}
	return out
}

func listMCPResourceTemplateURIs(t *testing.T, session *mcp.ClientSession) map[string]*mcp.ResourceTemplate {
	t.Helper()
	res, err := session.ListResourceTemplates(context.Background(), nil)
	if err != nil {
		t.Fatalf("list resource templates: %v", err)
	}
	out := make(map[string]*mcp.ResourceTemplate, len(res.ResourceTemplates))
	for _, tmpl := range res.ResourceTemplates {
		out[tmpl.URITemplate] = tmpl
	}
	return out
}

func readMCPResourceText(t *testing.T, session *mcp.ClientSession, uri string) string {
	t.Helper()
	res, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatalf("read resource %s: %v", uri, err)
	}
	if len(res.Contents) != 1 {
		t.Fatalf("read resource %s: expected 1 content item, got %d", uri, len(res.Contents))
	}
	content := res.Contents[0]
	if content.URI != uri {
		t.Fatalf("read resource %s: content URI %q", uri, content.URI)
	}
	if content.MIMEType != mcpResourceMIMETypeJSON {
		t.Fatalf("read resource %s: MIME type %q", uri, content.MIMEType)
	}
	if content.Text == "" {
		t.Fatalf("read resource %s: empty text content", uri)
	}
	return content.Text
}

func TestMCPResourceListWithoutOptionalModules(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())
	session := connectMCP(t, ts.URL, "viewer-token")

	resources := listMCPResourceURIs(t, session)
	if len(resources) != 1 || resources[mcpResourceStreams] == nil {
		t.Fatalf("expected only the streams resource, got %v", resources)
	}
	if resources[mcpResourceStreams].MIMEType != mcpResourceMIMETypeJSON {
		t.Fatalf("streams resource MIME type: %q", resources[mcpResourceStreams].MIMEType)
	}
	templates := listMCPResourceTemplateURIs(t, session)
	if len(templates) != 1 || templates[mcpResourceStreamTemplate] == nil {
		t.Fatalf("expected only the stream template, got %v", templates)
	}
	if templates[mcpResourceStreamTemplate].MIMEType != mcpResourceMIMETypeJSON {
		t.Fatalf("stream template MIME type: %q", templates[mcpResourceStreamTemplate].MIMEType)
	}
}

func TestMCPResourceListWithTranscriptAndCaptureModules(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
	s.RegisterModule(&mcpFakeTranscript{mcpFakeModule: mcpFakeModule{name: "transcript"}})
	s.RegisterModule(&mcpFakeCapture{mcpFakeModule: mcpFakeModule{name: "capture"}, artifacts: map[string]core.CaptureArtifact{}})
	session := connectMCP(t, ts.URL, "viewer-token")

	resources := listMCPResourceURIs(t, session)
	for _, uri := range []string{mcpResourceStreams, mcpResourceCaptures} {
		if resources[uri] == nil {
			t.Errorf("missing resource %q", uri)
		}
	}
	if len(resources) != 2 {
		t.Errorf("expected 2 resources, got %d", len(resources))
	}
	templates := listMCPResourceTemplateURIs(t, session)
	for _, uri := range []string{mcpResourceStreamTemplate, mcpTranscriptTemplate, mcpCaptureTemplate} {
		if templates[uri] == nil {
			t.Errorf("missing resource template %q", uri)
		}
	}
	if len(templates) != 3 {
		t.Errorf("expected 3 resource templates, got %d", len(templates))
	}
}

func TestMCPReadStreamsResources(t *testing.T) {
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

	var list mcpListStreamsOutput
	if err = json.Unmarshal([]byte(readMCPResourceText(t, session, mcpResourceStreams)), &list); err != nil {
		t.Fatalf("decode streams resource: %v", err)
	}
	if list.Total != 1 || len(list.Streams) != 1 {
		t.Fatalf("expected one stream in resource, got total=%d streams=%d", list.Total, len(list.Streams))
	}
	if list.Streams[0].Key != "live/demo" || list.Streams[0].Publisher != "pub-2" {
		t.Fatalf("unexpected stream resource entry: %+v", list.Streams[0])
	}

	var detail StreamInfo
	uri := mcpResourceStreamsPrefix + "live/demo"
	if err = json.Unmarshal([]byte(readMCPResourceText(t, session, uri)), &detail); err != nil {
		t.Fatalf("decode stream detail resource: %v", err)
	}
	if detail.Key != "live/demo" || detail.Publisher != "pub-2" {
		t.Fatalf("unexpected stream detail resource: %+v", detail)
	}

	_, err = session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: mcpResourceStreamsPrefix + "live/missing"})
	if err == nil {
		t.Fatal("expected an error for a missing stream resource")
	}
	if !isMCPResourceNotFound(err) {
		t.Fatalf("expected resource-not-found error, got %v", err)
	}
}

// isMCPResourceNotFound matches mcp.ResourceNotFoundError. Since SEP-2164 the
// SDK reports a missing resource as Invalid Params, so the message is checked
// as well to keep the match specific.
func isMCPResourceNotFound(err error) bool {
	var rpcErr *jsonrpc.Error
	return errors.As(err, &rpcErr) && rpcErr.Code == jsonrpc.CodeInvalidParams && rpcErr.Message == "Resource not found"
}

func TestMCPReadTranscriptResource(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
	s.RegisterModule(&mcpFakeTranscript{
		mcpFakeModule: mcpFakeModule{name: "transcript"},
		result: core.TranscriptResult{
			Total: 1,
			Segments: []core.TranscriptSegment{{
				ID: "seg-1", StartMS: 1000, EndMS: 2500, Text: "hello world", Language: "en",
			}},
		},
	})
	session := connectMCP(t, ts.URL, "viewer-token")

	var out core.TranscriptResult
	uri := mcpResourceTranscriptsPrefix + "live/demo"
	if err := json.Unmarshal([]byte(readMCPResourceText(t, session, uri)), &out); err != nil {
		t.Fatalf("decode transcript resource: %v", err)
	}
	if out.StreamKey != "live/demo" || out.Total != 1 || len(out.Segments) != 1 {
		t.Fatalf("unexpected transcript resource: %+v", out)
	}
	if out.Segments[0].Text != "hello world" {
		t.Fatalf("unexpected transcript segment: %+v", out.Segments[0])
	}
}

func TestMCPReadCaptureResources(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
	capture := &mcpFakeCapture{
		mcpFakeModule: mcpFakeModule{name: "capture"},
		artifacts: map[string]core.CaptureArtifact{
			"cap_abc": {ID: "cap_abc", Kind: "snapshot", StreamKey: "live/demo", State: "ready", ContentType: "image/jpeg"},
		},
	}
	s.RegisterModule(capture)
	session := connectMCP(t, ts.URL, "viewer-token")

	var list mcpListCapturesOutput
	if err := json.Unmarshal([]byte(readMCPResourceText(t, session, mcpResourceCaptures)), &list); err != nil {
		t.Fatalf("decode captures resource: %v", err)
	}
	if capture.limit != mcpDefaultViewLimit {
		t.Fatalf("captures resource used limit %d, want %d", capture.limit, mcpDefaultViewLimit)
	}
	if list.Total != 1 || len(list.Artifacts) != 1 || list.Artifacts[0].ID != "cap_1" {
		t.Fatalf("unexpected captures resource: %+v", list)
	}

	var artifact core.CaptureArtifact
	uri := mcpResourceCapturesPrefix + "cap_abc"
	if err := json.Unmarshal([]byte(readMCPResourceText(t, session, uri)), &artifact); err != nil {
		t.Fatalf("decode capture resource: %v", err)
	}
	if artifact.ID != "cap_abc" || artifact.StreamKey != "live/demo" {
		t.Fatalf("unexpected capture resource: %+v", artifact)
	}

	_, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: mcpResourceCapturesPrefix + "cap_missing"})
	if err == nil {
		t.Fatal("expected an error for a missing capture resource")
	}
	if !isMCPResourceNotFound(err) {
		t.Fatalf("expected resource-not-found error, got %v", err)
	}
}

func TestMCPCaptureResourceWithoutLookup(t *testing.T) {
	ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
	s.RegisterModule(&mcpFakeCatalogOnly{mcpFakeModule: mcpFakeModule{name: "capture"}})
	session := connectMCP(t, ts.URL, "viewer-token")

	if listMCPResourceURIs(t, session)[mcpResourceCaptures] == nil {
		t.Fatal("catalog-only capture module must still expose the captures resource")
	}
	if listMCPResourceTemplateURIs(t, session)[mcpCaptureTemplate] != nil {
		t.Fatal("catalog-only capture module must not expose the capture template")
	}
}

func TestMCPResourceSuffix(t *testing.T) {
	cases := []struct {
		uri    string
		want   string
		wantOK bool
	}{
		{uri: "liveforge://streams/live/demo", want: "live/demo", wantOK: true},
		{uri: "liveforge://streams/live%2Fdemo", want: "live/demo", wantOK: true},
		{uri: "liveforge://streams/", wantOK: false},
		{uri: "liveforge://other/live/demo", wantOK: false},
		{uri: "liveforge://streams/%zz", wantOK: false},
	}
	for _, tc := range cases {
		got, ok := mcpResourceSuffix(tc.uri, mcpResourceStreamsPrefix)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("mcpResourceSuffix(%q) = (%q, %v), want (%q, %v)", tc.uri, got, ok, tc.want, tc.wantOK)
		}
	}
}
