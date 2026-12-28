package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// addMCPPrompts registers reusable operator prompts. They carry instructions
// only; the model still reads live state through tools and resources.
func addMCPPrompts(srv *mcp.Server) {
	srv.AddPrompt(&mcp.Prompt{
		Name:        "liveforge_diagnose_stream",
		Title:       "Diagnose a live stream",
		Description: "Guide an investigation of one stream key using the LiveForge read tools and resources: stream state, transcript, analysis sessions, moderation queue, captures, and quota.",
		Arguments: []*mcp.PromptArgument{
			{
				Name:        "stream_key",
				Description: "Stream key to diagnose, for example live/stream1.",
				Required:    true,
			},
		},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		key := strings.TrimSpace(req.Params.Arguments["stream_key"])
		if key == "" {
			return nil, fmt.Errorf("stream_key argument is required")
		}
		text := fmt.Sprintf(`Diagnose the LiveForge stream %q using the LiveForge MCP tools and resources. Read only; do not change state unless the operator explicitly asks.

1. Call liveforge_get_stream with key %q or read the resource liveforge://streams/%s. Record state, publisher, video and audio codecs, subscriber counts, GOP cache summary, live bitrate and FPS, and AIGC state.
2. If transcript storage is enabled, call liveforge_get_transcript with stream_key %q or read liveforge://transcripts/%s and summarize recent speech, noting silent gaps.
3. Call liveforge_list_analyze_sessions and liveforge_quota_status to check whether analysis is running and whether quota limits explain missing analysis or captures.
4. Call liveforge_list_moderation_reviews with stream_key %q and status "open" to list pending moderation hits.
5. Call liveforge_list_captures to see recent snapshots and clips for this stream.
6. Call liveforge_server_info for endpoints and optional capabilities.

Report: (a) whether the stream is live and healthy, (b) the most recent media time you can confirm, (c) any error, quota, consent, or moderation problem, and (d) the single best next diagnostic or remediation step. Do not call liveforge_kick_publisher, liveforge_dial_voice_call, or liveforge_hangup_voice_call unless the operator explicitly asks; those tools ask the user to confirm.`,
			key, key, key, key, key, key)
		return &mcp.GetPromptResult{
			Description: "Diagnose one LiveForge stream",
			Messages: []*mcp.PromptMessage{{
				Role:    "user",
				Content: &mcp.TextContent{Text: text},
			}},
		}, nil
	})

	srv.AddPrompt(&mcp.Prompt{
		Name:        "liveforge_moderation_review",
		Title:       "Review moderation hits",
		Description: "Work through the LiveForge moderation review queue, check evidence, and record review decisions with the authenticated reviewer identity.",
		Arguments: []*mcp.PromptArgument{
			{
				Name:        "stream_key",
				Description: "Optional stream key filter, for example live/stream1.",
			},
			{
				Name:        "hit_id",
				Description: "Optional moderation hit ID to review instead of the whole queue.",
			},
		},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		streamKey := strings.TrimSpace(req.Params.Arguments["stream_key"])
		hitID := strings.TrimSpace(req.Params.Arguments["hit_id"])
		var b strings.Builder
		b.WriteString("Review LiveForge moderation hits using the LiveForge MCP tools and resources.\n\n")
		if hitID != "" {
			fmt.Fprintf(&b, "1. Inspect the moderation hit %q with liveforge_list_moderation_reviews and work on that hit first.\n", hitID)
		} else if streamKey != "" {
			fmt.Fprintf(&b, "1. Call liveforge_list_moderation_reviews with stream_key %q and status \"open\", then work through the newest hits first.\n", streamKey)
		} else {
			b.WriteString("1. Call liveforge_list_moderation_reviews with status \"open\" and work through the newest hits first.\n")
		}
		b.WriteString(`2. For each hit, note the stream key, category, score, excerpt, and media time. Check liveforge_list_captures or the resource liveforge://captures for existing snapshot or clip evidence. Call liveforge_snapshot to capture the current frame only when fresh visual evidence is needed; it requires capture to be enabled and obeys privacy consent and quota.
3. Choose one review status per hit: "acknowledged" while a person is handling it, "resolved" when no further action is needed, or "open" to reopen. Call liveforge_review_moderation_hit with that status and a short note citing your evidence.
4. Summarize the decisions and any hits you could not resolve. Do not call liveforge_kick_publisher, liveforge_dial_voice_call, or liveforge_hangup_voice_call on your own; those tools ask the user to confirm.`)
		return &mcp.GetPromptResult{
			Description: "Review LiveForge moderation hits",
			Messages: []*mcp.PromptMessage{{
				Role:    "user",
				Content: &mcp.TextContent{Text: b.String()},
			}},
		}, nil
	})
}
