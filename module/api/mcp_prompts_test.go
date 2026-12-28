package api

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mcpPromptText(t *testing.T, res *mcp.GetPromptResult) string {
	t.Helper()
	if len(res.Messages) == 0 {
		t.Fatal("prompt returned no messages")
	}
	var b strings.Builder
	for _, msg := range res.Messages {
		if msg.Role != mcp.Role("user") {
			t.Fatalf("unexpected prompt role %q", msg.Role)
		}
		text, ok := msg.Content.(*mcp.TextContent)
		if !ok {
			t.Fatalf("unexpected prompt content type %T", msg.Content)
		}
		b.WriteString(text.Text)
	}
	return b.String()
}

func TestMCPListPrompts(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())
	session := connectMCP(t, ts.URL, "viewer-token")

	res, err := session.ListPrompts(context.Background(), nil)
	if err != nil {
		t.Fatalf("list prompts: %v", err)
	}
	prompts := make(map[string]*mcp.Prompt, len(res.Prompts))
	for _, p := range res.Prompts {
		prompts[p.Name] = p
	}
	diagnose := prompts["liveforge_diagnose_stream"]
	if diagnose == nil {
		t.Fatal("missing liveforge_diagnose_stream prompt")
	}
	if len(diagnose.Arguments) != 1 || diagnose.Arguments[0].Name != "stream_key" || !diagnose.Arguments[0].Required {
		t.Fatalf("unexpected diagnose prompt arguments: %+v", diagnose.Arguments)
	}
	moderation := prompts["liveforge_moderation_review"]
	if moderation == nil {
		t.Fatal("missing liveforge_moderation_review prompt")
	}
	args := make(map[string]bool, len(moderation.Arguments))
	for _, arg := range moderation.Arguments {
		if arg.Required {
			t.Errorf("moderation prompt argument %q must be optional", arg.Name)
		}
		args[arg.Name] = true
	}
	if !args["stream_key"] || !args["hit_id"] {
		t.Fatalf("unexpected moderation prompt arguments: %+v", moderation.Arguments)
	}
}

func TestMCPGetDiagnosePrompt(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())
	session := connectMCP(t, ts.URL, "viewer-token")

	res, err := session.GetPrompt(context.Background(), &mcp.GetPromptParams{
		Name:      "liveforge_diagnose_stream",
		Arguments: map[string]string{"stream_key": "live/demo"},
	})
	if err != nil {
		t.Fatalf("get prompt: %v", err)
	}
	text := mcpPromptText(t, res)
	for _, want := range []string{"live/demo", "liveforge_get_stream", "liveforge_get_transcript", "liveforge_list_analyze_sessions", "liveforge_list_moderation_reviews", "liveforge_list_captures", "liveforge_server_info"} {
		if !strings.Contains(text, want) {
			t.Errorf("diagnose prompt does not mention %q", want)
		}
	}

	_, err = session.GetPrompt(context.Background(), &mcp.GetPromptParams{
		Name:      "liveforge_diagnose_stream",
		Arguments: map[string]string{"stream_key": "   "},
	})
	if err == nil {
		t.Fatal("expected an error when stream_key is blank")
	}
	if !strings.Contains(err.Error(), "stream_key argument is required") {
		t.Fatalf("unexpected error for missing stream_key: %v", err)
	}
}

func TestMCPGetModerationPrompt(t *testing.T) {
	ts, _, _ := newMCPTestServer(t, mcpTestAuthConfig())
	session := connectMCP(t, ts.URL, "viewer-token")

	cases := []struct {
		name      string
		arguments map[string]string
		want      []string
	}{
		{name: "whole queue", arguments: nil, want: []string{`status "open"`, "liveforge_review_moderation_hit"}},
		{name: "stream filter", arguments: map[string]string{"stream_key": "live/demo"}, want: []string{`stream_key "live/demo"`, `status "open"`}},
		{name: "single hit", arguments: map[string]string{"hit_id": "hit-42"}, want: []string{`moderation hit "hit-42"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := session.GetPrompt(context.Background(), &mcp.GetPromptParams{
				Name:      "liveforge_moderation_review",
				Arguments: tc.arguments,
			})
			if err != nil {
				t.Fatalf("get prompt: %v", err)
			}
			text := mcpPromptText(t, res)
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("moderation prompt does not contain %q: %s", want, text)
				}
			}
		})
	}
}
