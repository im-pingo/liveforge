package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/core"
)

const (
	mcpPath                  = "/mcp"
	mcpDefaultStreamLimit    = 50
	mcpMaxStreamLimit        = 200
	mcpPermissionStreamsKick = "streams:kick"
)

const mcpInstructions = `LiveForge is a single-binary multi-protocol live streaming server (RTMP, RTSP, SRT, WebRTC WHIP/WHEP, HLS, LL-HLS, DASH, HTTP-FLV, GB28181).

These tools expose the management control plane. Read tools are available to every authenticated role. Stream publisher control requires the operator or admin role and is audited.

Use liveforge_list_streams to discover stream keys, liveforge_get_stream for one stream's detailed state, liveforge_server_info for version, endpoints, and capabilities, and liveforge_kick_publisher to disconnect a publisher. When transcript storage is enabled, liveforge_get_transcript returns the rolling per-stream transcript with optional text and time filters.

Optional modules add bounded views: liveforge_list_analyze_sessions, liveforge_list_moderation_reviews, liveforge_list_captures, liveforge_list_voice_calls, and liveforge_quota_status. Mutating tools require the matching write permission and are audited: liveforge_start_analysis_session and liveforge_stop_analysis_session (analyze:write), liveforge_review_moderation_hit (moderation:review), liveforge_dial_voice_call and liveforge_hangup_voice_call (voiceai:call). Tool calls never carry media; they return management metadata only.`

// isMCPPath reports whether path belongs to the MCP control-plane endpoint.
func isMCPPath(path string) bool {
	return path == mcpPath || strings.HasPrefix(path, mcpPath+"/")
}

// registerMCPRoute mounts the Model Context Protocol server on the management
// mux. The management security middleware authenticates the request and stores
// the principal in its context; the tool set for each request is built from
// that principal so role-restricted tools are not advertised.
func registerMCPRoute(mux *http.ServeMux, s *core.Server, audit *AuditStore) {
	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p, ok := principalFromContext(r.Context())
		if !ok {
			// The management middleware rejects unauthenticated requests before
			// they reach this handler. Keep the defensive empty server so a
			// future registration path cannot expose tools without a principal.
			return mcp.NewServer(&mcp.Implementation{Name: "liveforge", Version: core.Version}, nil)
		}
		return buildMCPServer(s, p, r.RemoteAddr, audit)
	}, &mcp.StreamableHTTPOptions{Stateless: true})
	mux.Handle(mcpPath, handler)
}

func buildMCPServer(s *core.Server, p principal, remoteAddr string, audit *AuditStore) *mcp.Server {
	srv := mcp.NewServer(
		&mcp.Implementation{Name: "liveforge", Version: core.Version},
		&mcp.ServerOptions{Instructions: mcpInstructions},
	)
	addMCPListStreamsTool(srv, s)
	addMCPGetStreamTool(srv, s)
	addMCPServerInfoTool(srv, s)
	addMCPGetTranscriptTool(srv, s)
	addMCPReadViews(srv, s)
	if roleAllows(p.Role, mcpPermissionStreamsKick) {
		addMCPKickPublisherTool(srv, s, p, remoteAddr, audit)
	}
	addMCPActionTools(srv, s, p, remoteAddr, audit)
	return srv
}

func mcpBoolPtr(v bool) *bool { return &v }

type mcpListStreamsInput struct {
	Query string `json:"query,omitempty" jsonschema:"Optional substring filter on the stream key."`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of streams to return. Defaults to 50 and is capped at 200."`
}

type mcpListStreamsOutput struct {
	Total   int          `json:"total"`
	Streams []StreamInfo `json:"streams"`
}

func addMCPListStreamsTool(srv *mcp.Server, s *core.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_list_streams",
		Description: "List live streams known to this LiveForge node with state, codecs, subscriber counts, GOP summary, and live bitrate/FPS. Streams in the destroying state are omitted.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: mcpBoolPtr(false)},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in mcpListStreamsInput) (*mcp.CallToolResult, mcpListStreamsOutput, error) {
		limit := in.Limit
		if limit <= 0 {
			limit = mcpDefaultStreamLimit
		}
		if limit > mcpMaxStreamLimit {
			limit = mcpMaxStreamLimit
		}
		streams := filteredStreams(s.StreamHub(), in.Query)
		out := mcpListStreamsOutput{
			Total:   len(streams),
			Streams: make([]StreamInfo, 0, min(limit, len(streams))),
		}
		for _, stream := range streams {
			if len(out.Streams) >= limit {
				break
			}
			out.Streams = append(out.Streams, buildStreamInfo(stream, true))
		}
		return nil, out, nil
	})
}

type mcpGetStreamInput struct {
	Key string `json:"key" jsonschema:"Stream key, for example live/stream1."`
}

func addMCPGetStreamTool(srv *mcp.Server, s *core.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_get_stream",
		Description: "Return detailed state for one stream key: publisher identity, codecs, subscribers by protocol, GOP cache summary, optional audio transcode tasks, and live statistics.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: mcpBoolPtr(false)},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in mcpGetStreamInput) (*mcp.CallToolResult, StreamInfo, error) {
		stream, ok := s.StreamHub().Find(in.Key)
		if !ok || stream.State() == core.StreamStateDestroying {
			return nil, StreamInfo{}, fmt.Errorf("stream %q not found", in.Key)
		}
		return nil, buildStreamInfo(stream, true), nil
	})
}

type mcpGetTranscriptInput struct {
	StreamKey string `json:"stream_key" jsonschema:"Stream key, for example live/stream1."`
	Query     string `json:"query,omitempty" jsonschema:"Optional case-insensitive text filter."`
	SinceMS   int64  `json:"since_ms,omitempty" jsonschema:"Only return segments ending after this media time in milliseconds."`
	UntilMS   int64  `json:"until_ms,omitempty" jsonschema:"Only return segments starting before this media time in milliseconds."`
	Limit     int    `json:"limit,omitempty" jsonschema:"Maximum segments to return. Defaults to 200 and is capped at 1000."`
}

func addMCPGetTranscriptTool(srv *mcp.Server, s *core.Server) {
	reader, ok := s.ModuleByName("transcript").(core.TranscriptReader)
	if !ok {
		return
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_get_transcript",
		Description: "Return the rolling transcript retained for one stream key, optionally filtered by text and media time. Requires transcript storage to be enabled.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: mcpBoolPtr(false)},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in mcpGetTranscriptInput) (*mcp.CallToolResult, core.TranscriptResult, error) {
		result, err := reader.Transcript(in.StreamKey, in.SinceMS, in.UntilMS, in.Query, in.Limit)
		if err != nil {
			return nil, core.TranscriptResult{}, err
		}
		return nil, result, nil
	})
}

func addMCPServerInfoTool(srv *mcp.Server, s *core.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_server_info",
		Description: "Return server version, uptime, loaded modules, configured protocol endpoints, and capability flags such as optional audio transcoding.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: mcpBoolPtr(false)},
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, ServerInfo, error) {
		return nil, buildServerInfo(s), nil
	})
}

type mcpKickPublisherInput struct {
	Key string `json:"key" jsonschema:"Stream key whose current publisher should be disconnected."`
}

type mcpKickPublisherOutput struct {
	Key       string `json:"key"`
	Publisher string `json:"publisher"`
	Kicked    bool   `json:"kicked"`
}

func addMCPKickPublisherTool(srv *mcp.Server, s *core.Server, p principal, remoteAddr string, audit *AuditStore) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_kick_publisher",
		Description: "Disconnect the current publisher of a stream. The stream key remains available for a replacement publisher. Requires the streams:kick permission and is recorded in the audit log.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: mcpBoolPtr(true),
			IdempotentHint:  false,
			OpenWorldHint:   mcpBoolPtr(false),
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in mcpKickPublisherInput) (*mcp.CallToolResult, mcpKickPublisherOutput, error) {
		out := mcpKickPublisherOutput{Key: in.Key}
		record := func(result string) {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionStreamsKick, "/mcp streams/"+in.Key+"/kick", result)
		}

		stream, ok := s.StreamHub().Find(in.Key)
		if !ok || stream.State() == core.StreamStateDestroying {
			record("not_found")
			return nil, out, fmt.Errorf("stream %q not found", in.Key)
		}
		pub := stream.Publisher()
		if pub == nil {
			record("conflict")
			return nil, out, fmt.Errorf("stream %q has no publisher", in.Key)
		}

		pub.Close()
		startup := stream.StartupSnapshot()
		stream.RemovePublisherIf(pub)
		if err := s.GetEventBus().Emit(core.EventPublishStop, &core.EventContext{
			StreamKey:           in.Key,
			StreamInstanceID:    startup.StreamInstanceID,
			PublisherGeneration: startup.Generation,
			PublisherID:         pub.ID(),
			Protocol:            "mcp-kick",
		}); err != nil {
			slog.Error("publisher terminal lifecycle admission failed", "module", "api", "transport", "mcp", "stream", in.Key, "error", err)
		}

		record("success")
		out.Publisher = pub.ID()
		out.Kicked = true
		return nil, out, nil
	})
}

func recordMCPAudit(audit *AuditStore, p principal, remoteAddr, action, resource, result string) {
	if audit == nil {
		return
	}
	audit.Record(AuditEntry{
		RequestID:  newRequestID(),
		Principal:  p.Name,
		Role:       p.Role,
		Action:     action,
		Resource:   resource,
		Result:     result,
		RemoteAddr: remoteAddr,
	})
}
