package liveforge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func writeEnvelope(t *testing.T, w http.ResponseWriter, data any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{"code": 0, "message": "ok", "data": data}); err != nil {
		t.Errorf("encode envelope: %v", err)
	}
}

func TestClientHealthInfoAndStreams(t *testing.T) {
	var sawAuth []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = append(sawAuth, r.Header.Get("Authorization"))
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/server/health":
			writeEnvelope(t, w, map[string]string{"status": "healthy"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/server/info":
			writeEnvelope(t, w, map[string]any{
				"version": "0.1.0", "uptime_sec": 12, "modules": []string{"api"},
				"endpoints": map[string]string{"http": ":8080"}, "capabilities": map[string]bool{"audio_transcoding": true},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/streams":
			writeEnvelope(t, w, map[string]any{"streams": []map[string]any{
				{"key": "live/demo", "state": "publishing", "simulcast_layers": []string{"h", "m", "l"}},
			}})
		case r.Method == http.MethodGet && r.URL.EscapedPath() == "/api/v1/streams/live/a%20b":
			writeEnvelope(t, w, map[string]any{"key": "live/a b", "state": "publishing"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL + "/").WithToken("view-token")
	ctx := context.Background()

	status, err := client.Health(ctx)
	if err != nil || status != "healthy" {
		t.Fatalf("Health = %q, %v", status, err)
	}
	info, err := client.ServerInfo(ctx)
	if err != nil {
		t.Fatalf("ServerInfo: %v", err)
	}
	if info.Version != "0.1.0" || info.UptimeSec != 12 || !info.Capabilities.AudioTranscoding || info.Endpoints["http"] != ":8080" {
		t.Fatalf("ServerInfo = %+v", info)
	}
	streams, err := client.ListStreams(ctx)
	if err != nil {
		t.Fatalf("ListStreams: %v", err)
	}
	if len(streams) != 1 || streams[0].Key != "live/demo" || len(streams[0].SimulcastLayers) != 3 {
		t.Fatalf("ListStreams = %+v", streams)
	}
	detail, err := client.GetStream(ctx, "live/a b")
	if err != nil || detail.Key != "live/a b" {
		t.Fatalf("GetStream = %+v, %v", detail, err)
	}
	if _, err := client.GetStream(ctx, ""); !errors.Is(err, ErrStreamKeyRequired) {
		t.Fatalf("GetStream empty key err = %v", err)
	}
	for _, got := range sawAuth {
		if got != "Bearer view-token" {
			t.Fatalf("Authorization header = %q, want Bearer view-token", got)
		}
	}
}

func TestClientErrorsUseAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 401, "message": "unauthorized"})
	}))
	defer server.Close()

	client := NewClient(server.URL)
	_, err := client.ListStreams(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if apiErr.StatusCode != http.StatusUnauthorized || apiErr.Message != "unauthorized" {
		t.Fatalf("APIError = %+v", apiErr)
	}
}

func TestClientCreateWatchToken(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/watch/tokens" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Errorf("decode body: %v", err)
		}
		gotBody = decoded
		writeEnvelope(t, w, map[string]any{
			"token": "a.b.c", "stream_key": "live/demo", "action": "subscribe",
			"expires_at": "2026-12-29T15:00:00Z", "expires_in": 900,
		})
	}))
	defer server.Close()

	client := NewClient(server.URL)
	token, err := client.CreateWatchToken(context.Background(), "live/demo", 900)
	if err != nil {
		t.Fatalf("CreateWatchToken: %v", err)
	}
	if token.Token != "a.b.c" || token.ExpiresIn != 900 || token.Action != "subscribe" {
		t.Fatalf("token = %+v", token)
	}
	if gotBody["stream_key"] != "live/demo" || gotBody["ttl_seconds"] != float64(900) {
		t.Fatalf("request body = %+v", gotBody)
	}
	if _, err := client.CreateWatchToken(context.Background(), "live/demo", 0); err != nil {
		t.Fatalf("default ttl: %v", err)
	}
	if _, ok := gotBody["ttl_seconds"]; ok {
		t.Fatalf("ttl_seconds should be omitted when zero, body = %+v", gotBody)
	}
}

func TestClientQoEReportAndSummary(t *testing.T) {
	var gotReport map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/qoe":
			raw, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(raw, &gotReport); err != nil {
				t.Errorf("decode report: %v", err)
			}
			writeEnvelope(t, w, map[string]bool{"accepted": true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/qoe/summary":
			if r.URL.Query().Get("stream_key") != "live/demo" {
				t.Errorf("stream_key query = %q", r.URL.Query().Get("stream_key"))
			}
			writeEnvelope(t, w, map[string]any{
				"total_reports": 3,
				"streams": []map[string]any{{
					"stream_key": "live/demo", "sessions": 2, "first_frames": 2, "first_frame_rate": 1,
					"startup_ms_avg": 650, "rebuffer_ms_total": 3000, "stall_count": 3, "rebuffer_ratio": 0.3,
					"errors": 1, "latency_ms_avg": 80, "watch_ms_total": 7000, "protocols": map[string]int{"hls": 2},
					"last_update": "2026-12-29T15:00:00Z",
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL)
	ctx := context.Background()
	err := client.ReportQoE(ctx, QoEReport{StreamKey: "live/demo", SessionID: "s1", Protocol: "hls", Event: "first_frame", StartupMs: 500})
	if err != nil {
		t.Fatalf("ReportQoE: %v", err)
	}
	if gotReport["event"] != "first_frame" || gotReport["startup_ms"] != float64(500) {
		t.Fatalf("report = %+v", gotReport)
	}
	if err := client.ReportQoE(ctx, QoEReport{StreamKey: "live/demo"}); err == nil {
		t.Fatal("expected validation error for empty session_id and event")
	}
	summary, err := client.QoESummary(ctx, "live/demo")
	if err != nil {
		t.Fatalf("QoESummary: %v", err)
	}
	if summary.TotalReports != 3 || len(summary.Streams) != 1 || summary.Streams[0].StartupMsAvg != 650 || summary.Streams[0].Protocols["hls"] != 2 {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestClientWatchAndEmbedURL(t *testing.T) {
	client := NewClient("http://localhost:8090/")
	if got := client.WatchURL("live/demo", PlaybackOptions{}); got != "http://localhost:8090/watch/live/demo" {
		t.Fatalf("WatchURL = %q", got)
	}
	if got := client.EmbedURL("live/a b/c", PlaybackOptions{Token: "t k", Layer: "h", Protocol: "hls"}); got != "http://localhost:8090/embed/live/a%20b/c?layer=h&protocol=hls&token=t+k" {
		t.Fatalf("EmbedURL = %q", got)
	}
}

func TestVerifyWebhookSignature(t *testing.T) {
	body := []byte(`{"event":"stream.publish","stream_key":"live/demo"}`)
	mac := hmac.New(sha256.New, []byte("webhook-secret"))
	mac.Write(body)
	signature := hex.EncodeToString(mac.Sum(nil))

	if !VerifyWebhookSignature("webhook-secret", body, signature) {
		t.Fatal("valid signature rejected")
	}
	if VerifyWebhookSignature("wrong-secret", body, signature) {
		t.Fatal("wrong secret accepted")
	}
	if VerifyWebhookSignature("webhook-secret", []byte(`{"tampered":true}`), signature) {
		t.Fatal("tampered body accepted")
	}
	if VerifyWebhookSignature("webhook-secret", body, "not-hex") {
		t.Fatal("malformed signature accepted")
	}
	if !VerifyWebhookSignature("webhook-secret", body, strings.ToUpper(signature)) {
		t.Fatal("uppercase hex should decode to the same signature bytes")
	}
	if VerifyWebhookSignature("webhook-secret", body, signature[:len(signature)-2]) {
		t.Fatal("truncated signature accepted")
	}
	if VerifyWebhookSignature("", body, signature) {
		t.Fatal("empty secret accepted")
	}
}

func TestClientChatHelpersDecodePlainJSON(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.EscapedPath())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/chat/tokens":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": "c.h.t", "stream_key": "live/demo", "action": "chat",
				"expires_at": "2026-12-29T15:00:00Z", "expires_in": 600,
			})
		case "/api/v1/chat/streams/live/my show":
			var post ChatPost
			if err := json.NewDecoder(r.Body).Decode(&post); err != nil || post.Text != "hello" || post.Kind != "system" {
				t.Errorf("post body = %+v err = %v", post, err)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "msg_0011223344556677", "stream_key": "live/my show", "kind": "system",
				"text": "hello", "created_at": "2026-12-29T15:00:00Z",
			})
		default:
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "chat is not enabled for this stream"})
		}
	}))
	defer server.Close()

	client := NewClient(server.URL)
	token, err := client.CreateChatToken(context.Background(), "live/demo", 600)
	if err != nil || token.Token != "c.h.t" || token.Action != "chat" || token.ExpiresIn != 600 {
		t.Fatalf("CreateChatToken = %+v, %v", token, err)
	}
	msg, err := client.PostChatMessage(context.Background(), "live/my show", ChatPost{Text: "hello", Kind: "system"})
	if err != nil || msg.ID != "msg_0011223344556677" || msg.Kind != "system" {
		t.Fatalf("PostChatMessage = %+v, %v", msg, err)
	}
	if paths[1] != "POST /api/v1/chat/streams/live/my%20show" {
		t.Fatalf("paths = %v", paths)
	}
	_, err = client.PostChatMessage(context.Background(), "other/demo", ChatPost{Text: "x"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden || apiErr.Message != "chat is not enabled for this stream" {
		t.Fatalf("error = %v", err)
	}
	if _, err := client.CreateChatToken(context.Background(), "", 0); !errors.Is(err, ErrStreamKeyRequired) {
		t.Fatalf("empty key = %v", err)
	}
}
