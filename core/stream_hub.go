package core

import (
	"container/list"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/pkg/audiocodec"
)

// StreamHub manages all active streams.
type StreamHub struct {
	mu                sync.RWMutex
	streams           map[string]*Stream
	streamOrder       *list.List
	streamOrderByKey  map[string]*list.Element
	config            config.StreamConfig
	limits            config.LimitsConfig
	eventBus          *EventBus
	audioCodecEnabled bool
	usage             atomic.Pointer[streamUsageHolder]
}

type orderedStream struct {
	key    string
	stream *Stream
}

// NewStreamHub creates a new StreamHub.
func NewStreamHub(cfg config.StreamConfig, limits config.LimitsConfig, bus *EventBus) *StreamHub {
	return &StreamHub{
		streams:          make(map[string]*Stream),
		streamOrder:      list.New(),
		streamOrderByKey: make(map[string]*list.Element),
		config:           cfg,
		limits:           limits,
		eventBus:         bus,
	}
}

// SetAudioCodecEnabled enables audio transcoding for new streams.
func (h *StreamHub) SetAudioCodecEnabled(enabled bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.audioCodecEnabled = enabled
}

// UpdatePolicy publishes hot stream and limit policies to the hub and all
// existing streams. Structural resources such as ring-buffer capacity remain
// unchanged for existing streams and are applied when a stream is recreated.
func (h *StreamHub) UpdatePolicy(cfg config.StreamConfig, limits config.LimitsConfig) {
	h.mu.Lock()
	h.config = cfg
	h.limits = limits
	streams := make([]*Stream, 0, len(h.streams))
	for _, stream := range h.streams {
		streams = append(streams, stream)
	}
	h.mu.Unlock()

	for _, stream := range streams {
		stream.UpdatePolicy(cfg, limits)
	}
}

// Limits returns the current hub limits without exposing mutable state.
func (h *StreamHub) Limits() config.LimitsConfig {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.limits
}

// GetOrCreate returns an existing stream or creates a new one.
// Returns an error if max_streams limit is reached and the stream does not already exist.
func (h *StreamHub) GetOrCreate(key string) (*Stream, error) {
	stream, _, err := h.GetOrCreateWithCreated(key)
	return stream, err
}

// GetOrCreateWithCreated reports whether this call installed a new instance.
// Admission rollback must use that instance, never a subsequent lookup by key.
func (h *StreamHub) GetOrCreateWithCreated(key string) (*Stream, bool, error) {
	h.mu.Lock()
	var replacing *Stream
	if s, ok := h.streams[key]; ok {
		if s.State() != StreamStateDestroying {
			h.mu.Unlock()
			return s, false, nil
		}
		// Stream is being destroyed; replace it with a fresh one.
		delete(h.streams, key)
		h.removeOrderedStreamLocked(key, s)
		replacing = s
	}

	if max := h.limits.MaxStreams; max > 0 && len(h.streams) >= max {
		h.mu.Unlock()
		return nil, false, fmt.Errorf("max streams limit reached (%d)", max)
	}

	s := NewStream(key, h.config, h.limits, h.eventBus)
	s.usage = &h.usage
	s.setDestroyCallback(func() { h.removeIfCurrent(key, s) })
	if h.audioCodecEnabled {
		s.transcodeManager = NewTranscodeManager(s, audiocodec.Global(), h.config.RingBufferSize)
	}
	h.streams[key] = s
	h.addOrderedStreamLocked(key, s)
	h.mu.Unlock()

	if replacing != nil {
		replacing.Close()
		_ = h.eventBus.Emit(EventStreamDestroy, &EventContext{
			StreamKey:           key,
			StreamInstanceID:    replacing.InstanceID(),
			PublisherGeneration: replacing.LastPublisherGeneration(),
			PublisherID:         replacing.LastPublisherID(),
		}) //nolint:errcheck
	}

	h.eventBus.Emit(EventStreamCreate, &EventContext{StreamKey: key}) //nolint:errcheck

	return s, true, nil
}

// Find returns a stream by key, or nil if not found.
func (h *StreamHub) Find(key string) (*Stream, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	s, ok := h.streams[key]
	return s, ok
}

// Remove deletes a stream from the hub and emits EventStreamDestroy.
func (h *StreamHub) Remove(key string) {
	h.mu.Lock()
	stream, ok := h.streams[key]
	if ok {
		delete(h.streams, key)
		h.removeOrderedStreamLocked(key, stream)
	}
	h.mu.Unlock()
	if !ok {
		return
	}
	stream.Close()
	_ = h.eventBus.Emit(EventStreamDestroy, &EventContext{
		StreamKey:           key,
		StreamInstanceID:    stream.InstanceID(),
		PublisherGeneration: stream.LastPublisherGeneration(),
		PublisherID:         stream.LastPublisherID(),
	}) //nolint:errcheck
}

// RemoveIf removes key only while it still maps to stream. It returns false
// when a replacement stream already owns the key, so callers cannot delete a
// reconnected publisher.
func (h *StreamHub) RemoveIf(key string, stream *Stream) bool {
	if stream == nil {
		return false
	}
	h.mu.Lock()
	current, ok := h.streams[key]
	if !ok || current != stream {
		h.mu.Unlock()
		return false
	}
	delete(h.streams, key)
	h.removeOrderedStreamLocked(key, stream)
	h.mu.Unlock()

	stream.Close()
	_ = h.eventBus.Emit(EventStreamDestroy, &EventContext{
		StreamKey:           key,
		StreamInstanceID:    stream.InstanceID(),
		PublisherGeneration: stream.LastPublisherGeneration(),
		PublisherID:         stream.LastPublisherID(),
	}) //nolint:errcheck
	return true
}

func (h *StreamHub) removeIfCurrent(key string, stream *Stream) {
	h.mu.Lock()
	current, ok := h.streams[key]
	if ok && current == stream {
		delete(h.streams, key)
		h.removeOrderedStreamLocked(key, stream)
	}
	h.mu.Unlock()
	if !ok || current != stream {
		return
	}
	// The timer already transitioned the stream to Destroying. Close the ring
	// without re-entering the once-guarded destroy callback.
	stream.ringBuffer.Close()
	_ = h.eventBus.Emit(EventStreamDestroy, &EventContext{
		StreamKey:           key,
		StreamInstanceID:    stream.InstanceID(),
		PublisherGeneration: stream.LastPublisherGeneration(),
		PublisherID:         stream.LastPublisherID(),
	}) //nolint:errcheck
}

// Count returns the number of active streams.
func (h *StreamHub) Count() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.streams)
}

// Keys returns all active stream keys.
func (h *StreamHub) Keys() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	keys := make([]string, 0, len(h.streams))
	for k := range h.streams {
		keys = append(keys, k)
	}
	return keys
}

// StableStreams returns at most limit non-destroying streams in creation
// order. The returned slice is detached from Hub state and bounded by limit.
func (h *StreamHub) StableStreams(limit int) []*Stream {
	if limit <= 0 {
		return nil
	}
	h.mu.RLock()
	capacity := min(limit, len(h.streams))
	streams := make([]*Stream, 0, capacity)
	for element := h.streamOrder.Front(); element != nil && len(streams) < limit; element = element.Next() {
		entry := element.Value.(orderedStream)
		if entry.stream.State() == StreamStateDestroying {
			continue
		}
		streams = append(streams, entry.stream)
	}
	h.mu.RUnlock()
	return streams
}

func (h *StreamHub) addOrderedStreamLocked(key string, stream *Stream) {
	h.streamOrderByKey[key] = h.streamOrder.PushBack(orderedStream{key: key, stream: stream})
}

func (h *StreamHub) removeOrderedStreamLocked(key string, stream *Stream) {
	element, ok := h.streamOrderByKey[key]
	if !ok {
		return
	}
	entry := element.Value.(orderedStream)
	if entry.stream != stream {
		return
	}
	h.streamOrder.Remove(element)
	delete(h.streamOrderByKey, key)
}
