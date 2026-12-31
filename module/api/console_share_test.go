package api

import (
	"strings"
	"testing"
)

func TestConsoleShareDialogContract(t *testing.T) {
	doc, script := consoleDocument(t)
	elements := consoleElementsByID(doc)

	modal := elements["share-modal"]
	if modal == nil {
		t.Fatal("console is missing the share modal")
	}
	if !consoleHasClass(modal, "modal-overlay") {
		t.Error("share modal must use the shared modal-overlay styling")
	}
	if consoleHasClass(modal, "active") {
		t.Error("share modal must start hidden")
	}
	for _, id := range []string{
		"share-title", "share-stream-key", "share-watch-url", "share-watch-copy",
		"share-embed-code", "share-embed-copy", "share-token-generate", "share-token-note",
		"share-token-row", "share-token-output", "share-token-copy", "share-close",
	} {
		if elements[id] == nil {
			t.Errorf("share modal is missing element %q", id)
		}
	}
	for _, id := range []string{"share-watch-url", "share-token-output"} {
		if node := elements[id]; node != nil && !consoleHasAttribute(node, "readonly") {
			t.Errorf("%s must be read-only", id)
		}
	}
	if node := elements["share-embed-code"]; node != nil {
		if node.Data != "textarea" || !consoleHasAttribute(node, "readonly") {
			t.Error("share-embed-code must be a read-only textarea")
		}
	}
	if node := elements["share-token-row"]; node != nil && !consoleHasAttribute(node, "hidden") {
		t.Error("share token output row must start hidden")
	}

	for _, fn := range []string{
		"shareStream", "closeShareModal", "shareGenerateToken", "initializeShareModal",
		"shareStreamWatchURL", "shareStreamEmbedURL", "shareStreamEmbedCode", "shareStreamApplyToken",
	} {
		if !strings.Contains(script, "function "+fn+"(") {
			t.Errorf("console script is missing %s", fn)
		}
	}

	watchURL := consoleFunctionSource(t, script, "shareStreamWatchURL")
	if !strings.Contains(watchURL, `"/watch/"`) || !strings.Contains(watchURL, "encodedStreamPath(") {
		t.Error("shareStreamWatchURL must point to /watch/ with the encoded stream path")
	}
	embedURL := consoleFunctionSource(t, script, "shareStreamEmbedURL")
	if !strings.Contains(embedURL, `"/embed/"`) {
		t.Error("shareStreamEmbedURL must point to /embed/")
	}
	embedCode := consoleFunctionSource(t, script, "shareStreamEmbedCode")
	if !strings.Contains(embedCode, "<iframe") || !strings.Contains(embedCode, "allowfullscreen") {
		t.Error("shareStreamEmbedCode must build an iframe snippet")
	}
	share := consoleFunctionSource(t, script, "shareStream")
	if !strings.Contains(share, `getElementById("share-modal")`) || !strings.Contains(share, `classList.add("active")`) {
		t.Error("shareStream must open the share modal")
	}
	generate := consoleFunctionSource(t, script, "shareGenerateToken")
	if !strings.Contains(generate, `apiFetch("/api/v1/watch/tokens"`) || !strings.Contains(generate, "ttl_seconds") {
		t.Error("shareGenerateToken must request a viewer token from /api/v1/watch/tokens")
	}
	if !strings.Contains(generate, "shareStreamApplyToken(") {
		t.Error("shareGenerateToken must apply the minted token to the share fields")
	}

	updateRow := consoleFunctionSource(t, script, "updateStreamRow")
	if !strings.Contains(updateRow, `"stream-share"`) {
		t.Error("stream rows must offer a Share action")
	}
	handlers := consoleFunctionSource(t, script, "createDynamicActionHandlers")
	if !strings.Contains(handlers, `"stream-share"`) || !strings.Contains(handlers, "shareStream(") {
		t.Error("dynamic action handlers must route stream-share to shareStream")
	}
	if !strings.Contains(script, "initializeShareModal();") {
		t.Error("console init must call initializeShareModal()")
	}
}
