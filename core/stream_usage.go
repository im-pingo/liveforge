package core

import (
	"strings"
	"sync"
)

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

type usageObserverEntry struct {
	observer StreamUsageObserver
}

// streamUsageHolder is an immutable snapshot of the observers installed on a
// hub. Updates replace the holder atomically so streams can read it while the
// stream lock is held without coordinating with observer registration.
type streamUsageHolder struct {
	observers []*usageObserverEntry
}

// SetUsageObserver replaces the usage observers for every stream the hub owns
// with observer, including streams created before the call. Passing nil removes
// all observers. Private streams that are not registered in the hub, such as
// simulcast layers, never report usage.
func (h *StreamHub) SetUsageObserver(observer StreamUsageObserver) {
	if observer == nil {
		h.usage.Store(nil)
		return
	}
	h.usage.Store(&streamUsageHolder{observers: []*usageObserverEntry{{observer: observer}}})
}

// AddUsageObserver registers observer alongside any observers already installed
// on the hub and returns an idempotent function that removes it. Observers are
// called synchronously in registration order.
func (h *StreamHub) AddUsageObserver(observer StreamUsageObserver) (remove func()) {
	if observer == nil {
		return func() {}
	}
	entry := &usageObserverEntry{observer: observer}
	for {
		current := h.usage.Load()
		var existing []*usageObserverEntry
		if current != nil {
			existing = current.observers
		}
		next := &streamUsageHolder{observers: append(append([]*usageObserverEntry(nil), existing...), entry)}
		if h.usage.CompareAndSwap(current, next) {
			break
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for {
				current := h.usage.Load()
				if current == nil {
					return
				}
				filtered := make([]*usageObserverEntry, 0, len(current.observers))
				removed := false
				for _, e := range current.observers {
					if e == entry {
						removed = true
						continue
					}
					filtered = append(filtered, e)
				}
				if !removed {
					return
				}
				var next *streamUsageHolder
				if len(filtered) > 0 {
					next = &streamUsageHolder{observers: filtered}
				}
				if h.usage.CompareAndSwap(current, next) {
					return
				}
			}
		})
	}
}

// notifyUsage calls fn for every installed observer. The caller holds the
// stream lock; see StreamUsageObserver for the callback contract.
func (s *Stream) notifyUsage(fn func(StreamUsageObserver)) {
	if s.usage == nil {
		return
	}
	holder := s.usage.Load()
	if holder == nil {
		return
	}
	for _, entry := range holder.observers {
		fn(entry.observer)
	}
}
