package webrtc

import (
	"encoding/json"
	"log/slog"
	"sync"

	"github.com/im-pingo/liveforge/core"
	"github.com/pion/webrtc/v4"
)

const (
	// metadataChannelLabel is the DataChannel label a WHEP client creates to
	// receive timed metadata. Other labels are ignored.
	metadataChannelLabel     = "liveforge.metadata"
	metadataChannelQueue     = 64
	metadataChannelMaxBuffer = 256 << 10
)

type metadataChannelMessage struct {
	Type      string               `json:"type"`
	StreamKey string               `json:"stream_key"`
	Event     metadataChannelEvent `json:"event"`
}

type metadataChannelEvent struct {
	TimeMS      int64           `json:"time_ms"`
	DurationMS  int64           `json:"duration_ms,omitempty"`
	SchemeIDURI string          `json:"scheme_id_uri,omitempty"`
	Value       string          `json:"value,omitempty"`
	ID          uint32          `json:"id,omitempty"`
	Data        json.RawMessage `json:"data,omitempty"`
}

// metadataChannel wraps one client-created DataChannel with an ordered,
// bounded queue. A slow subscriber drops its own events instead of blocking
// the media path or the ingest handler.
type metadataChannel struct {
	dc        *webrtc.DataChannel
	streamKey string
	queue     chan string
	done      chan struct{}
	closeOnce sync.Once
}

func newMetadataChannel(dc *webrtc.DataChannel, streamKey string) *metadataChannel {
	return &metadataChannel{
		dc:        dc,
		streamKey: streamKey,
		queue:     make(chan string, metadataChannelQueue),
		done:      make(chan struct{}),
	}
}

func (c *metadataChannel) stop() {
	c.closeOnce.Do(func() { close(c.done) })
}

func (c *metadataChannel) enqueue(payloads []string) {
	for _, payload := range payloads {
		select {
		case <-c.done:
			return
		default:
		}
		select {
		case c.queue <- payload:
		default:
			// Drop under backpressure; the media path is unaffected.
		}
	}
}

// acceptMetadataChannel registers a client-created channel for the stream.
// It is safe to call for every OnDataChannel callback: unrelated labels are
// ignored, and the feature flag is checked per channel so reloads apply.
func (m *Module) acceptMetadataChannel(dc *webrtc.DataChannel, streamKey string) {
	if dc == nil || dc.Label() != metadataChannelLabel || !m.metadataChannelEnabled() {
		return
	}
	ch := newMetadataChannel(dc, streamKey)
	m.metadataMu.Lock()
	if m.metadataChannels == nil {
		m.metadataChannels = make(map[string]map[*metadataChannel]struct{})
	}
	set := m.metadataChannels[streamKey]
	if set == nil {
		set = make(map[*metadataChannel]struct{})
		m.metadataChannels[streamKey] = set
	}
	set[ch] = struct{}{}
	m.metadataMu.Unlock()

	dc.OnClose(func() { m.dropMetadataChannel(ch) })
	go m.runMetadataChannel(ch)
	slog.Info("metadata data channel opened", "module", "webrtc", "stream", streamKey, "label", dc.Label())
}

func (m *Module) runMetadataChannel(ch *metadataChannel) {
	for {
		select {
		case <-ch.done:
			return
		case payload := <-ch.queue:
			if ch.dc.ReadyState() != webrtc.DataChannelStateOpen {
				continue
			}
			if ch.dc.BufferedAmount() > metadataChannelMaxBuffer {
				continue
			}
			if err := ch.dc.SendText(payload); err != nil {
				slog.Debug("metadata data channel send failed", "module", "webrtc", "stream", ch.streamKey, "error", err)
				m.dropMetadataChannel(ch)
				return
			}
		}
	}
}

func (m *Module) dropMetadataChannel(ch *metadataChannel) {
	ch.stop()
	m.metadataMu.Lock()
	if set := m.metadataChannels[ch.streamKey]; set != nil {
		delete(set, ch)
		if len(set) == 0 {
			delete(m.metadataChannels, ch.streamKey)
		}
	}
	m.metadataMu.Unlock()
}

// onMetadataEvent fans accepted events out to every metadata DataChannel of
// the matching stream. It runs synchronously from the ingest handler and only
// enqueues in memory.
func (m *Module) onMetadataEvent(ctx *core.EventContext) error {
	if ctx == nil || ctx.StreamKey == "" || !m.metadataChannelEnabled() {
		return nil
	}
	events, ok := ctx.Extra[core.MetadataEventsExtraKey].([]core.MetadataEvent)
	if !ok || len(events) == 0 {
		return nil
	}
	m.metadataMu.Lock()
	channels := make([]*metadataChannel, 0, len(m.metadataChannels[ctx.StreamKey]))
	for ch := range m.metadataChannels[ctx.StreamKey] {
		channels = append(channels, ch)
	}
	m.metadataMu.Unlock()
	if len(channels) == 0 {
		return nil
	}

	payloads := make([]string, 0, len(events))
	for _, ev := range events {
		payload, err := json.Marshal(metadataChannelMessage{
			Type:      "metadata",
			StreamKey: ctx.StreamKey,
			Event: metadataChannelEvent{
				TimeMS:      ev.TimeMS,
				DurationMS:  ev.DurationMS,
				SchemeIDURI: ev.SchemeIDURI,
				Value:       ev.Value,
				ID:          ev.ID,
				Data:        json.RawMessage(ev.Data),
			},
		})
		if err != nil {
			continue
		}
		payloads = append(payloads, string(payload))
	}
	for _, ch := range channels {
		ch.enqueue(payloads)
	}
	return nil
}

func (m *Module) metadataChannelEnabled() bool {
	if m.server == nil {
		return false
	}
	return m.server.Config().WebRTC.MetadataChannel.Enabled
}

// closeMetadataChannels stops every registered channel; used by Close after
// sessions have been torn down.
func (m *Module) closeMetadataChannels() {
	m.metadataMu.Lock()
	channels := make([]*metadataChannel, 0)
	for _, set := range m.metadataChannels {
		for ch := range set {
			channels = append(channels, ch)
		}
	}
	m.metadataChannels = make(map[string]map[*metadataChannel]struct{})
	m.metadataMu.Unlock()
	for _, ch := range channels {
		ch.stop()
	}
}
