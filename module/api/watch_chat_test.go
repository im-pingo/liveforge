package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

// fakeChatPageModule stands in for the chat module so the watch page tests do
// not depend on the chat module's websocket plumbing.
type fakeChatPageModule struct {
	enabled func(streamKey string) bool
	signed  bool
}

func (f *fakeChatPageModule) Name() string                   { return "chat" }
func (f *fakeChatPageModule) Init(*core.Server) error        { return nil }
func (f *fakeChatPageModule) Hooks() []core.HookRegistration { return nil }
func (f *fakeChatPageModule) Close() error                   { return nil }
func (f *fakeChatPageModule) ChatPageConfig(key string) (bool, bool) {
	if f.enabled == nil {
		return false, false
	}
	return f.enabled(key), f.signed
}

func newWatchChatHandlers(t *testing.T, chat core.Module) *Handlers {
	t.Helper()
	cfg := newTestConfig()
	cfg.HTTP.Enabled = true
	cfg.HTTP.Listen = ":8080"
	server := core.NewServer(cfg)
	if chat != nil {
		server.RegisterModule(chat)
	}
	return NewHandlers(server)
}

func TestWatchPageShowsChatPanelForEnabledStream(t *testing.T) {
	h := newWatchChatHandlers(t, &fakeChatPageModule{
		enabled: func(key string) bool { return key == "live/demo" },
	})
	w := serveWatchPage(h, h.handleWatchPage, "live/demo")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`id="liveforge-chat"`,
		`data-signed="false"`,
		`class="watch-shell with-chat"`,
		`src="/sdk/liveforge.js"`,
		`LiveForge.chat({`,
		`id="chat-form"`,
		`id="chat-messages"`,
		`id="chat-product"`,
		`id="chat-status"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("watch page missing %q", want)
		}
	}
	if strings.Contains(body, `data-signed="true"`) {
		t.Error("open chat must not mark the panel as signed")
	}
}

func TestWatchPageMarksSignedChat(t *testing.T) {
	h := newWatchChatHandlers(t, &fakeChatPageModule{
		enabled: func(string) bool { return true },
		signed:  true,
	})
	w := serveWatchPage(h, h.handleWatchPage, "live/demo")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `data-signed="true"`) {
		t.Fatal("signed chat panel must set data-signed=true")
	}
	if !strings.Contains(body, `id="liveforge-chat"`) {
		t.Fatal("signed chat panel missing")
	}
}

func TestWatchPageHidesChatForDisabledOrUnmatchedStream(t *testing.T) {
	t.Run("no chat module", func(t *testing.T) {
		h := newWatchChatHandlers(t, nil)
		w := serveWatchPage(h, h.handleWatchPage, "live/demo")
		if strings.Contains(w.Body.String(), "liveforge-chat") {
			t.Fatal("watch page must not render chat without a chat module")
		}
	})
	t.Run("stream outside pattern", func(t *testing.T) {
		h := newWatchChatHandlers(t, &fakeChatPageModule{
			enabled: func(key string) bool { return key == "live/other" },
		})
		w := serveWatchPage(h, h.handleWatchPage, "live/demo")
		body := w.Body.String()
		if strings.Contains(body, `id="liveforge-chat"`) {
			t.Fatal("watch page must not render chat for a stream outside the pattern")
		}
		if strings.Contains(body, "/sdk/liveforge.js") {
			t.Fatal("watch page must not load the SDK when chat is hidden")
		}
	})
}

func TestEmbedPageNeverShowsChat(t *testing.T) {
	h := newWatchChatHandlers(t, &fakeChatPageModule{
		enabled: func(string) bool { return true },
		signed:  true,
	})
	w := serveWatchPage(h, h.handleEmbedPage, "live/demo")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if strings.Contains(w.Body.String(), "liveforge-chat") {
		t.Fatal("embed page must not render the chat panel")
	}
}

func TestWatchPageChatUsesChatModuleConfig(t *testing.T) {
	cfg := config.Defaults()
	cfg.Chat.Enabled = true
	cfg.Chat.StreamPattern = "live/*"
	cfg.Chat.Access = config.ChatAccessSigned
	cfg.Chat.TokenSecret = "0123456789abcdef"
	srv := core.NewServer(cfg)
	srv.RegisterModule(&fakeChatPageModule{
		enabled: func(key string) bool { return strings.HasPrefix(key, "live/") },
		signed:  true,
	})
	h := NewHandlers(srv)
	w := serveWatchPage(h, h.handleWatchPage, "live/demo")
	if !strings.Contains(w.Body.String(), `data-signed="true"`) {
		t.Fatal("signed access must mark the chat panel")
	}
	w = serveWatchPage(h, h.handleWatchPage, "other/demo")
	if strings.Contains(w.Body.String(), `id="liveforge-chat"`) {
		t.Fatal("chat panel must be hidden for streams outside the pattern")
	}
}
