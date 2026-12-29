package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/im-pingo/liveforge/config"
)

const (
	moderationConcurrency   = 32
	moderationResponseLimit = 16 << 10
)

// moderationRequest is posted to chat.moderation.endpoint for every viewer
// message before it is broadcast.
type moderationRequest struct {
	StreamKey string `json:"stream_key"`
	Name      string `json:"name"`
	Text      string `json:"text"`
}

// moderationResponse is the classifier verdict. action is allow, block, or
// redact; redact replaces the message text with text.
type moderationResponse struct {
	Action string `json:"action"`
	Text   string `json:"text"`
	Reason string `json:"reason"`
}

// moderate applies the optional external classifier. It returns the text to
// publish and whether the message may be published. Classifier failures follow
// chat.moderation.fail_open.
func (m *Module) moderate(ctx context.Context, cfg *config.ChatConfig, streamKey, name, text string) (string, bool) {
	endpoint := strings.TrimSpace(cfg.Moderation.Endpoint)
	if endpoint == "" {
		return text, true
	}
	select {
	case m.moderationSlots <- struct{}{}:
		defer func() { <-m.moderationSlots }()
	default:
		m.moderationErrors.Add(1)
		m.setLastError(fmt.Errorf("moderation concurrency limit reached"))
		return text, cfg.Moderation.FailOpen
	}
	verdict, err := m.callModeration(ctx, endpoint, cfg, moderationRequest{StreamKey: streamKey, Name: name, Text: text})
	if err != nil {
		m.moderationErrors.Add(1)
		m.setLastError(fmt.Errorf("moderation: %w", err))
		return text, cfg.Moderation.FailOpen
	}
	switch strings.ToLower(strings.TrimSpace(verdict.Action)) {
	case "", "allow":
		return text, true
	case "block":
		return "", false
	case "redact":
		replacement, ok := cleanText(verdict.Text)
		if !ok || replacement == "" {
			return "", false
		}
		m.redactedMessages.Add(1)
		return truncateBytes(replacement, cfg.MaxMessageBytes), true
	default:
		m.moderationErrors.Add(1)
		m.setLastError(fmt.Errorf("moderation returned unknown action %q", truncateBytes(verdict.Action, 32)))
		return text, cfg.Moderation.FailOpen
	}
}

func (m *Module) callModeration(ctx context.Context, endpoint string, cfg *config.ChatConfig, body moderationRequest) (moderationResponse, error) {
	var verdict moderationResponse
	payload, err := json.Marshal(body)
	if err != nil {
		return verdict, err
	}
	timeout := cfg.Moderation.Timeout
	if timeout <= 0 {
		timeout = defaultModerationTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return verdict, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return verdict, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, moderationResponseLimit))
		return verdict, fmt.Errorf("classifier returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, moderationResponseLimit+1))
	if err != nil {
		return verdict, err
	}
	if len(data) > moderationResponseLimit {
		return verdict, fmt.Errorf("classifier response exceeds %d bytes", moderationResponseLimit)
	}
	if err := json.Unmarshal(data, &verdict); err != nil {
		return verdict, fmt.Errorf("classifier response is not JSON")
	}
	return verdict, nil
}
