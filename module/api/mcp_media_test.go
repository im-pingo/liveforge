package api

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/core"
)

type mcpFakeCatalogOnly struct{ mcpFakeModule }

func (f *mcpFakeCatalogOnly) CaptureArtifacts(int) []core.CaptureArtifact { return nil }

type mcpFakeSnapshotOnly struct{ mcpFakeModule }

func (f *mcpFakeSnapshotOnly) Snapshot(context.Context, string) (core.CaptureArtifact, error) {
	return core.CaptureArtifact{}, nil
}

func (f *mcpFakeSnapshotOnly) Clip(context.Context, string, time.Duration) (core.CaptureArtifact, error) {
	return core.CaptureArtifact{}, nil
}

func TestMCPSnapshotReturnsBoundedImageContent(t *testing.T) {
	ts, s, audit := newMCPTestServer(t, mcpTestAuthConfig())
	content := []byte{0xff, 0xd8, 0xff, 0xd9}
	capture := &mcpFakeCapture{mcpFakeModule: mcpFakeModule{name: "capture"}, content: content}
	privacy := &mcpFakePrivacy{mcpFakeModule: mcpFakeModule{name: "privacy"}, allowed: true}
	s.RegisterModule(capture)
	s.RegisterModule(privacy)
	session := connectMCP(t, ts.URL, "viewer-token")

	if !mcpToolNames(t, session)["liveforge_snapshot"] {
		t.Fatal("viewer tool set must advertise liveforge_snapshot when capture is enabled")
	}
	res := callTool(t, session, "liveforge_snapshot", map[string]any{"stream_key": "live/demo"})
	if res.IsError {
		t.Fatalf("snapshot returned a tool error: %s", toolResultText(res))
	}

	var image *mcp.ImageContent
	for _, item := range res.Content {
		if img, ok := item.(*mcp.ImageContent); ok {
			image = img
		}
	}
	if image == nil {
		t.Fatalf("snapshot result has no image content: %#v", res.Content)
	}
	if image.MIMEType != "image/jpeg" || !bytes.Equal(image.Data, content) {
		t.Fatalf("unexpected image content: mime=%q bytes=%v", image.MIMEType, image.Data)
	}

	out := decodeToolOutput[mcpSnapshotOutput](t, res)
	if out.SizeBytes != len(content) || out.MIMEType != "image/jpeg" || out.Artifact.ID != "cap_snap" || out.Artifact.StreamKey != "live/demo" {
		t.Fatalf("unexpected snapshot output: %+v", out)
	}
	if capture.contentMax != mcpSnapshotMaxBytes {
		t.Fatalf("content read limit = %d, want %d", capture.contentMax, mcpSnapshotMaxBytes)
	}
	if len(capture.snapshots) != 1 || capture.snapshots[0] != "live/demo" {
		t.Fatalf("unexpected snapshot calls: %v", capture.snapshots)
	}
	if privacy.lastCheck != "live/demo|analyze" {
		t.Fatalf("consent check = %q, want live/demo|analyze", privacy.lastCheck)
	}
	if !mcpAuditHas(audit, mcpPermissionStreamsRead, "success") {
		t.Fatal("snapshot call was not audited")
	}
}

func TestMCPSnapshotDeniedByConsent(t *testing.T) {
	ts, s, audit := newMCPTestServer(t, mcpTestAuthConfig())
	capture := &mcpFakeCapture{mcpFakeModule: mcpFakeModule{name: "capture"}, content: []byte{1, 2, 3}}
	privacy := &mcpFakePrivacy{mcpFakeModule: mcpFakeModule{name: "privacy"}, allowed: false}
	s.RegisterModule(capture)
	s.RegisterModule(privacy)
	session := connectMCP(t, ts.URL, "viewer-token")

	res := callTool(t, session, "liveforge_snapshot", map[string]any{"stream_key": "live/demo"})
	if !res.IsError {
		t.Fatal("snapshot without consent: expected a tool error")
	}
	if !strings.Contains(toolResultText(res), core.ErrConsentDenied.Error()) {
		t.Fatalf("snapshot error = %q, want consent denied", toolResultText(res))
	}
	if len(capture.snapshots) != 0 {
		t.Fatalf("capture ran without consent: %v", capture.snapshots)
	}
	if !mcpAuditHas(audit, mcpPermissionStreamsRead, "denied") {
		t.Fatal("consent denial was not audited")
	}
}

func TestMCPSnapshotErrorsAreToolErrorsAndAudited(t *testing.T) {
	t.Run("missing stream key", func(t *testing.T) {
		ts, s, audit := newMCPTestServer(t, mcpTestAuthConfig())
		capture := &mcpFakeCapture{mcpFakeModule: mcpFakeModule{name: "capture"}, content: []byte{1}}
		s.RegisterModule(capture)
		session := connectMCP(t, ts.URL, "viewer-token")
		res := callTool(t, session, "liveforge_snapshot", map[string]any{"stream_key": "  "})
		if !res.IsError || !strings.Contains(toolResultText(res), "stream_key is required") {
			t.Fatalf("empty stream key result = error:%v text:%q", res.IsError, toolResultText(res))
		}
		if !mcpAuditHas(audit, mcpPermissionStreamsRead, "error") {
			t.Fatal("rejected snapshot was not audited")
		}
	})

	t.Run("snapshot failure", func(t *testing.T) {
		ts, s, audit := newMCPTestServer(t, mcpTestAuthConfig())
		capture := &mcpFakeCapture{mcpFakeModule: mcpFakeModule{name: "capture"}, snapshotErr: errors.New("capture is disabled")}
		s.RegisterModule(capture)
		session := connectMCP(t, ts.URL, "viewer-token")
		res := callTool(t, session, "liveforge_snapshot", map[string]any{"stream_key": "live/demo"})
		if !res.IsError || !strings.Contains(toolResultText(res), "capture is disabled") {
			t.Fatalf("snapshot failure result = error:%v text:%q", res.IsError, toolResultText(res))
		}
		if !mcpAuditHas(audit, mcpPermissionStreamsRead, "error") {
			t.Fatal("failed snapshot was not audited")
		}
	})

	t.Run("content too large", func(t *testing.T) {
		ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
		capture := &mcpFakeCapture{mcpFakeModule: mcpFakeModule{name: "capture"}, content: bytes.Repeat([]byte{1}, mcpSnapshotMaxBytes+1)}
		s.RegisterModule(capture)
		session := connectMCP(t, ts.URL, "viewer-token")
		res := callTool(t, session, "liveforge_snapshot", map[string]any{"stream_key": "live/demo"})
		if !res.IsError {
			t.Fatal("oversized snapshot: expected a tool error")
		}
	})
}

func TestMCPSnapshotAbsentWithoutCaptureReader(t *testing.T) {
	for name, module := range map[string]core.Module{
		"catalog only":   &mcpFakeCatalogOnly{mcpFakeModule{name: "capture"}},
		"snapshot only":  &mcpFakeSnapshotOnly{mcpFakeModule{name: "capture"}},
		"missing module": nil,
	} {
		t.Run(name, func(t *testing.T) {
			ts, s, _ := newMCPTestServer(t, mcpTestAuthConfig())
			if module != nil {
				s.RegisterModule(module)
			}
			for _, token := range []string{"viewer-token", "operator-token"} {
				session := connectMCP(t, ts.URL, token)
				if mcpToolNames(t, session)["liveforge_snapshot"] {
					t.Fatalf("%s: liveforge_snapshot must not be advertised without a capture reader", token)
				}
			}
		})
	}
}
