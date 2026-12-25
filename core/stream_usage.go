package core

import "strings"

// RelayPublisher is implemented by publishers that carry media relayed from
// another LiveForge node, such as cluster origin pulls and incoming relay
// pushes. Tenant accounting skips them so a stream is counted once, on the
// node where it was originally published.
type RelayPublisher interface {
	ClusterRelay() bool
}

// IsRelayPublisher reports whether pub declares itself a cluster relay.
func IsRelayPublisher(pub Publisher) bool {
	relay, ok := pub.(RelayPublisher)
	return ok && relay.ClusterRelay()
}

// StreamUsageObserver receives publisher and subscriber attachment changes for
// hub-managed streams. Callbacks run synchronously while the stream's state
// lock is held, so they observe changes in the exact order they happen.
// Implementations must be constant time, must not block, and must never call
// back into a Stream or StreamHub.
type StreamUsageObserver interface {
	PublisherAttached(streamKey string, pub Publisher)
	PublisherDetached(streamKey string, pub Publisher)
	SubscribersChanged(streamKey, protocol string, delta int)
}

// relaySubscriberPrefix labels subscriber legs that feed another cluster node.
const relaySubscriberPrefix = "cluster-"

// RelaySubscriberProtocol returns the subscriber protocol label for a relay
// leg that feeds another cluster node over transport, for example
// "cluster-rtp". Per-protocol subscriber counts keep relay legs apart from
// viewers, and tenant accounting skips them.
func RelaySubscriberProtocol(transport string) string {
	return relaySubscriberPrefix + transport
}

// IsRelaySubscriberProtocol reports whether a subscriber protocol label marks
// a cluster relay leg.
func IsRelaySubscriberProtocol(protocol string) bool {
	return strings.HasPrefix(protocol, relaySubscriberPrefix)
}

type streamUsageHolder struct {
	observer StreamUsageObserver
}

// SetUsageObserver installs the usage observer for every stream the hub owns,
// including streams created before the call. Passing nil removes it. Private
// streams that are not registered in the hub, such as simulcast layers, never
// report usage.
func (h *StreamHub) SetUsageObserver(observer StreamUsageObserver) {
	if observer == nil {
		h.usage.Store(nil)
		return
	}
	h.usage.Store(&streamUsageHolder{observer: observer})
}

func (s *Stream) usageObserver() StreamUsageObserver {
	if s.usage == nil {
		return nil
	}
	holder := s.usage.Load()
	if holder == nil {
		return nil
	}
	return holder.observer
}
