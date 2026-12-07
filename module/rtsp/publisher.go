package rtsp

import (
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"sort"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	pkgrtp "github.com/im-pingo/liveforge/pkg/rtp"
	pionrtp "github.com/pion/rtp/v2"
)

// RTSPPublisher implements core.Publisher for RTSP ANNOUNCE/RECORD.
type RTSPPublisher struct {
	id            string
	mediaInfo     *avframe.MediaInfo
	stream        *core.Stream
	depacketizers map[uint8]pkgrtp.Depacketizer // payloadType → depacketizer
	codecs        PTMap
	ingressMu     sync.Mutex // serializes codec/assembly state without blocking Close
	assemblers    map[uint8]*pkgrtp.AccessUnitAssembler
	mu            sync.Mutex
	closed        bool
	frameCount    int
	clocks        map[uint8]*pkgrtp.TimestampUnwrapper // independent RTP clocks per track

	// RTCP RR support
	rtcpWriter  io.Writer // TCP conn for sending RTCP
	rtcpChannel uint8     // RTCP channel (odd, e.g. 1 for video)
	rtcpCodec   avframe.CodecType
	localSSRC   uint32
	reception   map[uint8]*rtspReceptionState
	done        chan struct{}
}

type rtspReceptionState struct {
	ssrc       uint32
	highestSeq uint32
	seen       bool
}

func (s *rtspReceptionState) observe(pkt *pionrtp.Packet) {
	if !s.seen || s.ssrc != pkt.SSRC {
		s.ssrc, s.highestSeq, s.seen = pkt.SSRC, uint32(pkt.SequenceNumber), true
		return
	}
	previous := uint16(s.highestSeq) //nolint:gosec // the low 16 bits of the extended sequence number are the RTP sequence number
	delta := pkt.SequenceNumber - previous
	if delta != 0 && delta < 1<<15 {
		s.highestSeq += uint32(delta)
	}
}

// Verify interface compliance.
var _ core.Publisher = (*RTSPPublisher)(nil)

// NewRTSPPublisher creates a new RTSP publisher.
// ptMap provides the SDP-declared payload type to codec mapping.
// If ptMap is nil, default PT assignments are used as fallback.
func NewRTSPPublisher(id string, info *avframe.MediaInfo, stream *core.Stream, ptMap PTMap) (*RTSPPublisher, error) {
	p := &RTSPPublisher{
		id:            id,
		mediaInfo:     info,
		stream:        stream,
		depacketizers: make(map[uint8]pkgrtp.Depacketizer),
		codecs:        make(PTMap),
		assemblers:    make(map[uint8]*pkgrtp.AccessUnitAssembler),
		clocks:        make(map[uint8]*pkgrtp.TimestampUnwrapper),
		localSSRC:     rand.Uint32(),
		reception:     make(map[uint8]*rtspReceptionState),
		done:          make(chan struct{}),
	}

	if len(ptMap) > 0 {
		// Use SDP-declared PT mapping.
		for pt, codec := range ptMap {
			dp, err := pkgrtp.NewDepacketizer(codec)
			if err != nil {
				return nil, err
			}
			p.depacketizers[pt] = dp
			p.codecs[pt] = codec
		}
	} else {
		// Fallback: use default PT assignments.
		if info.VideoCodec != 0 {
			dp, err := pkgrtp.NewDepacketizer(info.VideoCodec)
			if err != nil {
				return nil, err
			}
			p.depacketizers[codecDefaultPT(info.VideoCodec)] = dp
			p.codecs[codecDefaultPT(info.VideoCodec)] = info.VideoCodec
		}
		if info.AudioCodec != 0 {
			dp, err := pkgrtp.NewDepacketizer(info.AudioCodec)
			if err != nil {
				return nil, err
			}
			p.depacketizers[codecDefaultPT(info.AudioCodec)] = dp
			p.codecs[codecDefaultPT(info.AudioCodec)] = info.AudioCodec
		}
	}

	return p, nil
}

func (p *RTSPPublisher) ID() string                    { return p.id }
func (p *RTSPPublisher) MediaInfo() *avframe.MediaInfo { return p.mediaInfo }

func (p *RTSPPublisher) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed = true
		if p.done != nil {
			close(p.done)
		}
	}
	return nil
}

// SetRTCPWriter configures the writer and channel for sending RTCP RR to the client.
func (p *RTSPPublisher) SetRTCPWriter(w io.Writer, rtcpChannel uint8, codec avframe.CodecType) {
	p.mu.Lock()
	p.rtcpWriter = w
	p.rtcpChannel = rtcpChannel
	p.rtcpCodec = codec
	p.mu.Unlock()
	go p.rtcpLoop()
}

// rtcpLoop sends periodic RTCP Receiver Reports to the pushing client.
func (p *RTSPPublisher) rtcpLoop() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			p.mu.Lock()
			if p.closed || p.rtcpWriter == nil {
				p.mu.Unlock()
				return
			}
			w := p.rtcpWriter
			ch := p.rtcpChannel
			codec := p.rtcpCodec
			p.mu.Unlock()
			rr := pkgrtp.BuildRR(p.localSSRC, p.receptionReports(codec))
			WriteInterleaved(w, ch, rr)
		case <-p.done:
			return
		}
	}
}

func (p *RTSPPublisher) receptionReports(codec avframe.CodecType) []pkgrtp.ReceptionReport {
	p.mu.Lock()
	defer p.mu.Unlock()
	var reports []pkgrtp.ReceptionReport
	for pt, state := range p.reception {
		if state.seen && p.codecs[pt] == codec {
			reports = append(reports, pkgrtp.ReceptionReport{SSRC: state.ssrc, HighestSeq: state.highestSeq})
		}
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].SSRC < reports[j].SSRC })
	if len(reports) > 31 {
		reports = reports[:31]
	}
	return reports
}

// FeedRTP processes an incoming RTP packet. Video access units are bounded and
// isolated by payload type. Damaged media is discarded without ending ingress;
// closed or replaced publishers still return terminal errors to the receiver.
func (p *RTSPPublisher) FeedRTP(pkt *pionrtp.Packet) error {
	p.ingressMu.Lock()
	defer p.ingressMu.Unlock()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return fmt.Errorf("RTSP publisher %s is closed", p.id)
	}
	if pkt == nil {
		p.mu.Unlock()
		return nil
	}
	dp, ok := p.depacketizers[pkt.PayloadType]
	if ok {
		if p.reception == nil {
			p.reception = make(map[uint8]*rtspReceptionState)
		}
		state := p.reception[pkt.PayloadType]
		if state == nil {
			state = &rtspReceptionState{}
			p.reception[pkt.PayloadType] = state
		}
		state.observe(pkt)
	}
	p.mu.Unlock()
	if !ok {
		slog.Debug("FeedRTP unknown PT", "module", "rtsp", "pt", pkt.PayloadType, "registered", p.registeredPTs())
		return nil
	}

	var frames []*avframe.AVFrame
	var err error
	if codec := p.codecs[pkt.PayloadType]; codec.IsVideo() {
		assembler := p.assemblers[pkt.PayloadType]
		if assembler == nil {
			assembler = pkgrtp.NewAccessUnitAssembler(codec, dp)
			p.assemblers[pkt.PayloadType] = assembler
		}
		frames, err = assembler.Push(pkt)
	} else {
		// Audio depacketizers emit complete samples; RTP Marker denotes a
		// talkspurt for several audio codecs, not the end of an access unit.
		frames, err = pkgrtp.DepacketizeFrames(dp, pkt)
	}

	// Depacketization may overlap Close or replacement. Never hold the
	// lifecycle mutex while parsing or taking a stream write lock.
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return fmt.Errorf("RTSP publisher %s is closed", p.id)
	}
	if p.stream != nil && p.stream.Publisher() != p {
		return fmt.Errorf("RTSP publisher %s no longer owns stream", p.id)
	}
	if err != nil {
		slog.Debug("dropping damaged RTP access unit", "module", "rtsp", "pt", pkt.PayloadType, "error", err)
		return nil
	}
	clock := p.clocks[pkt.PayloadType]
	if clock == nil {
		clock = &pkgrtp.TimestampUnwrapper{}
		p.clocks[pkt.PayloadType] = clock
	}
	for i, frame := range frames {
		ts := pkgrtp.FrameTimestamp(dp, pkt, i)
		clockRate := uint32(90000)
		if frame.MediaType.IsAudio() {
			info := *p.mediaInfo
			info.AudioCodec = frame.Codec
			clockRate = audioClockRate(&info)
		}
		dts := clock.Tick(ts, clockRate) * 1000 / int64(clockRate)
		frame.DTS, frame.PTS = dts, dts
		p.frameCount++
		if !p.stream.WriteFrameForPublisher(p, frame) && p.stream.Publisher() != p {
			return fmt.Errorf("RTSP publisher %s no longer owns stream", p.id)
		}
	}
	return nil
}

func (p *RTSPPublisher) registeredPTs() []uint8 {
	pts := make([]uint8, 0, len(p.depacketizers))
	for pt := range p.depacketizers {
		pts = append(pts, pt)
	}
	return pts
}

// codecDefaultPT returns the default payload type for a codec.
// Must match the PT assignments in pkg/sdp/builder.go codecRTPInfo.
func codecDefaultPT(codec avframe.CodecType) uint8 {
	switch codec {
	case avframe.CodecH264:
		return 96
	case avframe.CodecH265:
		return 97
	case avframe.CodecVP8:
		return 98
	case avframe.CodecVP9:
		return 99
	case avframe.CodecAV1:
		return 100
	case avframe.CodecAAC:
		return 101
	case avframe.CodecOpus:
		return 111
	case avframe.CodecMP3:
		return 14
	case avframe.CodecG711U:
		return 0
	case avframe.CodecG711A:
		return 8
	case avframe.CodecG722:
		return 9
	case avframe.CodecG729:
		return 18
	case avframe.CodecSpeex:
		return 102
	default:
		return 96
	}
}
