package srt

import (
	"fmt"
	"log/slog"
	"sync/atomic"

	gosrt "github.com/datarhei/gosrt"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/muxer/ts"
)

// Publisher reads MPEG-TS data from an SRT connection and feeds AVFrames
// into the StreamHub.
//
// MediaInfo is stored behind an atomic pointer: the demux goroutine
// publishes updated snapshots while subscriber goroutines read concurrently.
type Publisher struct {
	conn                gosrt.Conn
	streamKey           string
	id                  string
	hub                 *core.StreamHub
	eventBus            *core.EventBus
	info                atomic.Pointer[avframe.MediaInfo]
	streamInstanceID    uint64
	publisherGeneration uint64
	relay               bool
}

var publisherSequence atomic.Uint64

// NewPublisher creates a new SRT publisher.
func NewPublisher(conn gosrt.Conn, streamKey string, hub *core.StreamHub, bus *core.EventBus) *Publisher {
	connectionID := fmt.Sprintf("srt-pub-%s-local", streamKey)
	if conn != nil {
		connectionID = publisherID(streamKey, conn.SocketId(), conn.PeerSocketId())
	}
	p := &Publisher{
		conn:      conn,
		streamKey: streamKey,
		id:        fmt.Sprintf("%s-%d", connectionID, publisherSequence.Add(1)),
		hub:       hub,
		eventBus:  bus,
	}
	p.info.Store(&avframe.MediaInfo{})
	return p
}

func publisherID(streamKey string, socketID, peerSocketID uint32) string {
	return fmt.Sprintf("srt-pub-%s-%d-%d", streamKey, socketID, peerSocketID)
}

// ID returns the publisher identifier.
func (p *Publisher) ID() string { return p.id }

// MediaInfo returns the current codec information snapshot.
// The returned struct must not be modified.
func (p *Publisher) MediaInfo() *avframe.MediaInfo { return p.info.Load() }

// Close disconnects the publisher.
func (p *Publisher) Close() error { return p.conn.Close() }

// ClusterRelay reports whether the stream ID carried a verified cluster relay
// marker. Tenant quota counts relays once, on the origin node.
func (p *Publisher) ClusterRelay() bool { return p.relay }

// Run reads MPEG-TS packets from the SRT connection and demuxes them
// into AVFrames written to the stream. It blocks until the connection
// is closed or an error occurs.
func (p *Publisher) Run() {
	stream, err := p.hub.GetOrCreate(p.streamKey)
	if err != nil {
		slog.Error("get stream error", "module", "srt", "stream", p.streamKey, "error", err)
		return
	}

	if err := stream.SetPublisher(p); err != nil {
		slog.Error("set publisher error", "module", "srt", "stream", p.streamKey, "error", err)
		return
	}
	startup := stream.StartupSnapshot()
	p.streamInstanceID = startup.StreamInstanceID
	p.publisherGeneration = startup.Generation
	lifecycleCtx := &core.EventContext{
		StreamKey:           p.streamKey,
		StreamInstanceID:    p.streamInstanceID,
		PublisherGeneration: p.publisherGeneration,
		PublisherID:         p.ID(),
		Protocol:            "srt",
		RemoteAddr:          p.conn.RemoteAddr().String(),
	}
	if p.relay {
		lifecycleCtx.Extra = map[string]any{core.ExtraClusterRelay: true}
	}
	if err := p.eventBus.EmitAsync(core.EventPublish, lifecycleCtx); err != nil {
		stream.RemovePublisherIf(p)
		slog.Error("publisher lifecycle admission failed", "module", "srt", "stream", p.streamKey, "error", err)
		return
	}

	defer func() {
		stream.RemovePublisherIf(p)
		if err := p.eventBus.EmitAsync(core.EventPublishStop, lifecycleCtx); err != nil {
			slog.Error("publisher terminal lifecycle admission failed", "module", "srt", "stream", p.streamKey, "error", err)
		}
	}()

	// Demux MPEG-TS data from SRT connection into AVFrames.
	demuxer := ts.NewDemuxer(func(frame *avframe.AVFrame) {
		if frame.FrameType == avframe.FrameTypeSequenceHeader {
			// Copy-on-write: publish a new snapshot so concurrent readers
			// never observe a partially updated struct.
			mi := *p.info.Load()
			if frame.MediaType.IsVideo() {
				mi.VideoCodec = frame.Codec
				mi.VideoSequenceHeader = frame.Payload
			} else if frame.MediaType.IsAudio() {
				mi.AudioCodec = frame.Codec
				mi.AudioSequenceHeader = frame.Payload
			}
			p.info.Store(&mi)
		}
		if !stream.WriteFrameForPublisher(p, frame) && stream.Publisher() != p {
			_ = p.Close()
		}
	})

	// SRT delivers data in message-mode chunks (typically 1316 bytes = 7 TS packets).
	buf := make([]byte, 1500)
	for {
		n, err := p.conn.Read(buf)
		if err != nil {
			break
		}
		if n > 0 {
			demuxer.Feed(buf[:n])
		}
	}
	demuxer.Flush()
}
