// Exercised by TestJSPlayerAIGC (sdk/player_aigc_script_test.go) when Node.js
// is available. It checks the player's AIGC metadata parsing, state mapping,
// and explicit disclosure overlay.
"use strict";
const assert = require("assert");
const sdk = require(process.env.LIVEFORGE_SDK);

// Master playlist session data for a gb45438 declaration with a template.
const master = [
  "#EXTM3U",
  "#EXT-X-VERSION:3",
  '#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.label",VALUE="AI-generated"',
  '#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.source",VALUE="declared"',
  '#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.format",VALUE="gb45438"',
  '#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.template",VALUE="eu-ai-act-art50"',
  '#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.disclosure",VALUE="This content has been artificially generated or manipulated."',
].join("\n");
let meta = sdk.parseAIGCMetadata(master);
assert.strictEqual(meta.label, "AI-generated");
assert.strictEqual(meta.source, "declared");
assert.strictEqual(meta.format, "gb45438");
assert.strictEqual(meta.template, "eu-ai-act-art50");
assert.strictEqual(meta.disclosure, "This content has been artificially generated or manipulated.");

// Media playlist date ranges carry the same fields.
const media = [
  "#EXTM3U",
  '#EXT-X-DATERANGE:ID="liveforge-aigc-declared-1",CLASS="com.liveforge.aigc",START-DATE="2026-12-23T12:00:00.000Z",X-LIVEFORGE-AIGC-FORMAT="gb45438",X-LIVEFORGE-AIGC-SOURCE="declared",X-LIVEFORGE-AIGC-LABEL="AI合成",X-LIVEFORGE-AIGC-TEMPLATE="eu-ai-act-art50",X-LIVEFORGE-AIGC-DISCLOSURE="This content has been artificially generated or manipulated."',
].join("\n");
meta = sdk.parseAIGCMetadata(media);
assert.strictEqual(meta.label, "AI合成");
assert.strictEqual(meta.format, "gb45438");
assert.strictEqual(meta.template, "eu-ai-act-art50");
assert.strictEqual(meta.disclosure, "This content has been artificially generated or manipulated.");

// Playlists without a format or template keep them empty; missing labels
// fall back to the default AIGC label only when a label block exists.
meta = sdk.parseAIGCMetadata('#EXT-X-SESSION-DATA:DATA-ID="com.liveforge.aigc.format",VALUE="liveforge"');
assert.strictEqual(meta.label, "AIGC");
assert.strictEqual(meta.format, "liveforge");
assert.strictEqual(meta.template, "");
assert.strictEqual(meta.disclosure, "");
assert.strictEqual(sdk.parseAIGCMetadata("#EXTM3U"), null);

// Server AIGCState with a declared template and gb45438 format.
let state = sdk.aigcFromState({
  declared: {
    label: "AI-generated",
    template: "eu-ai-act-art50",
    disclosure: "This content has been artificially generated or manipulated.",
  },
  declared_by: "api",
  format: "gb45438",
  implicit: true,
});
assert.strictEqual(state.label, "AI-generated");
assert.strictEqual(state.source, "declared");
assert.strictEqual(state.format, "gb45438");
assert.strictEqual(state.template, "eu-ai-act-art50");
assert.strictEqual(state.disclosure, "This content has been artificially generated or manipulated.");

// Inbound gb45438 label: the inbound format drives the format field.
state = sdk.aigcFromState({ inbound: { label: "上游声明" }, inbound_format: "gb45438" });
assert.strictEqual(state.source, "inbound");
assert.strictEqual(state.label, "上游声明");
assert.strictEqual(state.format, "gb45438");
assert.strictEqual(state.template, "");
assert.strictEqual(state.disclosure, "");
assert.strictEqual(sdk.aigcFromState(null), null);

// The explicit disclosure overlay shows the disclosure under the label and
// clears it when a later label has none.
const proto = sdk.Player.prototype;
const disclosureEl = { textContent: "stale", hidden: true };
const textEl = { textContent: "" };
const aigcEl = { hidden: true, title: "" };
const fake = { aigcEl: aigcEl, aigcTextEl: textEl, aigcDisclosureEl: disclosureEl };
proto.showAIGCLabel.call(fake, {
  label: "AI-generated",
  provider: "acme",
  disclosure: "This content has been artificially generated or manipulated.",
});
assert.strictEqual(textEl.textContent, "AI-generated");
assert.strictEqual(aigcEl.hidden, false);
assert.strictEqual(disclosureEl.textContent, "This content has been artificially generated or manipulated.");
assert.strictEqual(disclosureEl.hidden, false);

proto.showAIGCLabel.call(fake, { label: "AIGC" });
assert.strictEqual(textEl.textContent, "AIGC");
assert.strictEqual(disclosureEl.textContent, "");
assert.strictEqual(disclosureEl.hidden, true);

console.log("ok");
