package analyze

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/genai"
)

const (
	maxResponseBytes = 1 << 20
	maxEventsPerJob  = 256
	maxEventText     = 8192
	maxEventLabels   = 32
	maxEventLabel    = 256
	maxEventData     = 8192
)

// analysisEvent is the bounded event contract shared with event consumers.
type analysisEvent = core.AnalysisEvent

type analysisResponse struct {
	Events []analysisEvent `json:"events"`
	GenAI  json.RawMessage `json:"gen_ai,omitempty"`
}

// postJob sends one bounded job and returns only bounded, validated events.
// The optional gen_ai usage block is decoded leniently and reported alongside
// the events; a malformed block never fails the job.
func postJob(ctx context.Context, client *http.Client, cfg config.AnalyzeConfig, j *job) ([]analysisEvent, genai.Usage, bool, error) {
	body, err := json.Marshal(j)
	if err != nil {
		return nil, genai.Usage{}, false, fmt.Errorf("marshal analysis job: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, genai.Usage{}, false, fmt.Errorf("build analysis request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for name, value := range cfg.Headers {
		req.Header.Set(name, value)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, genai.Usage{}, false, fmt.Errorf("post analysis job: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, genai.Usage{}, false, fmt.Errorf("read analysis response: %w", err)
	}
	if len(data) > maxResponseBytes {
		return nil, genai.Usage{}, false, fmt.Errorf("analysis response exceeds %d bytes", maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, genai.Usage{}, false, fmt.Errorf("analysis backend returned HTTP %d", resp.StatusCode)
	}

	var decoded analysisResponse
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, genai.Usage{}, false, fmt.Errorf("decode analysis response: %w", err)
	}
	usage, ok := genai.Parse(decoded.GenAI)
	return boundEvents(decoded.Events), usage, ok, nil
}

// boundEvents keeps emitted events and their fields bounded so a backend
// cannot enlarge the event bus or a notification payload without limit.
func boundEvents(in []analysisEvent) []analysisEvent {
	if len(in) > maxEventsPerJob {
		in = in[:maxEventsPerJob]
	}
	out := make([]analysisEvent, 0, len(in))
	for _, event := range in {
		event.Type = truncateRunes(strings.TrimSpace(event.Type), 64)
		if event.Type == "" {
			continue
		}
		event.Text = truncateRunes(event.Text, maxEventText)
		if len(event.Labels) > maxEventLabels {
			event.Labels = event.Labels[:maxEventLabels]
		}
		for i, label := range event.Labels {
			event.Labels[i] = truncateRunes(label, maxEventLabel)
		}
		if len(event.Data) > 0 {
			raw, err := json.Marshal(event.Data)
			if err != nil || len(raw) > maxEventData {
				event.Data = nil
			}
		}
		out = append(out, event)
	}
	return out
}

func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}
