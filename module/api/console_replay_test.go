package api

import (
	"strings"
	"testing"
)

func TestConsoleReplayShareDialogContract(t *testing.T) {
	doc, script := consoleDocument(t)
	elements := consoleElementsByID(doc)

	modal := elements["replay-share-modal"]
	if modal == nil {
		t.Fatal("console is missing the replay share modal")
	}
	if !consoleHasClass(modal, "modal-overlay") {
		t.Error("replay share modal must use the shared modal-overlay styling")
	}
	if consoleHasClass(modal, "active") {
		t.Error("replay share modal must start hidden")
	}
	for _, id := range []string{
		"replay-share-title", "replay-share-recording", "replay-share-ttl", "replay-share-create",
		"replay-share-note", "replay-share-output", "replay-share-url", "replay-share-copy",
		"replay-share-list", "replay-share-close",
	} {
		if elements[id] == nil {
			t.Errorf("replay share modal is missing element %q", id)
		}
	}
	if node := elements["replay-share-url"]; node != nil && !consoleHasAttribute(node, "readonly") {
		t.Error("replay-share-url must be read-only")
	}
	if node := elements["replay-share-ttl"]; node != nil && node.Data != "select" {
		t.Error("replay-share-ttl must be a select element")
	}
	for _, id := range []string{"replay-share-note", "replay-share-output"} {
		if node := elements[id]; node != nil && !consoleHasAttribute(node, "hidden") {
			t.Errorf("%s must start hidden", id)
		}
	}

	for _, fn := range []string{
		"openReplayShare", "closeReplayShareModal", "loadReplayShares", "renderReplayShares",
		"renderReplayShareTTL", "createReplayShare", "revokeReplayShare", "initializeReplayShareModal",
		"replayShareURL", "replayShareTTLLabel",
	} {
		if !strings.Contains(script, "function "+fn+"(") {
			t.Errorf("console script is missing %s", fn)
		}
	}

	render := consoleFunctionSource(t, script, "renderRecordings")
	if !strings.Contains(render, `"recording-share"`) {
		t.Error("completed recordings must offer a Share action")
	}
	handlers := consoleFunctionSource(t, script, "createDynamicActionHandlers")
	if !strings.Contains(handlers, `"recording-share"`) || !strings.Contains(handlers, "openReplayShare(") {
		t.Error("dynamic action handlers must route recording-share to openReplayShare")
	}
	load := consoleFunctionSource(t, script, "loadReplayShares")
	if !strings.Contains(load, `apiFetch("/api/v1/replays/shares"`) || !strings.Contains(load, "recording_id") {
		t.Error("loadReplayShares must list shares from /api/v1/replays/shares filtered by recording_id")
	}
	create := consoleFunctionSource(t, script, "createReplayShare")
	if !strings.Contains(create, `apiFetch("/api/v1/replays/shares"`) || !strings.Contains(create, "ttl_seconds") {
		t.Error("createReplayShare must post recording_id and ttl_seconds to /api/v1/replays/shares")
	}
	if !strings.Contains(create, "replayShareURL(") {
		t.Error("createReplayShare must display the absolute replay page URL")
	}
	revoke := consoleFunctionSource(t, script, "revokeReplayShare")
	if !strings.Contains(revoke, `method: "DELETE"`) || !strings.Contains(revoke, "/api/v1/replays/shares/") {
		t.Error("revokeReplayShare must delete the share link")
	}
	ttl := consoleFunctionSource(t, script, "renderReplayShareTTL")
	if !strings.Contains(ttl, "max_ttl_seconds") || !strings.Contains(ttl, "default_ttl_seconds") {
		t.Error("renderReplayShareTTL must respect the server share policy")
	}
	url := consoleFunctionSource(t, script, "replayShareURL")
	if !strings.Contains(url, "shareStreamOrigin()") {
		t.Error("replayShareURL must resolve relative page URLs against the console origin")
	}
	init := consoleFunctionSource(t, script, "initializeReplayShareModal")
	if !strings.Contains(init, `getElementById("replay-share-modal")`) {
		t.Error("initializeReplayShareModal must bind the replay share modal")
	}
	if !strings.Contains(script, "initializeReplayShareModal();") {
		t.Error("console init must call initializeReplayShareModal()")
	}

	dictionary := consoleLanguageDictionary(t)
	for _, key := range []string{
		"Share replay", "Link lifetime", "Create link", "Replay link", "Existing links",
		"No replay links", "Replay link created", "Replay link revoked", "Revoke", "Expired", "Revoked",
		"30 minutes", "1 hour", "6 hours", "24 hours", "7 days", "30 days",
	} {
		if dictionary[key] == "" {
			t.Errorf("zh-CN dictionary is missing key %q", key)
		}
	}
}
