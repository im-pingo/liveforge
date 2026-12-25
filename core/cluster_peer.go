package core

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// ExtraClusterRelay is the EventContext.Extra key set on publish events that
// are verified cluster relays: an RTMP publish carrying a valid relay marker,
// or an RTP/GB28181 relay push admitted through authenticated peer signaling.
// Consumers such as analyze and quota skip relays so a stream is processed and
// counted once, on the node where it was originally published.
const ExtraClusterRelay = "cluster_relay"

// ClusterRelayParam is the publish query parameter that carries the relay
// marker on RTMP stream names and SRT stream IDs.
const ClusterRelayParam = "cluster_relay"

// Relay marker roles. Publish and play markers use separate HMAC domains, so
// a marker observed on a play leg cannot be replayed as a publish, and a
// publish marker cannot be replayed as a play leg.
const (
	ClusterRelayRolePublish = "publish"
	ClusterRelayRolePlay    = "play"
)

// ClusterRelayTag returns the relay marker for a stream key and role: a
// truncated HMAC-SHA256 over the role and key, keyed by cluster.relay_token,
// so the token itself never travels in URLs or logs. It is empty when no
// token is configured or the role is unknown.
func ClusterRelayTag(relayToken, role, streamKey string) string {
	if relayToken == "" || streamKey == "" {
		return ""
	}
	switch role {
	case ClusterRelayRolePublish, ClusterRelayRolePlay:
	default:
		return ""
	}
	mac := hmac.New(sha256.New, []byte(relayToken))
	_, _ = mac.Write([]byte(role))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(streamKey))
	sum := mac.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// VerifyClusterRelayTag reports whether tag is the relay marker for the
// stream key and role under the configured relay token.
func VerifyClusterRelayTag(relayToken, role, streamKey, tag string) bool {
	expected := ClusterRelayTag(relayToken, role, streamKey)
	if expected == "" || tag == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(tag)) == 1
}

// IsClusterRelayEvent reports whether a publish event is a verified relay.
func IsClusterRelayEvent(ctx *EventContext) bool {
	if ctx == nil || ctx.Extra == nil {
		return false
	}
	relay, ok := ctx.Extra[ExtraClusterRelay].(bool)
	return ok && relay
}

// ClusterPeerStatus is the freshness of one peer's last state report.
type ClusterPeerStatus struct {
	Peer        string     `json:"peer"`
	Node        string     `json:"node,omitempty"`
	Fresh       bool       `json:"fresh"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
	Error       string     `json:"error,omitempty"`
}

// ClusterQuotaSource reports tenant usage held by other cluster nodes. The
// cluster module implements it when cluster.peers is enabled; the values come
// from the last fresh report of each peer, so they lag by up to one sync
// interval.
type ClusterQuotaSource interface {
	ClusterPeersEnabled() bool
	PeerTenantUsage(tenant string) QuotaUsage
	PeerSyncStatus() []ClusterPeerStatus
}

// AIEvent is one bounded AI event recorded by a node: an analysis result,
// moderation hit, GB28181 alarm, enriched alarm, or AIGC label change. Extra is
// the event payload after privacy redaction, omitted when it exceeds the
// per-event size bound.
type AIEvent struct {
	Node      string          `json:"node"`
	Seq       uint64          `json:"seq"`
	Event     string          `json:"event"`
	StreamKey string          `json:"stream_key,omitempty"`
	Time      time.Time       `json:"time"`
	Extra     json.RawMessage `json:"extra,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
}

// ClusterAIEventQuery filters a recent AI event listing.
type ClusterAIEventQuery struct {
	Limit     int
	StreamKey string
	Event     string
}

// AIEventSource reports the outcome of reading one node's AI events.
type AIEventSource struct {
	Node   string `json:"node,omitempty"`
	Peer   string `json:"peer,omitempty"`
	Local  bool   `json:"local,omitempty"`
	OK     bool   `json:"ok"`
	Events int    `json:"events"`
	Error  string `json:"error,omitempty"`
}

// ClusterAIEventList merges recent AI events from the local node and its
// peers, newest first.
type ClusterAIEventList struct {
	Events    []AIEvent       `json:"events"`
	Nodes     []AIEventSource `json:"nodes"`
	Truncated bool            `json:"truncated"`
}

// ErrClusterPeersDisabled reports that cluster peer aggregation is disabled.
var ErrClusterPeersDisabled = errors.New("cluster peers are disabled")

// ClusterAIEventReader lists recent AI events across the cluster.
type ClusterAIEventReader interface {
	ClusterAIEventsEnabled() bool
	ClusterAIEvents(ctx context.Context, query ClusterAIEventQuery) (ClusterAIEventList, error)
}

// QuotaTenantUsage is one tenant's local usage as reported to cluster peers.
type QuotaTenantUsage struct {
	Name  string     `json:"name"`
	Usage QuotaUsage `json:"usage"`
}

// QuotaUsageReporter exposes this node's local tenant usage, excluding peer
// usage, so the cluster module can serve it to peers.
type QuotaUsageReporter interface {
	LocalQuotaUsage() []QuotaTenantUsage
}
