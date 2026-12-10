package cluster

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/url"

	"github.com/im-pingo/liveforge/core"
)

// relayTagField is the RTMP stream-name query parameter that marks a publish
// as a cluster relay. The value is an HMAC over the stream key keyed by the
// shared relay token, so the token itself never travels in URLs or logs.
const relayTagField = "cluster_relay"

// relayTag returns the relay marker for a stream key. It is empty when no
// relay token is configured, which disables relay tagging and verification.
func relayTag(relayToken, streamKey string) string {
	if relayToken == "" || streamKey == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(relayToken))
	_, _ = mac.Write([]byte(streamKey))
	sum := mac.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// verifyRelayTag reports whether tag is a valid marker for the stream key
// under the configured relay token.
func verifyRelayTag(relayToken, streamKey, tag string) bool {
	expected := relayTag(relayToken, streamKey)
	if expected == "" || tag == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(tag)) == 1
}

// markRelayStreamName appends the relay marker to an RTMP stream name.
func markRelayStreamName(streamName, relayToken, streamKey string) string {
	tag := relayTag(relayToken, streamKey)
	if tag == "" {
		return streamName
	}
	return streamName + "?" + relayTagField + "=" + url.QueryEscape(tag)
}

// markRelayPublish annotates a verified cluster relay publish so consumers
// such as analyze can avoid duplicated work on origin and edge nodes.
func (m *Module) markRelayPublish(ctx *core.EventContext) error {
	if m == nil || m.server == nil || ctx == nil || ctx.Params == nil {
		return nil
	}
	token := m.server.Config().Cluster.RelayToken
	if !verifyRelayTag(token, ctx.StreamKey, ctx.Params[relayTagField]) {
		return nil
	}
	if ctx.Extra == nil {
		ctx.Extra = make(map[string]any)
	}
	ctx.Extra["cluster_relay"] = true
	return nil
}
