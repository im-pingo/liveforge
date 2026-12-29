package api

import (
	"strings"
	"testing"
)

func TestConsoleAIChatContract(t *testing.T) {
	_, script := consoleDocument(t)

	for _, fn := range []string{
		"refreshAIChat",
		"renderAIChatStatus",
		"renderAIChatRoom",
		"postAIChatMessage",
		"deleteAIChatMessage",
		"pinAIChatProduct",
		"unpinAIChatProduct",
	} {
		if strings.TrimSpace(consoleFunctionSource(t, script, fn)) == "" {
			t.Errorf("console script function %s is empty", fn)
		}
	}

	refresh := consoleFunctionSource(t, script, "refreshAIChat")
	for _, fragment := range []string{"/api/v1/chat/status", "/api/v1/chat/streams/", "limit: 100"} {
		if !strings.Contains(refresh, fragment) {
			t.Errorf("refreshAIChat is missing %q", fragment)
		}
	}
	post := consoleFunctionSource(t, script, "postAIChatMessage")
	for _, fragment := range []string{"/api/v1/chat/streams/", `method: "POST"`, "ai-chat-post-text"} {
		if !strings.Contains(post, fragment) {
			t.Errorf("postAIChatMessage is missing %q", fragment)
		}
	}
	del := consoleFunctionSource(t, script, "deleteAIChatMessage")
	for _, fragment := range []string{"/api/v1/chat/messages/", `method: "DELETE"`, "showModal"} {
		if !strings.Contains(del, fragment) {
			t.Errorf("deleteAIChatMessage is missing %q", fragment)
		}
	}
	pin := consoleFunctionSource(t, script, "pinAIChatProduct")
	for _, fragment := range []string{"/api/v1/chat/products/", `method: "PUT"`, "image_url"} {
		if !strings.Contains(pin, fragment) {
			t.Errorf("pinAIChatProduct is missing %q", fragment)
		}
	}
	unpin := consoleFunctionSource(t, script, "unpinAIChatProduct")
	for _, fragment := range []string{"/api/v1/chat/products/", `method: "DELETE"`} {
		if !strings.Contains(unpin, fragment) {
			t.Errorf("unpinAIChatProduct is missing %q", fragment)
		}
	}

	handlers := consoleFunctionSource(t, script, "registerAIActionHandlers")
	if !strings.Contains(handlers, `dynamicActionHandlers["ai-chat-delete"]`) {
		t.Error("registerAIActionHandlers is missing the ai-chat-delete action")
	}
	workspace := consoleFunctionSource(t, script, "refreshAIWorkspace")
	if !strings.Contains(workspace, "refreshAIChat(signal)") {
		t.Error("refreshAIWorkspace is missing refreshAIChat(signal)")
	}
	initialize := consoleFunctionSource(t, script, "initializeConsoleAI")
	for _, fragment := range []string{`"ai-chat-room-form"`, `"ai-chat-post-form"`, `"ai-chat-product-form"`, `"ai-chat-product-unpin"`} {
		if !strings.Contains(initialize, fragment) {
			t.Errorf("initializeConsoleAI is missing %q", fragment)
		}
	}

	dictionary := consoleLanguageDictionary(t)
	for _, key := range []string{
		"Viewer chat", "Rooms / viewers", "Accepted / rejected", "Blocked / redacted", "Bot / deleted",
		"Chat module", "Access mode", "Moderation webhook", "Chat stream key", "Load room",
		"Room viewers", "Room likes", "Pinned product", "Enter a stream key to view its chat room",
		"Post as bot or system", "Post message", "Delete chat message", "Chat message posted",
		"Chat message deleted", "Pinned product card", "Pin product", "Unpin product",
		"Product card pinned", "Product card unpinned",
	} {
		if dictionary[key] == "" {
			t.Errorf("zh-CN dictionary is missing key %q", key)
		}
	}
}
