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
)

const (
	maxResponseBytes = 1 << 20
	maxEventsPerJob  = 256
	maxEventText     = 8192
	maxEventLabels   = 32
	maxEventLabel    = 256
	maxEventData     = 8192
)

// analysisEvent is the bounded result shape returned by an external backend.
type analysisEvent struct {
	Type       string         `json:"type"`
	Text       string         `json:"text,omitempty"`
	StartMS    int64          `json:"start_ms,omitempty"`
	EndMS      int64          `json:"end_ms,omitempty"`
	Confidence float64        `json:"confidence,omitempty"`
	Labels     []string       `json:"labels,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
}

type analysisResponse struct {
	Events []analysisEvent `json:"events"`
}

// postJob sends one bounded job and returns only bounded, validated events.
func postJob(ctx context.Context, client *http.Client, cfg config.AnalyzeConfig, j *job) ([]analysisEvent, error) {
	body, err := json.Marshal(j)
	if err != nil {
		return nil, fmt.Errorf("marshal analysis job: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build analysis request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for name, value := range cfg.Headers {
		req.Header.Set(name, value)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("post analysis job: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read analysis response: %w", err)
	}
	if len(data) > maxResponseBytes {
		return nil, fmt.Errorf("analysis response exceeds %d bytes", maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("analysis backend returned HTTP %d", resp.StatusCode)
	}

	var decoded analysisResponse
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("decode analysis response: %w", err)
	}
	return boundEvents(decoded.Events), nil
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
