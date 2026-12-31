package chat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const testWait = 3 * time.Second

type chatHarness struct {
	t      *testing.T
	server *core.Server
	module *Module
	http   *httptest.Server
}

// newChatHarness starts a server with the chat module and serves its
// registered handlers directly, without the management auth middleware.
func newChatHarness(t *testing.T, mutate func(*config.ChatConfig), extra ...core.Module) *chatHarness {
	t.Helper()
	full := config.Defaults()
	full.Chat.Enabled = true
	if mutate != nil {
		mutate(&full.Chat)
	}
	if err := config.ValidateChatConfig(full.Chat); err != nil {
		t.Fatalf("invalid test config: %v", err)
	}
	s := core.NewServer(full)
	for _, module := range extra {
		s.RegisterModule(module)
	}
	m := NewModule()
	s.RegisterModule(m)
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	for pattern, handler := range s.APIHandlers() {
		mux.Handle(pattern, handler)
	}
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		ts.Close()
		s.Shutdown()
	})
	return &chatHarness{t: t, server: s, module: m, http: ts}
}

func (h *chatHarness) wsURL(path string) string {
	return "ws" + strings.TrimPrefix(h.http.URL, "http") + path
}

// dial connects a viewer and returns the connection with its welcome frame.
func (h *chatHarness) dial(path string) (*websocket.Conn, map[string]any) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, h.wsURL(path), nil) //nolint:bodyclose // coder/websocket Dial closes the response body.
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		h.t.Fatalf("dial %s: %v (status %d)", path, err, status)
	}
	h.t.Cleanup(func() { _ = conn.CloseNow() })
	conn.SetReadLimit(1 << 20)
	welcome := readEvent(h.t, conn)
	if welcome["type"] != "welcome" {
		h.t.Fatalf("first frame = %+v, want welcome", welcome)
	}
	return conn, welcome
}

// dialStatus attempts a connection that the server is expected to refuse.
func (h *chatHarness) dialStatus(path string, header http.Header) int {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, h.wsURL(path), &websocket.DialOptions{HTTPHeader: header}) //nolint:bodyclose // coder/websocket Dial closes the response body.
	if err == nil {
		_ = conn.CloseNow()
		h.t.Fatalf("dial %s unexpectedly succeeded", path)
	}
	if resp == nil {
		h.t.Fatalf("dial %s: no response: %v", path, err)
	}
	return resp.StatusCode
}

func (h *chatHarness) request(method, path, body string) (int, map[string]any) {
	h.t.Helper()
	req, err := http.NewRequest(method, h.http.URL+path, strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.http.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var payload map[string]any
	if len(data) > 0 {
		if err := json.Unmarshal(data, &payload); err != nil {
			h.t.Fatalf("%s %s: invalid JSON %q", method, path, data)
		}
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		h.t.Fatalf("%s %s: Cache-Control = %q", method, path, resp.Header.Get("Cache-Control"))
	}
	return resp.StatusCode, payload
}

func readEvent(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var event map[string]any
	if err := json.Unmarshal(data, &event); err != nil {
		t.Fatalf("invalid frame %q: %v", data, err)
	}
	return event
}

// readEventType skips frames until one of the wanted type arrives.
func readEventType(t *testing.T, conn *websocket.Conn, want string) map[string]any {
	t.Helper()
	for i := 0; i < 16; i++ {
		if event := readEvent(t, conn); event["type"] == want {
			return event
		}
	}
	t.Fatalf("no %q frame received", want)
	return nil
}

func send(t *testing.T, conn *websocket.Conn, frame map[string]any) {
	t.Helper()
	data, _ := json.Marshal(frame)
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func messageOf(t *testing.T, event map[string]any) map[string]any {
	t.Helper()
	msg, ok := event["message"].(map[string]any)
	if !ok {
		t.Fatalf("event has no message: %+v", event)
	}
	return msg
}

func TestChatBroadcastHistoryAndEvent(t *testing.T) {
	h := newChatHarness(t, nil)
	events := make(chan *core.EventContext, 4)
	h.server.GetEventBus().Register(core.HookRegistration{
		Event: core.EventChatMessage, Mode: core.HookAsync, Priority: 10, Consumer: "test-chat",
		Handler: func(ctx *core.EventContext) error {
			events <- ctx
			return nil
		},
	})

	alice, welcome := h.dial("/chat/live/demo?name=alice")
	if welcome["name"] != "alice" || welcome["stream_key"] != "live/demo" || welcome["viewers"] != float64(1) {
		t.Fatalf("welcome = %+v", welcome)
	}
	limits, _ := welcome["limits"].(map[string]any)
	if limits["max_message_bytes"] != float64(500) || limits["burst"] != float64(5) {
		t.Fatalf("limits = %+v", limits)
	}
	bob, _ := h.dial("/chat/live/demo")

	send(t, alice, map[string]any{"type": "message", "text": "  hello\neveryone  "})
	for _, conn := range []*websocket.Conn{alice, bob} {
		msg := messageOf(t, readEventType(t, conn, "message"))
		if msg["text"] != "hello everyone" || msg["name"] != "alice" || msg["kind"] != KindChat ||
			!strings.HasPrefix(msg["id"].(string), messageIDPrefix) {
			t.Fatalf("message = %+v", msg)
		}
	}

	select {
	case ctx := <-events:
		if ctx.StreamKey != "live/demo" || ctx.Protocol != "chat" || ctx.Extra["text"] != "hello everyone" ||
			ctx.Extra["name"] != "alice" || ctx.Extra["kind"] != KindChat {
			t.Fatalf("event = %+v", ctx)
		}
	case <-time.After(testWait):
		t.Fatal("chat message event was not emitted")
	}

	// A late joiner receives the retained history in its welcome frame.
	_, late := h.dial("/chat/live/demo?name=carol")
	history, _ := late["history"].([]any)
	if len(history) != 1 || late["viewers"] != float64(3) {
		t.Fatalf("late welcome = %+v", late)
	}

	code, view := h.request(http.MethodGet, "/api/v1/chat/streams/live/demo?limit=10", "")
	if code != http.StatusOK || view["viewers"] != float64(3) || len(view["messages"].([]any)) != 1 {
		t.Fatalf("view = %d %+v", code, view)
	}
	if st := h.module.status(); st.Accepted != 1 || st.Rooms != 1 || st.Clients != 3 {
		t.Fatalf("status = %+v", st)
	}
}

func TestChatRateLimitAndValidation(t *testing.T) {
	h := newChatHarness(t, func(c *config.ChatConfig) {
		c.RateLimit = 0.01
		c.Burst = 1
		c.MaxMessageBytes = 16
	})
	conn, _ := h.dial("/chat/live/demo")

	send(t, conn, map[string]any{"type": "message", "text": "first"})
	readEventType(t, conn, "message")
	send(t, conn, map[string]any{"type": "message", "text": "second"})
	if event := readEventType(t, conn, "error"); !strings.Contains(event["error"].(string), "rate limited") {
		t.Fatalf("error = %+v", event)
	}
	if h.module.rateLimited.Load() != 1 {
		t.Fatalf("rate limited = %d", h.module.rateLimited.Load())
	}

	h2 := newChatHarness(t, func(c *config.ChatConfig) { c.MaxMessageBytes = 8 })
	conn2, _ := h2.dial("/chat/live/demo")
	send(t, conn2, map[string]any{"type": "message", "text": "this is far too long"})
	if event := readEventType(t, conn2, "error"); !strings.Contains(event["error"].(string), "exceeds 8 bytes") {
		t.Fatalf("error = %+v", event)
	}
	send(t, conn2, map[string]any{"type": "message", "text": "   "})
	if event := readEventType(t, conn2, "error"); !strings.Contains(event["error"].(string), "non-empty") {
		t.Fatalf("error = %+v", event)
	}
	send(t, conn2, map[string]any{"type": "dance"})
	if event := readEventType(t, conn2, "error"); event["error"] != "unsupported frame type" {
		t.Fatalf("error = %+v", event)
	}
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()
	if err := conn2.Write(ctx, websocket.MessageText, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	if event := readEventType(t, conn2, "error"); event["error"] != "invalid JSON frame" {
		t.Fatalf("error = %+v", event)
	}
	if h2.module.rejected.Load() != 4 || h2.module.accepted.Load() != 0 {
		t.Fatalf("rejected = %d accepted = %d", h2.module.rejected.Load(), h2.module.accepted.Load())
	}
}

func TestChatBlockedWords(t *testing.T) {
	h := newChatHarness(t, func(c *config.ChatConfig) { c.BlockedWords = []string{"spam"} })
	conn, _ := h.dial("/chat/live/demo")
	send(t, conn, map[string]any{"type": "message", "text": "buy SPAM now"})
	if event := readEventType(t, conn, "error"); event["error"] != "message blocked" {
		t.Fatalf("error = %+v", event)
	}
	send(t, conn, map[string]any{"type": "message", "text": "clean words"})
	if msg := messageOf(t, readEventType(t, conn, "message")); msg["text"] != "clean words" {
		t.Fatalf("message = %+v", msg)
	}
	if h.module.blocked.Load() != 1 {
		t.Fatalf("blocked = %d", h.module.blocked.Load())
	}
}

func TestChatExternalModeration(t *testing.T) {
	var calls atomic.Int32
	classifier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req moderationRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.StreamKey != "live/demo" || req.Name != "dave" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		switch {
		case strings.Contains(req.Text, "block"):
			_ = json.NewEncoder(w).Encode(moderationResponse{Action: "block", Reason: "policy"})
		case strings.Contains(req.Text, "rewrite"):
			_ = json.NewEncoder(w).Encode(moderationResponse{Action: "redact", Text: "[removed]"})
		case strings.Contains(req.Text, "broken"):
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			_ = json.NewEncoder(w).Encode(moderationResponse{Action: "allow"})
		}
	}))
	defer classifier.Close()

	h := newChatHarness(t, func(c *config.ChatConfig) {
		c.Moderation.Endpoint = classifier.URL + "/moderate"
		c.Moderation.FailOpen = false
		c.Burst = 10
	})
	conn, _ := h.dial("/chat/live/demo?name=dave")

	send(t, conn, map[string]any{"type": "message", "text": "please block me"})
	if event := readEventType(t, conn, "error"); event["error"] != "message blocked" {
		t.Fatalf("block = %+v", event)
	}
	send(t, conn, map[string]any{"type": "message", "text": "rewrite this"})
	if msg := messageOf(t, readEventType(t, conn, "message")); msg["text"] != "[removed]" {
		t.Fatalf("redact = %+v", msg)
	}
	send(t, conn, map[string]any{"type": "message", "text": "broken classifier"})
	if event := readEventType(t, conn, "error"); event["error"] != "message blocked" {
		t.Fatalf("fail closed = %+v", event)
	}
	send(t, conn, map[string]any{"type": "message", "text": "fine"})
	if msg := messageOf(t, readEventType(t, conn, "message")); msg["text"] != "fine" {
		t.Fatalf("allow = %+v", msg)
	}
	st := h.module.status()
	if calls.Load() != 4 || st.Blocked != 2 || st.Redacted != 1 || st.ModerationErrors != 1 || st.LastError == "" || !st.Moderation {
		t.Fatalf("calls = %d status = %+v", calls.Load(), st)
	}

	// fail_open publishes when the classifier fails.
	open := newChatHarness(t, func(c *config.ChatConfig) {
		c.Moderation.Endpoint = classifier.URL + "/moderate"
		c.Moderation.FailOpen = true
	})
	openConn, _ := open.dial("/chat/live/demo?name=dave")
	send(t, openConn, map[string]any{"type": "message", "text": "broken classifier"})
	if msg := messageOf(t, readEventType(t, openConn, "message")); msg["text"] != "broken classifier" {
		t.Fatalf("fail open = %+v", msg)
	}
}

func TestChatModerationRejectsRedirects(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(moderationResponse{Action: "allow"})
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()

	h := newChatHarness(t, func(c *config.ChatConfig) {
		c.Moderation.Endpoint = redirect.URL
		c.Moderation.FailOpen = false
	})
	conn, _ := h.dial("/chat/live/demo")
	send(t, conn, map[string]any{"type": "message", "text": "hello"})
	if event := readEventType(t, conn, "error"); event["error"] != "message blocked" {
		t.Fatalf("redirected verdict should not be trusted: %+v", event)
	}
}

func TestChatLikesAreCoalesced(t *testing.T) {
	h := newChatHarness(t, nil)
	alice, _ := h.dial("/chat/live/demo")
	bob, _ := h.dial("/chat/live/demo")
	send(t, alice, map[string]any{"type": "like", "count": 3})
	send(t, bob, map[string]any{"type": "like", "count": 500})
	deadline := time.Now().Add(testWait)
	for h.module.likesTotal.Load() < 13 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	h.module.flushLikes()
	for _, conn := range []*websocket.Conn{alice, bob} {
		if event := readEventType(t, conn, "likes"); event["total"] != float64(13) {
			t.Fatalf("likes = %+v", event)
		}
	}
}

func TestChatBotPostDeleteAndProduct(t *testing.T) {
	h := newChatHarness(t, nil)
	viewer, _ := h.dial("/chat/live/shop")

	code, posted := h.request(http.MethodPost, "/api/v1/chat/streams/live/shop", `{"text":"Welcome to the show"}`)
	if code != http.StatusCreated || posted["kind"] != KindBot || posted["name"] != defaultBotName {
		t.Fatalf("post = %d %+v", code, posted)
	}
	msg := messageOf(t, readEventType(t, viewer, "message"))
	if msg["id"] != posted["id"] || msg["text"] != "Welcome to the show" {
		t.Fatalf("bot message = %+v", msg)
	}

	if respCode, body := h.request(http.MethodPost, "/api/v1/chat/streams/live/shop", `{"text":"x","kind":"chat"}`); respCode != http.StatusBadRequest {
		t.Fatalf("chat kind via API = %d %+v", respCode, body)
	}
	if respCode, _ := h.request(http.MethodPost, "/api/v1/chat/streams/live/shop", `{"text":"x","extra":1}`); respCode != http.StatusBadRequest {
		t.Fatalf("unknown field = %d", respCode)
	}
	if respCode, _ := h.request(http.MethodPost, "/api/v1/chat/streams/live/shop", `{"text":""}`); respCode != http.StatusBadRequest {
		t.Fatalf("empty text = %d", respCode)
	}

	id := posted["id"].(string)
	if respCode, body := h.request(http.MethodDelete, "/api/v1/chat/messages/"+id, ""); respCode != http.StatusOK || body["stream_key"] != "live/shop" {
		t.Fatalf("delete = %d %+v", respCode, body)
	}
	if event := readEventType(t, viewer, "delete"); event["id"] != id {
		t.Fatalf("delete event = %+v", event)
	}
	if respCode, _ := h.request(http.MethodDelete, "/api/v1/chat/messages/"+id, ""); respCode != http.StatusNotFound {
		t.Fatalf("second delete = %d", respCode)
	}
	if respCode, _ := h.request(http.MethodDelete, "/api/v1/chat/messages/bogus", ""); respCode != http.StatusBadRequest {
		t.Fatalf("invalid id = %d", respCode)
	}

	code, product := h.request(http.MethodPut, "/api/v1/chat/products/live/shop",
		`{"id":"sku-1","title":"Trail shoes","price":"$89","url":"https://shop.example.com/sku-1"}`)
	if code != http.StatusOK || product["title"] != "Trail shoes" || product["pinned_at"] == nil {
		t.Fatalf("pin = %d %+v", code, product)
	}
	if event := readEventType(t, viewer, "product"); event["product"].(map[string]any)["id"] != "sku-1" {
		t.Fatalf("product event = %+v", event)
	}
	if code, _ := h.request(http.MethodPut, "/api/v1/chat/products/live/shop", `{"title":"x","url":"javascript:alert(1)"}`); code != http.StatusBadRequest {
		t.Fatalf("unsafe product url = %d", code)
	}
	_, view := h.request(http.MethodGet, "/api/v1/chat/streams/live/shop", "")
	if view["product"].(map[string]any)["title"] != "Trail shoes" {
		t.Fatalf("view product = %+v", view)
	}
	if code, body := h.request(http.MethodDelete, "/api/v1/chat/products/live/shop", ""); code != http.StatusOK || body["cleared"] != true {
		t.Fatalf("unpin = %d %+v", code, body)
	}
	if event := readEventType(t, viewer, "product"); event["product"] != nil {
		t.Fatalf("unpin event = %+v", event)
	}
	if _, body := h.request(http.MethodDelete, "/api/v1/chat/products/live/shop", ""); body["cleared"] != false {
		t.Fatalf("second unpin = %+v", body)
	}
}

func TestChatSignedAccess(t *testing.T) {
	h := newChatHarness(t, func(c *config.ChatConfig) {
		c.Access = config.ChatAccessSigned
		c.TokenSecret = "chat-test-secret-0123456789"
	})
	if code := h.dialStatus("/chat/live/vip", nil); code != http.StatusUnauthorized {
		t.Fatalf("no token = %d", code)
	}
	if code := h.dialStatus("/chat/live/vip?token=bogus", nil); code != http.StatusUnauthorized {
		t.Fatalf("bad token = %d", code)
	}
	code, minted := h.request(http.MethodPost, "/api/v1/chat/tokens", `{"stream_key":"live/vip","ttl_seconds":120}`)
	if code != http.StatusOK || minted["action"] != tokenAction || minted["expires_in"] != float64(120) {
		t.Fatalf("mint = %d %+v", code, minted)
	}
	token := minted["token"].(string)
	if code := h.dialStatus("/chat/live/other?token="+token, nil); code != http.StatusUnauthorized {
		t.Fatalf("token for another stream = %d", code)
	}
	h.dial("/chat/live/vip?token=" + token)
	if code, _ := h.request(http.MethodPost, "/api/v1/chat/tokens", `{"stream_key":"live/vip","ttl_seconds":5}`); code != http.StatusBadRequest {
		t.Fatalf("short ttl = %d", code)
	}
	if st := h.module.status(); st.Access != config.ChatAccessSigned || st.ConnectionsRejected != 3 {
		t.Fatalf("status = %+v", st)
	}

	open := newChatHarness(t, nil)
	if code, _ := open.request(http.MethodPost, "/api/v1/chat/tokens", `{"stream_key":"live/vip"}`); code != http.StatusConflict {
		t.Fatalf("mint without secret = %d", code)
	}
}

func TestChatAdmissionLimits(t *testing.T) {
	h := newChatHarness(t, func(c *config.ChatConfig) {
		c.StreamPattern = "live/*"
		c.MaxClientsPerStream = 1
		c.MaxStreams = 1
	})
	if code := h.dialStatus("/chat/other/demo", nil); code != http.StatusForbidden {
		t.Fatalf("pattern = %d", code)
	}
	// Without allowed_origins only same-host pages may connect.
	if code := h.dialStatus("/chat/live/one", http.Header{"Origin": []string{"https://evil.example"}}); code != http.StatusForbidden {
		t.Fatalf("cross-origin = %d", code)
	}
	h.dial("/chat/live/one")
	if code := h.dialStatus("/chat/live/one", nil); code != http.StatusTooManyRequests {
		t.Fatalf("room full = %d", code)
	}
	if code := h.dialStatus("/chat/live/two", nil); code != http.StatusTooManyRequests {
		t.Fatalf("stream capacity = %d", code)
	}
	if code, _ := h.request(http.MethodPost, "/api/v1/chat/streams/other/demo", `{"text":"hi"}`); code != http.StatusForbidden {
		t.Fatalf("post outside pattern = %d", code)
	}
}

func TestChatAllowedOrigins(t *testing.T) {
	h := newChatHarness(t, func(c *config.ChatConfig) { c.AllowedOrigins = []string{"app.example.com"} })
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, h.wsURL("/chat/live/demo"), &websocket.DialOptions{ //nolint:bodyclose // coder/websocket Dial closes the response body.
		HTTPHeader: http.Header{"Origin": []string{"https://app.example.com"}},
	})
	if err != nil {
		t.Fatalf("allowed origin rejected: %v", err)
	}
	_ = conn.CloseNow()
}

type redactingPrivacy struct{}

func (redactingPrivacy) Name() string                   { return "privacy" }
func (redactingPrivacy) Init(*core.Server) error        { return nil }
func (redactingPrivacy) Hooks() []core.HookRegistration { return nil }
func (redactingPrivacy) Close() error                   { return nil }
func (redactingPrivacy) Redact(text string) (string, int) {
	return strings.ReplaceAll(text, "555-0100", "[phone]"), strings.Count(text, "555-0100")
}

func TestChatAppliesPrivacyRedaction(t *testing.T) {
	h := newChatHarness(t, nil, redactingPrivacy{})
	conn, welcome := h.dial("/chat/live/demo?name=call%20555-0100")
	if welcome["name"] != "call [phone]" {
		t.Fatalf("name = %+v", welcome["name"])
	}
	send(t, conn, map[string]any{"type": "message", "text": "ring 555-0100"})
	if msg := messageOf(t, readEventType(t, conn, "message")); msg["text"] != "ring [phone]" {
		t.Fatalf("message = %+v", msg)
	}
}

func TestChatAnnouncesReadyHighlights(t *testing.T) {
	h := newChatHarness(t, func(c *config.ChatConfig) { c.AnnounceHighlights = true })
	conn, _ := h.dial("/chat/live/demo")
	if err := h.module.onHighlight(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"state": "failed"}}); err != nil {
		t.Fatal(err)
	}
	if err := h.module.onHighlight(&core.EventContext{StreamKey: "live/demo", Extra: map[string]any{"state": "ready", "label": "goal"}}); err != nil {
		t.Fatal(err)
	}
	msg := messageOf(t, readEventType(t, conn, "message"))
	if msg["kind"] != KindSystem || msg["text"] != "A new highlight clip is ready: goal." {
		t.Fatalf("announcement = %+v", msg)
	}
	// Streams without an active room are not announced.
	if err := h.module.onHighlight(&core.EventContext{StreamKey: "live/empty", Extra: map[string]any{"state": "ready"}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.module.hub.view("live/empty", 1); ok {
		t.Fatal("announcement created a room for a stream without viewers")
	}
}

func TestChatStatusAndDisabled(t *testing.T) {
	h := newChatHarness(t, nil)
	code, body := h.request(http.MethodGet, "/api/v1/chat/status", "")
	if code != http.StatusOK || body["enabled"] != true || body["access"] != config.ChatAccessOpen || body["stream_pattern"] != "*" {
		t.Fatalf("status = %d %+v", code, body)
	}

	disabled := NewModule()
	cfg := config.Defaults().Chat
	disabled.cfg.Store(&cfg)
	w := httptest.NewRecorder()
	disabled.handleView(w, httptest.NewRequest(http.MethodGet, "/api/v1/chat/streams/live/demo", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled view = %d", w.Code)
	}
}

func TestChatCloseDisconnectsViewers(t *testing.T) {
	h := newChatHarness(t, nil)
	conn, _ := h.dial("/chat/live/demo")
	if err := h.module.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			var closeErr websocket.CloseError
			if errors.As(err, &closeErr) && closeErr.Code != websocket.StatusGoingAway {
				t.Fatalf("close code = %d", closeErr.Code)
			}
			break
		}
	}
	if code := h.dialStatus("/chat/live/demo", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("dial after close = %d", code)
	}
}

func TestChatPrepareReloadKeepsEnabled(t *testing.T) {
	h := newChatHarness(t, nil)
	next := config.Defaults()
	next.Chat.Enabled = false
	next.Chat.BlockedWords = []string{"later"}
	h.server.UpdateConfig(next)
	cfg := h.module.cfg.Load()
	if !cfg.Enabled || len(cfg.BlockedWords) != 1 || cfg.BlockedWords[0] != "later" {
		t.Fatalf("reloaded config = %+v", cfg)
	}
}
