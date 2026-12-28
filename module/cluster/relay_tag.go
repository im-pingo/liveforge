package cluster

import (
	"net/url"

	"github.com/im-pingo/liveforge/core"
)

// relayTagField is the RTMP stream-name query parameter that marks a relay
// leg as belonging to the cluster. The value is an HMAC over the role and
// stream key keyed by the shared relay token, so the token itself never
// travels in URLs or logs.
const relayTagField = core.ClusterRelayParam

// relayTag returns the relay marker for a stream key and role. It is empty
// when no relay token is configured, which disables relay tagging and
// verification.
func relayTag(relayToken, role, streamKey string) string {
	return core.ClusterRelayTag(relayToken, role, streamKey)
}

// verifyRelayTag reports whether tag is a valid marker for the stream key and
// role under the configured relay token.
func verifyRelayTag(relayToken, role, streamKey, tag string) bool {
	return core.VerifyClusterRelayTag(relayToken, role, streamKey, tag)
}

// markRelaySRTURL appends the relay marker to an SRT target URL. parseSRTURL
// carries it into the stream ID query, where the receiving SRT module
// verifies it.
func markRelaySRTURL(targetURL, relayToken, role, streamKey string) string {
	tag := relayTag(relayToken, role, streamKey)
	if tag == "" {
		return targetURL
	}
	separator := "?"
	if u, err := url.Parse(targetURL); err == nil && u.RawQuery != "" {
		separator = "&"
	}
	return targetURL + separator + relayTagField + "=" + url.QueryEscape(tag)
}

// markRelayStreamName appends the relay marker to an RTMP stream name.
func markRelayStreamName(streamName, relayToken, role, streamKey string) string {
	tag := relayTag(relayToken, role, streamKey)
	if tag == "" {
		return streamName
	}
	return streamName + "?" + relayTagField + "=" + url.QueryEscape(tag)
}

// markRelayPublish annotates a verified cluster relay publish so consumers
// such as analyze and quota can avoid duplicated work and counting on origin
// and edge nodes.
func (m *Module) markRelayPublish(ctx *core.EventContext) error {
	return m.markRelayEvent(ctx, core.ClusterRelayRolePublish)
}

// markRelayPlay annotates a verified cluster relay play leg, such as an edge
// pulling from its origin, so quota does not count it as a viewer.
func (m *Module) markRelayPlay(ctx *core.EventContext) error {
	return m.markRelayEvent(ctx, core.ClusterRelayRolePlay)
}

func (m *Module) markRelayEvent(ctx *core.EventContext, role string) error {
	if m == nil || m.server == nil || ctx == nil || ctx.Params == nil {
		return nil
	}
	token := m.server.Config().Cluster.RelayToken
	if !verifyRelayTag(token, role, ctx.StreamKey, ctx.Params[relayTagField]) {
		return nil
	}
	if ctx.Extra == nil {
		ctx.Extra = make(map[string]any)
	}
	ctx.Extra[core.ExtraClusterRelay] = true
	return nil
}
