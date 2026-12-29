package api

import (
	"strings"
	"testing"
)

func TestConsoleAIHighlightsAndTranscriptSearchContract(t *testing.T) {
	_, script := consoleDocument(t)

	for _, fn := range []string{
		"refreshAIHighlights",
		"renderAIHighlights",
		"renderAIHighlightsStatus",
		"aiHighlightWindow",
		"searchAITranscripts",
		"renderAITranscriptSearch",
	} {
		source := consoleFunctionSource(t, script, fn)
		if strings.TrimSpace(source) == "" {
			t.Errorf("console script function %s is empty", fn)
		}
	}

	render := consoleFunctionSource(t, script, "renderAIHighlights")
	if !strings.Contains(render, "item.truncated") || !strings.Contains(render, `consoleText("Truncated")`) {
		t.Error("renderAIHighlights should mark truncated highlight clips")
	}

	refresh := consoleFunctionSource(t, script, "refreshAIHighlights")
	for _, fragment := range []string{"/api/v1/highlights/status", "/api/v1/highlights", "stream_key", "state", "limit: 20"} {
		if !strings.Contains(refresh, fragment) {
			t.Errorf("refreshAIHighlights is missing %q", fragment)
		}
	}
	search := consoleFunctionSource(t, script, "searchAITranscripts")
	for _, fragment := range []string{"/api/v1/transcripts/search", "q: query", "limit: 50"} {
		if !strings.Contains(search, fragment) {
			t.Errorf("searchAITranscripts is missing %q", fragment)
		}
	}

	workspace := consoleFunctionSource(t, script, "refreshAIWorkspace")
	for _, fn := range []string{"refreshAIHighlights(signal)", "refreshAICaptures(signal)", "loadAITranscript(signal, false)"} {
		if !strings.Contains(workspace, fn) {
			t.Errorf("refreshAIWorkspace is missing %s", fn)
		}
	}
	initialize := consoleFunctionSource(t, script, "initializeConsoleAI")
	for _, fragment := range []string{`"ai-highlights-filter"`, `"ai-transcript-search-form"`, "searchAITranscripts(event)"} {
		if !strings.Contains(initialize, fragment) {
			t.Errorf("initializeConsoleAI is missing %q", fragment)
		}
	}

	dictionary := consoleLanguageDictionary(t)
	for _, key := range []string{
		"Automatic highlights", "Triggered", "Ready / failed", "Queued / active", "Skipped / dropped",
		"Highlight module", "Trigger events", "Clip mode", "Stream pattern", "Stream key filter",
		"Highlight stream key filter", "Highlight state filter", "All states", "pending", "ready", "failed",
		"Load highlights", "Event", "No highlights", "Search transcripts", "Search text across streams",
		"Transcript search query", "Search", "Enter a search term to search every retained transcript",
		"DVR rewind with live fallback", "Live clip", "all", "Truncated",
		"Showing {shown} of {total} matches for {query}.",
		"{total} match(es) for {query}.",
		"No matches for {query}.",
	} {
		if dictionary[key] == "" {
			t.Errorf("zh-CN dictionary is missing key %q", key)
		}
	}
}
