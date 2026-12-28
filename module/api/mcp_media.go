package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/core"
)

const (
	mcpPermissionStreamsRead = "streams:read"
	mcpSnapshotTimeout       = 15 * time.Second
	mcpSnapshotMaxBytes      = 2 << 20
	mcpSnapshotDefaultMIME   = "image/jpeg"
)

type mcpSnapshotInput struct {
	StreamKey string `json:"stream_key" jsonschema:"Stream key to snapshot, for example live/stream1."`
}

type mcpSnapshotOutput struct {
	Artifact  core.CaptureArtifact `json:"artifact"`
	MIMEType  string               `json:"mime_type"`
	SizeBytes int                  `json:"size_bytes"`
}

// addMCPSnapshotTool registers liveforge_snapshot when the capture module can
// both take a snapshot and read the stored bytes back. It is the only tool that
// returns media content: the image is bounded by time and size, obeys privacy
// consent and tenant capture quota, and every call is audited.
func addMCPSnapshotTool(srv *mcp.Server, s *core.Server, p principal, remoteAddr string, audit *AuditStore) {
	capture := s.ModuleByName("capture")
	snapshotter, ok := capture.(core.CaptureService)
	if !ok {
		return
	}
	reader, ok := capture.(core.CaptureContentReader)
	if !ok {
		return
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_snapshot",
		Description: "Capture the current frame of a publishing stream and return it as base64 image content (JPEG by default, at most 2 MiB). This is the only tool that returns media. Requires the capture module to be enabled and the stream to grant privacy consent for analysis; obeys tenant capture quota and fails when the stream is missing, not publishing, or capture capacity is exhausted. Recorded in the audit log.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: mcpBoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpBoolPtr(false),
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpSnapshotInput) (*mcp.CallToolResult, mcpSnapshotOutput, error) {
		key := strings.TrimSpace(in.StreamKey)
		out := mcpSnapshotOutput{}
		resource := "/mcp streams/" + key + "/snapshot"
		if key == "" {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionStreamsRead, resource, "error")
			return nil, out, fmt.Errorf("stream_key is required")
		}
		if privacy, ok := s.ModuleByName("privacy").(core.ConsentService); ok && !privacy.ConsentAllowed(key, core.ConsentAnalyze) {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionStreamsRead, resource, "denied")
			return nil, out, fmt.Errorf("%w for stream %q", core.ErrConsentDenied, key)
		}

		opCtx, cancel := context.WithTimeout(ctx, mcpSnapshotTimeout)
		defer cancel()
		artifact, err := snapshotter.Snapshot(opCtx, key)
		if err != nil {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionStreamsRead, resource, "error")
			return nil, out, err
		}
		data, artifact, err := reader.CaptureContent(opCtx, artifact.ID, mcpSnapshotMaxBytes)
		if err != nil {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionStreamsRead, resource, "error")
			return nil, out, err
		}
		if len(data) == 0 || int64(len(data)) > mcpSnapshotMaxBytes {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionStreamsRead, resource, "error")
			return nil, out, fmt.Errorf("snapshot content is empty or exceeds %d bytes", mcpSnapshotMaxBytes)
		}
		mime := strings.TrimSpace(artifact.ContentType)
		if mime == "" {
			mime = mcpSnapshotDefaultMIME
		}
		out = mcpSnapshotOutput{Artifact: artifact, MIMEType: mime, SizeBytes: len(data)}
		summary, err := json.Marshal(out)
		if err != nil {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionStreamsRead, resource, "error")
			return nil, mcpSnapshotOutput{}, err
		}
		recordMCPAudit(audit, p, remoteAddr, mcpPermissionStreamsRead, resource, "success")
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.ImageContent{Data: data, MIMEType: mime},
				&mcp.TextContent{Text: string(summary)},
			},
		}, out, nil
	})
}
