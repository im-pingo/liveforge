package api

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/im-pingo/liveforge/core"
)

const (
	mcpPermissionAnalyzeWrite     = "analyze:write"
	mcpPermissionModerationReview = "moderation:review"
	mcpPermissionVoiceAICall      = "voiceai:call"
	mcpDefaultViewLimit           = 100
	mcpMaxViewLimit               = 200
)

// addMCPReadViews registers management read tools for every module that
// exposes a bounded view. Missing modules simply contribute no tools.
func addMCPReadViews(srv *mcp.Server, s *core.Server) {
	if ctrl, ok := s.ModuleByName("analyze").(core.AnalyzeSessionController); ok {
		addMCPListAnalyzeSessionsTool(srv, ctrl)
	}
	if queue, ok := s.ModuleByName("moderation").(core.ModerationQueue); ok {
		addMCPListModerationReviewsTool(srv, queue)
	}
	if catalog, ok := s.ModuleByName("capture").(core.CaptureCatalog); ok {
		addMCPListCapturesTool(srv, catalog)
	}
	if ctrl, ok := s.ModuleByName("voiceai").(core.VoiceCallController); ok {
		addMCPListVoiceCallsTool(srv, ctrl)
	}
	if reader, ok := s.ModuleByName("quota").(core.QuotaStatusReader); ok {
		addMCPQuotaStatusTool(srv, reader)
	}
}

// addMCPActionTools registers mutating tools. Each tool is advertised only when
// the module exists and the authenticated role holds its permission; every
// call is recorded in the audit log.
func addMCPActionTools(srv *mcp.Server, s *core.Server, p principal, remoteAddr string, audit *AuditStore) {
	if ctrl, ok := s.ModuleByName("analyze").(core.AnalyzeSessionController); ok && roleAllows(p.Role, mcpPermissionAnalyzeWrite) {
		addMCPAnalyzeSessionTools(srv, ctrl, p, remoteAddr, audit)
	}
	if queue, ok := s.ModuleByName("moderation").(core.ModerationQueue); ok && roleAllows(p.Role, mcpPermissionModerationReview) {
		addMCPReviewModerationTool(srv, queue, p, remoteAddr, audit)
	}
	if ctrl, ok := s.ModuleByName("voiceai").(core.VoiceCallController); ok && roleAllows(p.Role, mcpPermissionVoiceAICall) {
		addMCPVoiceCallTools(srv, ctrl, p, remoteAddr, audit)
	}
}

func mcpViewLimit(limit int) int {
	if limit <= 0 {
		return mcpDefaultViewLimit
	}
	if limit > mcpMaxViewLimit {
		return mcpMaxViewLimit
	}
	return limit
}

type mcpListAnalyzeSessionsOutput struct {
	Total    int                   `json:"total"`
	Sessions []core.AnalyzeSession `json:"sessions"`
}

func addMCPListAnalyzeSessionsTool(srv *mcp.Server, ctrl core.AnalyzeSessionController) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_list_analyze_sessions",
		Description: "List active analysis sessions with stream key, mode, state, publisher generation, window counters, dropped windows, received events, and media bytes. Requires the analyze module.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: mcpBoolPtr(false)},
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, mcpListAnalyzeSessionsOutput, error) {
		sessions := ctrl.AnalyzeSessions()
		return nil, mcpListAnalyzeSessionsOutput{Total: len(sessions), Sessions: sessions}, nil
	})
}

type mcpListModerationReviewsInput struct {
	Status    string `json:"status,omitempty" jsonschema:"Review status filter: open, acknowledged, resolved, or all. Defaults to open."`
	StreamKey string `json:"stream_key,omitempty" jsonschema:"Optional stream key filter."`
	Limit     int    `json:"limit,omitempty" jsonschema:"Maximum hits to return. Defaults to 100 and is capped at 200."`
}

type mcpListModerationReviewsOutput struct {
	Total int                  `json:"total"`
	Hits  []core.ModerationHit `json:"hits"`
}

func addMCPListModerationReviewsTool(srv *mcp.Server, queue core.ModerationQueue) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_list_moderation_reviews",
		Description: "List retained moderation hits and their review state, newest first. Defaults to the open review queue. Requires the moderation module.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: mcpBoolPtr(false)},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in mcpListModerationReviewsInput) (*mcp.CallToolResult, mcpListModerationReviewsOutput, error) {
		hits, err := queue.ModerationReviews(core.ModerationReviewFilter{
			Status:    in.Status,
			StreamKey: in.StreamKey,
			Limit:     mcpViewLimit(in.Limit),
		})
		if err != nil {
			return nil, mcpListModerationReviewsOutput{}, err
		}
		return nil, mcpListModerationReviewsOutput{Total: len(hits), Hits: hits}, nil
	})
}

type mcpListCapturesInput struct {
	Limit int `json:"limit,omitempty" jsonschema:"Maximum artifacts to return. Defaults to 100 and is capped at 200."`
}

type mcpListCapturesOutput struct {
	Total     int                    `json:"total"`
	Artifacts []core.CaptureArtifact `json:"artifacts"`
}

func addMCPListCapturesTool(srv *mcp.Server, catalog core.CaptureCatalog) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_list_captures",
		Description: "List retained snapshot and clip artifacts newest first with stream key, state, content type, size, duration, and the management content path. Requires the capture module.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: mcpBoolPtr(false)},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in mcpListCapturesInput) (*mcp.CallToolResult, mcpListCapturesOutput, error) {
		artifacts := catalog.CaptureArtifacts(mcpViewLimit(in.Limit))
		return nil, mcpListCapturesOutput{Total: len(artifacts), Artifacts: artifacts}, nil
	})
}

type mcpListVoiceCallsOutput struct {
	Total int              `json:"total"`
	Calls []core.VoiceCall `json:"calls"`
}

func addMCPListVoiceCallsTool(srv *mcp.Server, ctrl core.VoiceCallController) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_list_voice_calls",
		Description: "List active voice AI bridges with stream key, call ID, direction, publisher, connection state, start time, reconnect count, and frames sent. Requires the voiceai module.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: mcpBoolPtr(false)},
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, mcpListVoiceCallsOutput, error) {
		calls := ctrl.VoiceCalls()
		return nil, mcpListVoiceCallsOutput{Total: len(calls), Calls: calls}, nil
	})
}

func addMCPQuotaStatusTool(srv *mcp.Server, reader core.QuotaStatusReader) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_quota_status",
		Description: "Return tenant quota limits, live admissions, rolling-window cost metrics, and lifetime admission/rejection counters. Requires the quota module.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: mcpBoolPtr(false)},
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, core.QuotaSnapshot, error) {
		return nil, reader.QuotaStatus(), nil
	})
}

type mcpStartAnalyzeSessionInput struct {
	StreamKey   string `json:"stream_key" jsonschema:"Stream key to analyze, for example live/stream1."`
	Backend     string `json:"backend,omitempty" jsonschema:"Named analysis backend to use. Omit to use the default backend."`
	IntervalMS  int64  `json:"interval_ms,omitempty" jsonschema:"Window interval in milliseconds between 100 and 600000. Omit to use the module default."`
	Video       *bool  `json:"video,omitempty" jsonschema:"Override whether video windows are captured."`
	Audio       *bool  `json:"audio,omitempty" jsonschema:"Override whether audio windows are captured."`
	Sampling    string `json:"sampling,omitempty" jsonschema:"Video sampling policy: all, keyframes, or fps:N with a rate between 0.1 and 30. Omit to use the backend policy."`
	Format      string `json:"format,omitempty" jsonschema:"Video payload format: raw encoded frames or jpeg images. jpeg requires keyframes or fps:N sampling."`
	AudioFormat string `json:"audio_format,omitempty" jsonschema:"Audio payload format: raw encoded frames or pcm16k (16 kHz mono PCM16LE)."`
	VAD         *bool  `json:"vad,omitempty" jsonschema:"Enable voice activity gating that skips silent audio-only windows. Requires audio_format pcm16k."`
	DurationMS  int64  `json:"duration_ms,omitempty" jsonschema:"Optional bounded session lifetime in milliseconds between 1000 and 3600000."`
}

type mcpStartAnalyzeSessionOutput struct {
	Session core.AnalyzeSession `json:"session"`
}

func addMCPAnalyzeSessionTools(srv *mcp.Server, ctrl core.AnalyzeSessionController, p principal, remoteAddr string, audit *AuditStore) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_start_analysis_session",
		Description: "Start a manual analysis session for a publishing stream. Fails when the stream is missing, not publishing, the backend is unknown, the sampling policy is invalid, the audio codec cannot be converted to pcm16k, the per-stream session limit is reached, or the tenant quota is exhausted. Requires analyze:write and is recorded in the audit log.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: mcpBoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpBoolPtr(false),
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mcpStartAnalyzeSessionInput) (*mcp.CallToolResult, mcpStartAnalyzeSessionOutput, error) {
		out := mcpStartAnalyzeSessionOutput{}
		resource := "/mcp analyze/sessions " + in.StreamKey
		sess, err := ctrl.StartAnalyzeSession(ctx, core.AnalyzeSessionRequest{
			StreamKey:   in.StreamKey,
			Backend:     in.Backend,
			IntervalMS:  in.IntervalMS,
			Video:       in.Video,
			Audio:       in.Audio,
			Sampling:    in.Sampling,
			Format:      in.Format,
			AudioFormat: in.AudioFormat,
			VAD:         in.VAD,
			DurationMS:  in.DurationMS,
		})
		if err != nil {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionAnalyzeWrite, resource, "error")
			return nil, out, err
		}
		recordMCPAudit(audit, p, remoteAddr, mcpPermissionAnalyzeWrite, resource, "success")
		out.Session = sess
		return nil, out, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_stop_analysis_session",
		Description: "Stop one active analysis session by session ID. Requires analyze:write and is recorded in the audit log.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: mcpBoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpBoolPtr(false),
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in mcpStopAnalyzeSessionInput) (*mcp.CallToolResult, mcpStopAnalyzeSessionOutput, error) {
		out := mcpStopAnalyzeSessionOutput{SessionID: in.SessionID}
		resource := "/mcp analyze/sessions/" + in.SessionID
		if err := ctrl.StopAnalyzeSession(in.SessionID); err != nil {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionAnalyzeWrite, resource, "error")
			return nil, out, err
		}
		recordMCPAudit(audit, p, remoteAddr, mcpPermissionAnalyzeWrite, resource, "success")
		out.Stopped = true
		return nil, out, nil
	})
}

type mcpStopAnalyzeSessionInput struct {
	SessionID string `json:"session_id" jsonschema:"Analysis session ID returned by liveforge_list_analyze_sessions or liveforge_start_analysis_session."`
}

type mcpStopAnalyzeSessionOutput struct {
	SessionID string `json:"session_id"`
	Stopped   bool   `json:"stopped"`
}

type mcpReviewModerationInput struct {
	HitID  string `json:"hit_id" jsonschema:"Moderation hit ID from liveforge_list_moderation_reviews."`
	Status string `json:"status" jsonschema:"New review status: open, acknowledged, or resolved. Open reopens the hit and clears review fields."`
	Note   string `json:"note,omitempty" jsonschema:"Optional reviewer note, at most 512 bytes. Resolving without a note keeps an earlier note."`
}

func addMCPReviewModerationTool(srv *mcp.Server, queue core.ModerationQueue, p principal, remoteAddr string, audit *AuditStore) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_review_moderation_hit",
		Description: "Move a moderation hit through the review queue. The authenticated principal is recorded as the reviewer. Requires moderation:review and is recorded in the audit log.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: mcpBoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpBoolPtr(false),
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest, in mcpReviewModerationInput) (*mcp.CallToolResult, core.ModerationHit, error) {
		resource := "/mcp moderation/reviews/" + in.HitID
		hit, err := queue.ReviewModerationHit(in.HitID, in.Status, in.Note, p.Name)
		if err != nil {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionModerationReview, resource, "error")
			return nil, core.ModerationHit{}, err
		}
		recordMCPAudit(audit, p, remoteAddr, mcpPermissionModerationReview, resource, "success")
		return nil, hit, nil
	})
}

type mcpDialVoiceCallInput struct {
	Target    string `json:"target" jsonschema:"SIP destination URI or number, matched against voiceai.outbound.allowlist."`
	StreamKey string `json:"stream_key,omitempty" jsonschema:"Stream key for the call. Omit to generate one from the configured outbound prefix."`
}

type mcpDialVoiceCallOutput struct {
	CallID    string `json:"call_id"`
	StreamKey string `json:"stream_key"`
}

type mcpHangupVoiceCallInput struct {
	CallID string `json:"call_id" jsonschema:"Call ID returned by liveforge_dial_voice_call or liveforge_list_voice_calls."`
}

type mcpHangupVoiceCallOutput struct {
	CallID string `json:"call_id"`
	HungUp bool   `json:"hung_up"`
}

func addMCPVoiceCallTools(srv *mcp.Server, ctrl core.VoiceCallController, p principal, remoteAddr string, audit *AuditStore) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_dial_voice_call",
		Description: "Start an outbound SIP call and attach a voice AI bridge. Asks the user to confirm before dialing because it places a real call and consumes quota; also fails when the target is outside voiceai.outbound.allowlist, the rate limit is hit, outbound calling or the gateway is disabled, or the tenant voice quota is exhausted. Requires voiceai:call and is recorded in the audit log.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: mcpBoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpBoolPtr(true),
		},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in mcpDialVoiceCallInput) (*mcp.CallToolResult, mcpDialVoiceCallOutput, error) {
		proceed, pending, err := mcpAwaitConfirmation(req, "liveforge_dial_voice_call", in.Target+"\x00"+in.StreamKey,
			fmt.Sprintf("Confirm outbound SIP call to %q (liveforge_dial_voice_call). This dials a real destination and consumes quota.", in.Target))
		if err != nil {
			return nil, mcpDialVoiceCallOutput{}, err
		}
		if !proceed {
			return pending, mcpDialVoiceCallOutput{}, nil
		}
		callID, streamKey, err := ctrl.DialVoiceCall(ctx, in.Target, in.StreamKey)
		if err != nil {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionVoiceAICall, "/mcp voiceai/calls", "error")
			return nil, mcpDialVoiceCallOutput{}, err
		}
		recordMCPAudit(audit, p, remoteAddr, mcpPermissionVoiceAICall, "/mcp voiceai/calls "+streamKey, "success")
		return nil, mcpDialVoiceCallOutput{CallID: callID, StreamKey: streamKey}, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "liveforge_hangup_voice_call",
		Description: "Hang up an active voice call by call ID. Asks the user to confirm before dropping the call. Requires voiceai:call and is recorded in the audit log.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    false,
			DestructiveHint: mcpBoolPtr(true),
			IdempotentHint:  true,
			OpenWorldHint:   mcpBoolPtr(true),
		},
	}, func(_ context.Context, req *mcp.CallToolRequest, in mcpHangupVoiceCallInput) (*mcp.CallToolResult, mcpHangupVoiceCallOutput, error) {
		out := mcpHangupVoiceCallOutput{CallID: in.CallID}
		proceed, pending, err := mcpAwaitConfirmation(req, "liveforge_hangup_voice_call", in.CallID,
			fmt.Sprintf("Confirm hanging up call %q (liveforge_hangup_voice_call).", in.CallID))
		if err != nil {
			return nil, out, err
		}
		if !proceed {
			return pending, out, nil
		}
		resource := "/mcp voiceai/calls/" + in.CallID
		if err := ctrl.HangupVoiceCall(in.CallID); err != nil {
			recordMCPAudit(audit, p, remoteAddr, mcpPermissionVoiceAICall, resource, "error")
			return nil, out, err
		}
		recordMCPAudit(audit, p, remoteAddr, mcpPermissionVoiceAICall, resource, "success")
		out.HungUp = true
		return nil, out, nil
	})
}
