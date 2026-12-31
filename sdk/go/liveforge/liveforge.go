// Package liveforge is the official Go client for the LiveForge management
// API, viewer token minting, QoE reporting, and webhook signature checks.
package liveforge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Version is the client library version.
const Version = "1.0.0"

const (
	defaultHTTPTimeout = 15 * time.Second
	maxResponseBytes   = 4 << 20
)

// ErrStreamKeyRequired is returned when an operation needs a stream key.
var ErrStreamKeyRequired = errors.New("liveforge: stream key is required")

// Client calls a LiveForge server.
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
	Token      string
}

// NewClient creates a client rooted at baseURL, for example http://localhost:8090.
func NewClient(baseURL string) *Client {
	return &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		HTTPClient: &http.Client{Timeout: defaultHTTPTimeout},
	}
}

// WithToken returns a copy of the client that sends the given management API
// bearer token on each request.
func (c *Client) WithToken(token string) *Client {
	clone := *c
	clone.Token = token
	return &clone
}

// APIError is returned when the server answers with a non-zero code.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("liveforge: HTTP %d: %s", e.StatusCode, e.Message)
}

// envelope is the {code, message, data} wrapper used by core management
// endpoints. Module endpoints such as chat return plain JSON objects and
// report errors as {"error": "..."}.
type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
}

// isEnvelope reports whether payload is a {code, message, ...} wrapper.
func isEnvelope(payload []byte) bool {
	var probe map[string]json.RawMessage
	if json.Unmarshal(payload, &probe) != nil {
		return false
	}
	_, hasCode := probe["code"]
	_, hasMessage := probe["message"]
	return hasCode && hasMessage
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	target := strings.TrimRight(c.BaseURL, "/") + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("liveforge: encode request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("liveforge: read response: %w", err)
	}
	var env envelope
	parsed := len(payload) > 0 && json.Unmarshal(payload, &env) == nil
	if resp.StatusCode >= 400 {
		message := resp.Status
		switch {
		case parsed && env.Message != "":
			message = env.Message
		case parsed && env.Error != "":
			message = env.Error
		}
		return &APIError{StatusCode: resp.StatusCode, Message: message}
	}
	if !parsed {
		if len(payload) == 0 {
			return nil
		}
		return fmt.Errorf("liveforge: decode response: unexpected body")
	}
	if !isEnvelope(payload) {
		if out != nil {
			if err := json.Unmarshal(payload, out); err != nil {
				return fmt.Errorf("liveforge: decode response: %w", err)
			}
		}
		return nil
	}
	if env.Code != 0 {
		return &APIError{StatusCode: resp.StatusCode, Message: env.Message}
	}
	if out != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("liveforge: decode response data: %w", err)
		}
	}
	return nil
}

func escapedStreamPath(streamKey string) string {
	segments := strings.Split(streamKey, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

// Health checks GET /api/v1/server/health and returns the reported status.
func (c *Client) Health(ctx context.Context) (string, error) {
	var health struct {
		Status string `json:"status"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/server/health", nil, nil, &health); err != nil {
		return "", err
	}
	return health.Status, nil
}

// ServerCapabilities reports optional features enabled in the server process.
type ServerCapabilities struct {
	AudioTranscoding bool `json:"audio_transcoding"`
}

// ServerInfo mirrors GET /api/v1/server/info.
type ServerInfo struct {
	Version         string             `json:"version"`
	UptimeSec       int64              `json:"uptime_sec"`
	Modules         []string           `json:"modules"`
	Endpoints       map[string]string  `json:"endpoints,omitempty"`
	EndpointSchemes map[string]string  `json:"endpoint_schemes,omitempty"`
	Capabilities    ServerCapabilities `json:"capabilities"`
}

// ServerInfo returns GET /api/v1/server/info.
func (c *Client) ServerInfo(ctx context.Context) (*ServerInfo, error) {
	var info ServerInfo
	if err := c.do(ctx, http.MethodGet, "/api/v1/server/info", nil, nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// StreamStats mirrors the per-stream stats object.
type StreamStats struct {
	BytesIn     int64   `json:"bytes_in"`
	VideoFrames int64   `json:"video_frames"`
	AudioFrames int64   `json:"audio_frames"`
	UptimeSec   int64   `json:"uptime_sec"`
	BitrateKbps int64   `json:"bitrate_kbps"`
	FPS         float64 `json:"fps"`
}

// StreamInfo mirrors one stream in GET /api/v1/streams and /api/v1/streams/{key}.
type StreamInfo struct {
	Key             string         `json:"key"`
	State           string         `json:"state"`
	Publisher       string         `json:"publisher"`
	VideoCodec      string         `json:"video_codec"`
	AudioCodec      string         `json:"audio_codec"`
	Subscribers     map[string]int `json:"subscribers"`
	Stats           *StreamStats   `json:"stats,omitempty"`
	SimulcastLayers []string       `json:"simulcast_layers,omitempty"`
}

// ListStreams returns GET /api/v1/streams.
func (c *Client) ListStreams(ctx context.Context) ([]StreamInfo, error) {
	var resp struct {
		Streams []StreamInfo `json:"streams"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/streams", nil, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Streams, nil
}

// GetStream returns GET /api/v1/streams/{streamKey}.
func (c *Client) GetStream(ctx context.Context, streamKey string) (*StreamInfo, error) {
	if streamKey == "" {
		return nil, ErrStreamKeyRequired
	}
	var info StreamInfo
	if err := c.do(ctx, http.MethodGet, "/api/v1/streams/"+escapedStreamPath(streamKey), nil, nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// WatchToken is a viewer subscribe token minted by POST /api/v1/watch/tokens.
type WatchToken struct {
	Token     string `json:"token"`
	StreamKey string `json:"stream_key"`
	Action    string `json:"action"`
	ExpiresAt string `json:"expires_at"`
	ExpiresIn int64  `json:"expires_in"`
}

// CreateWatchToken mints a subscribe token for streamKey. A ttlSeconds of 0
// uses the server default of one hour; the server accepts 30 to 86400 seconds.
func (c *Client) CreateWatchToken(ctx context.Context, streamKey string, ttlSeconds int64) (*WatchToken, error) {
	if streamKey == "" {
		return nil, ErrStreamKeyRequired
	}
	body := struct {
		StreamKey  string `json:"stream_key"`
		TTLSeconds int64  `json:"ttl_seconds,omitempty"`
	}{StreamKey: streamKey, TTLSeconds: ttlSeconds}
	var token WatchToken
	if err := c.do(ctx, http.MethodPost, "/api/v1/watch/tokens", nil, body, &token); err != nil {
		return nil, err
	}
	return &token, nil
}

// ChatToken is a viewer chat token minted by POST /api/v1/chat/tokens. It has
// the same shape as a watch token, with action "chat".
type ChatToken = WatchToken

// CreateChatToken mints a chat token for streamKey when chat.access is
// "signed". A ttlSeconds of 0 uses the server default of one hour.
func (c *Client) CreateChatToken(ctx context.Context, streamKey string, ttlSeconds int64) (*ChatToken, error) {
	if streamKey == "" {
		return nil, ErrStreamKeyRequired
	}
	body := struct {
		StreamKey  string `json:"stream_key"`
		TTLSeconds int64  `json:"ttl_seconds,omitempty"`
	}{StreamKey: streamKey, TTLSeconds: ttlSeconds}
	var token ChatToken
	if err := c.do(ctx, http.MethodPost, "/api/v1/chat/tokens", nil, body, &token); err != nil {
		return nil, err
	}
	return &token, nil
}

// ChatPost is a bot or system message posted to a stream's chat room.
type ChatPost struct {
	Text string `json:"text"`
	Name string `json:"name,omitempty"`
	// Kind is "bot" (default) or "system".
	Kind string `json:"kind,omitempty"`
}

// ChatMessage is one message in a stream's chat room.
type ChatMessage struct {
	ID        string `json:"id"`
	StreamKey string `json:"stream_key"`
	Kind      string `json:"kind"`
	Name      string `json:"name,omitempty"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

// PostChatMessage broadcasts a bot or system message to streamKey's chat room
// (permission chat:write).
func (c *Client) PostChatMessage(ctx context.Context, streamKey string, post ChatPost) (*ChatMessage, error) {
	if streamKey == "" {
		return nil, ErrStreamKeyRequired
	}
	var msg ChatMessage
	if err := c.do(ctx, http.MethodPost, "/api/v1/chat/streams/"+escapedStreamPath(streamKey), nil, post, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

// PlaybackOptions customizes a watch or embed URL.
type PlaybackOptions struct {
	Token    string
	Layer    string
	Protocol string
}

func (o PlaybackOptions) encode() string {
	values := url.Values{}
	if o.Token != "" {
		values.Set("token", o.Token)
	}
	if o.Layer != "" {
		values.Set("layer", o.Layer)
	}
	if o.Protocol != "" {
		values.Set("protocol", o.Protocol)
	}
	if len(values) == 0 {
		return ""
	}
	return "?" + values.Encode()
}

// WatchURL returns the /watch page URL for a stream on this server.
func (c *Client) WatchURL(streamKey string, opts PlaybackOptions) string {
	return strings.TrimRight(c.BaseURL, "/") + "/watch/" + escapedStreamPath(streamKey) + opts.encode()
}

// EmbedURL returns the /embed page URL for an iframe.
func (c *Client) EmbedURL(streamKey string, opts PlaybackOptions) string {
	return strings.TrimRight(c.BaseURL, "/") + "/embed/" + escapedStreamPath(streamKey) + opts.encode()
}

// QoEReport is one viewer quality beacon sent to POST /api/v1/qoe.
type QoEReport struct {
	StreamKey  string `json:"stream_key"`
	SessionID  string `json:"session_id"`
	Protocol   string `json:"protocol,omitempty"`
	Event      string `json:"event"`
	StartupMs  int64  `json:"startup_ms,omitempty"`
	RebufferMs int64  `json:"rebuffer_ms,omitempty"`
	StallCount int64  `json:"stall_count,omitempty"`
	LatencyMs  int64  `json:"latency_ms,omitempty"`
	WatchedMs  int64  `json:"watched_ms,omitempty"`
	Resolution string `json:"resolution,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ReportQoE sends one QoE beacon to POST /api/v1/qoe. The endpoint is public
// so a custom player can report without a management token.
func (c *Client) ReportQoE(ctx context.Context, report QoEReport) error {
	if report.StreamKey == "" || report.SessionID == "" || report.Event == "" {
		return errors.New("liveforge: report requires stream_key, session_id, and event")
	}
	return c.do(ctx, http.MethodPost, "/api/v1/qoe", nil, report, nil)
}

// QoEStreamSummary mirrors one stream aggregate in GET /api/v1/qoe/summary.
type QoEStreamSummary struct {
	StreamKey       string         `json:"stream_key"`
	Sessions        int            `json:"sessions"`
	ActiveSessions  int            `json:"active_sessions"`
	FirstFrames     int            `json:"first_frames"`
	FirstFrameRate  float64        `json:"first_frame_rate"`
	StartupMsAvg    float64        `json:"startup_ms_avg"`
	RebufferMsTotal int64          `json:"rebuffer_ms_total"`
	StallCount      int64          `json:"stall_count"`
	RebufferRatio   float64        `json:"rebuffer_ratio"`
	Errors          int            `json:"errors"`
	LatencyMsAvg    float64        `json:"latency_ms_avg"`
	WatchMsTotal    int64          `json:"watch_ms_total"`
	Protocols       map[string]int `json:"protocols,omitempty"`
	LastUpdate      time.Time      `json:"last_update"`
}

// QoESummary mirrors GET /api/v1/qoe/summary.
type QoESummary struct {
	TotalReports uint64             `json:"total_reports"`
	Streams      []QoEStreamSummary `json:"streams"`
}

// QoESummary returns GET /api/v1/qoe/summary. An empty streamKey returns all
// streams.
func (c *Client) QoESummary(ctx context.Context, streamKey string) (*QoESummary, error) {
	query := url.Values{}
	if streamKey != "" {
		query.Set("stream_key", streamKey)
	}
	var summary QoESummary
	if err := c.do(ctx, http.MethodGet, "/api/v1/qoe/summary", query, nil, &summary); err != nil {
		return nil, err
	}
	return &summary, nil
}

// VerifyWebhookSignature checks the X-Signature header value (hex HMAC-SHA256
// of the raw request body) that LiveForge sends with HTTP webhooks.
func VerifyWebhookSignature(secret string, body []byte, signature string) bool {
	if secret == "" {
		return false
	}
	provided, err := hex.DecodeString(strings.TrimSpace(signature))
	if err != nil || len(provided) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), provided)
}
