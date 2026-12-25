package gb28181

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
)

const (
	// maxTTSResponseBytes caps a synthesized audio response so a misbehaving
	// TTS backend cannot exhaust memory.
	maxTTSResponseBytes = 8 << 20
	// defaultTTSTimeout bounds a synthesis request when config leaves it zero.
	defaultTTSTimeout = 15 * time.Second
)

// ttsClient calls an OpenAI-compatible /v1/audio/speech endpoint and returns
// synthesized audio bytes with their content type.
type ttsClient struct {
	httpClient *http.Client
}

func newTTSClient() *ttsClient {
	return &ttsClient{httpClient: &http.Client{}}
}

type ttsRequest struct {
	Model          string `json:"model,omitempty"`
	Input          string `json:"input"`
	Voice          string `json:"voice,omitempty"`
	ResponseFormat string `json:"response_format"`
}

func (c *ttsClient) synthesize(ctx context.Context, cfg config.GB28181VoiceBroadcastConfig, text string) ([]byte, string, error) {
	if strings.TrimSpace(cfg.TTSURL) == "" {
		return nil, "", fmt.Errorf("%w: tts_url is not configured", ErrVoiceBroadcastTTSFailed)
	}
	timeout := cfg.TTSTimeout
	if timeout <= 0 {
		timeout = defaultTTSTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	payload, err := json.Marshal(ttsRequest{
		Model:          cfg.TTSModel,
		Input:          text,
		Voice:          cfg.TTSVoice,
		ResponseFormat: "wav",
	})
	if err != nil {
		return nil, "", fmt.Errorf("%w: encode request: %w", ErrVoiceBroadcastTTSFailed, err)
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cfg.TTSURL, bytes.NewReader(payload))
	if err != nil {
		return nil, "", fmt.Errorf("%w: build request: %w", ErrVoiceBroadcastTTSFailed, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "audio/wav, audio/pcm, audio/l16")
	if token := strings.TrimSpace(cfg.TTSToken); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := c.httpClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("%w: request failed: %w", ErrVoiceBroadcastTTSFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		message := strings.TrimSpace(string(body))
		if message != "" {
			return nil, "", fmt.Errorf("%w: backend returned %d: %s", ErrVoiceBroadcastTTSFailed, resp.StatusCode, message)
		}
		return nil, "", fmt.Errorf("%w: backend returned %d", ErrVoiceBroadcastTTSFailed, resp.StatusCode)
	}
	audio, err := io.ReadAll(io.LimitReader(resp.Body, maxTTSResponseBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("%w: read response: %w", ErrVoiceBroadcastTTSFailed, err)
	}
	if len(audio) > maxTTSResponseBytes {
		return nil, "", fmt.Errorf("%w: synthesis response exceeds %d bytes", ErrVoiceBroadcastTTSFailed, maxTTSResponseBytes)
	}
	return audio, strings.TrimSpace(resp.Header.Get("Content-Type")), nil
}
