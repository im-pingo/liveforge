package cluster

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/rtspwire"
	"github.com/im-pingo/liveforge/pkg/avframe"
	pkgrtp "github.com/im-pingo/liveforge/pkg/rtp"
	"github.com/im-pingo/liveforge/pkg/sdp"
	pionrtp "github.com/pion/rtp/v2"
)

// RTSPTransport implements RelayTransport for RTSP protocol.
// It uses TCP interleaved framing for RTP data transport.
type RTSPTransport struct {
	cfg config.ClusterRTSPConfig
}

// NewRTSPTransport creates a new RTSP relay transport.
func NewRTSPTransport(cfg config.ClusterRTSPConfig) *RTSPTransport {
	return &RTSPTransport{cfg: cfg}
}

func (t *RTSPTransport) Scheme() string { return "rtsp" }

func (t *RTSPTransport) Push(ctx context.Context, targetURL string, stream *core.Stream) error {
	u, err := url.Parse(targetURL)
	if err != nil {
		return fmt.Errorf("parse URL: %w", err)
	}
	snapshot := stream.StartupSnapshot()
	if !stream.IsPublisherGeneration(snapshot.Generation) {
		return nil
	}
	relayCtx, cancelGeneration := bindRelayGeneration(ctx, snapshot)
	defer cancelGeneration()
	addr := u.Host
	if u.Port() == "" {
		addr += ":554"
	}

	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return fmt.Errorf("dial %s: %w", addr, err)
	}

	// Close conn on context cancel to unblock any blocking write.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-relayCtx.Done():
			conn.Close()
		case <-done:
			conn.Close()
		}
	}()

	rc := &rtspClient{conn: conn, br: bufio.NewReader(conn), cseq: 0}

	if !stream.IsPublisherGeneration(snapshot.Generation) {
		return nil
	}
	mi := &snapshot.MediaInfo
	sd := sdp.BuildFromMediaInfo(mi, targetURL, "0.0.0.0")
	sdpBody := sd.Marshal()
	var videoPkt, audioPkt pkgrtp.Packetizer
	var videoSession, audioSession *pkgrtp.Session
	for _, md := range sd.Media {
		codec := mi.VideoCodec
		if md.Type == "audio" {
			codec = mi.AudioCodec
		}
		packetizer, session, err := newRTSPPushTrack(codec, md)
		if err != nil {
			return fmt.Errorf("prepare %s RTP track: %w", md.Type, err)
		}
		switch md.Type {
		case "video":
			videoPkt, videoSession = packetizer, session
		case "audio":
			audioPkt, audioSession = packetizer, session
		}
	}

	// ANNOUNCE
	if err := rc.doRequest("ANNOUNCE", targetURL, map[string]string{
		"Content-Type":   "application/sdp",
		"Content-Length": strconv.Itoa(len(sdpBody)),
	}, sdpBody); err != nil {
		return fmt.Errorf("ANNOUNCE: %w", err)
	}

	// SETUP for each track (TCP interleaved)
	channel := uint8(0)
	videoChannel, audioChannel := -1, -1
	usedChannels := make(map[uint8]bool)
	for i, md := range sd.Media {
		transport := fmt.Sprintf("RTP/AVP/TCP;unicast;interleaved=%d-%d", channel, channel+1)
		trackURL := fmt.Sprintf("%s/trackID=%d", targetURL, i)
		resp, err := rc.doRequestWithResponse("SETUP", trackURL, map[string]string{
			"Transport": transport,
		}, nil)
		if err != nil {
			return fmt.Errorf("SETUP track %d: %w", i, err)
		}
		rtpChannel, rtcpChannel, err := parseRTSPInterleaved(resp.headers.Get("Transport"))
		if err != nil {
			return fmt.Errorf("SETUP track %d: invalid interleaved channels: %w", i, err)
		}
		if usedChannels[rtpChannel] || usedChannels[rtcpChannel] {
			return fmt.Errorf("SETUP track %d: duplicate interleaved channels %d-%d", i, rtpChannel, rtcpChannel)
		}
		usedChannels[rtpChannel], usedChannels[rtcpChannel] = true, true
		if md.Type == "video" {
			videoChannel = int(rtpChannel)
		} else if md.Type == "audio" {
			audioChannel = int(rtpChannel)
		}
		channel += 2
	}

	// RECORD
	if err := rc.doRequest("RECORD", targetURL, map[string]string{
		"Range": "npt=0.000-",
	}, nil); err != nil {
		return fmt.Errorf("RECORD: %w", err)
	}

	slog.Info("rtsp relay push connected", "module", "cluster", "target", statusEndpoint(targetURL))
	markRelayConnected(relayCtx)
	if !stream.IsPublisherGeneration(snapshot.Generation) {
		return nil
	}

	for _, frame := range snapshot.ReplayFrames {
		if !stream.IsPublisherGeneration(snapshot.Generation) {
			return nil
		}
		if frame.FrameType == avframe.FrameTypeSequenceHeader {
			continue
		}
		var pkt pkgrtp.Packetizer
		var session *pkgrtp.Session
		var ch int
		if frame.MediaType.IsVideo() && videoPkt != nil && videoChannel >= 0 {
			pkt, session, ch = videoPkt, videoSession, videoChannel
		} else if frame.MediaType.IsAudio() && audioPkt != nil && audioChannel >= 0 {
			pkt, session, ch = audioPkt, audioSession, audioChannel
		} else {
			continue
		}
		if err := t.sendRTSPFrame(relayCtx, conn, frame, pkt, session, ch); err != nil {
			return err
		}
	}

	reader := stream.RingBuffer().NewReaderAt(snapshot.LiveCursor)
	for {
		frame, ok, readErr := core.ReadFrameContext(relayCtx, reader)
		if readErr != nil {
			return fmt.Errorf("source ring continuity lost: %w", readErr)
		}
		if !ok {
			return nil
		}
		if !stream.IsPublisherGeneration(snapshot.Generation) {
			return nil
		}

		if frame.FrameType == avframe.FrameTypeSequenceHeader {
			continue
		}

		var pkt pkgrtp.Packetizer
		var session *pkgrtp.Session
		var ch int

		if frame.MediaType.IsVideo() && videoPkt != nil && videoChannel >= 0 {
			pkt = videoPkt
			session = videoSession
			ch = videoChannel
		} else if frame.MediaType.IsAudio() && audioPkt != nil && audioChannel >= 0 {
			pkt = audioPkt
			session = audioSession
			ch = audioChannel
		} else {
			continue
		}

		if err := t.sendRTSPFrame(relayCtx, conn, frame, pkt, session, ch); err != nil {
			return err
		}
	}
}

func newRTSPPushTrack(codec avframe.CodecType, md *sdp.MediaDescription) (pkgrtp.Packetizer, *pkgrtp.Session, error) {
	if len(md.Formats) == 0 {
		return nil, nil, fmt.Errorf("missing valid SDP payload type")
	}
	payloadType := md.Formats[0]
	if payloadType < 0 || payloadType > 127 {
		return nil, nil, fmt.Errorf("missing valid SDP payload type")
	}
	rtpMap := md.RTPMap(payloadType)
	if rtpMap == nil {
		return nil, nil, fmt.Errorf("missing valid SDP RTP clock")
	}
	clockRate := rtpMap.ClockRate
	if clockRate <= 0 || uint64(clockRate) > uint64(^uint32(0)) {
		return nil, nil, fmt.Errorf("missing valid SDP RTP clock")
	}
	packetizer, err := pkgrtp.NewPacketizer(codec)
	if err != nil {
		return nil, nil, err
	}
	return packetizer, pkgrtp.NewSession(uint8(payloadType), uint32(clockRate)), nil
}

func (t *RTSPTransport) sendRTSPFrame(ctx context.Context, conn io.Writer, frame *avframe.AVFrame, pkt pkgrtp.Packetizer, session *pkgrtp.Session, channel int) error {
	rtpPackets, err := pkt.Packetize(frame, pkgrtp.DefaultMTU)
	if err != nil {
		return fmt.Errorf("packetize RTSP frame: %w", err)
	}
	if len(rtpPackets) == 0 {
		return fmt.Errorf("packetize RTSP frame: no RTP packets")
	}
	for _, p := range rtpPackets {
		if p == nil {
			return fmt.Errorf("packetize RTSP frame: nil RTP packet")
		}
	}
	session.WrapPackets(rtpPackets, frame.DTS)
	for _, p := range rtpPackets {
		raw, err := p.Marshal()
		if err != nil {
			return fmt.Errorf("marshal RTSP RTP packet: %w", err)
		}
		if err := writeInterleaved(conn, uint8(channel), raw); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("write interleaved: %w", err)
		}
		recordRelayBytes(ctx, int64(len(raw)+4))
	}
	return nil
}

func (t *RTSPTransport) Pull(ctx context.Context, sourceURL string, stream *core.Stream) error {
	u, err := url.Parse(sourceURL)
	if err != nil {
		return fmt.Errorf("parse URL: %w", err)
	}
	addr := u.Host
	if u.Port() == "" {
		addr += ":554"
	}

	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return fmt.Errorf("dial %s: %w", addr, err)
	}

	// Close conn on context cancel to unblock blocking reads.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-done:
			conn.Close()
		}
	}()

	rc := &rtspClient{conn: conn, br: bufio.NewReader(conn), cseq: 0}

	// DESCRIBE
	resp, err := rc.doRequestWithResponse("DESCRIBE", sourceURL, map[string]string{
		"Accept": "application/sdp",
	}, nil)
	if err != nil {
		return fmt.Errorf("DESCRIBE: %w", err)
	}

	sd, err := sdp.Parse(resp.body)
	if err != nil {
		return fmt.Errorf("parse SDP: %w", err)
	}

	mi := sdpToMediaInfo(sd)
	requestedTracks, err := newRTSPPullTracks(sd)
	if err != nil {
		return fmt.Errorf("prepare RTP tracks: %w", err)
	}

	// SETUP for each track (TCP interleaved)
	channel := uint8(0)
	tracks := make(map[uint8]map[uint8]*rtspPullTrack)
	usedChannels := make(map[uint8]bool)
	for i := range sd.Media {
		transport := fmt.Sprintf("RTP/AVP/TCP;unicast;interleaved=%d-%d", channel, channel+1)
		trackURL := fmt.Sprintf("%s/trackID=%d", sourceURL, i)
		resp, err := rc.doRequestWithResponse("SETUP", trackURL, map[string]string{
			"Transport": transport,
		}, nil)
		if err != nil {
			return fmt.Errorf("SETUP track %d: %w", i, err)
		}
		rtpChannel, rtcpChannel, err := parseRTSPInterleaved(resp.headers.Get("Transport"))
		if err != nil {
			return fmt.Errorf("SETUP track %d: invalid interleaved channels: %w", i, err)
		}
		if usedChannels[rtpChannel] || usedChannels[rtcpChannel] {
			return fmt.Errorf("SETUP track %d: duplicate interleaved channels %d-%d", i, rtpChannel, rtcpChannel)
		}
		usedChannels[rtpChannel], usedChannels[rtcpChannel] = true, true
		tracks[rtpChannel] = requestedTracks[channel]
		channel += 2
	}

	// PLAY
	if err := rc.doRequest("PLAY", sourceURL, map[string]string{
		"Range": "npt=0.000-",
	}, nil); err != nil {
		return fmt.Errorf("PLAY: %w", err)
	}

	slog.Info("rtsp relay pull connected", "module", "cluster", "source", statusEndpoint(sourceURL))
	markRelayConnected(ctx)

	pub := newOriginPublisher("rtsp-pull", stream.Key(), mi)
	if err := stream.SetPublisher(pub); err != nil {
		return fmt.Errorf("set publisher: %w", err)
	}
	defer stream.RemovePublisherIf(pub)

	for {
		ch, data, err := readInterleaved(rc.br)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("read interleaved: %w", err)
		}

		trackMap, ok := tracks[ch]
		if !ok {
			continue
		}
		recordRelayBytes(ctx, int64(len(data)+4))

		var pkt pionrtp.Packet
		if err := pkt.Unmarshal(data); err != nil {
			continue
		}

		track, ok := trackMap[pkt.PayloadType]
		if !ok {
			continue
		}
		frames, err := track.decode(&pkt)
		if err != nil {
			continue
		}
		for _, frame := range frames {
			if !stream.WriteFrameForPublisher(pub, frame) && stream.Publisher() != pub {
				return nil
			}
		}
	}
}

type rtspPullTrack struct {
	depacketizer pkgrtp.Depacketizer
	assembler    *pkgrtp.AccessUnitAssembler
	clockRate    uint32
	clock        pkgrtp.TimestampUnwrapper
}

func newRTSPPullTracks(sd *sdp.SessionDescription) (map[uint8]map[uint8]*rtspPullTrack, error) {
	tracks := make(map[uint8]map[uint8]*rtspPullTrack)
	for i, md := range sd.Media {
		if i > 127 {
			return nil, fmt.Errorf("too many RTSP tracks")
		}
		channel := uint8(i * 2)
		tracks[channel] = make(map[uint8]*rtspPullTrack)
		for _, pt := range md.Formats {
			if pt < 0 || pt > 127 {
				continue
			}
			rtpMap := md.RTPMap(pt)
			if rtpMap == nil || rtpMap.ClockRate <= 0 || uint64(rtpMap.ClockRate) > uint64(^uint32(0)) {
				continue
			}
			codec := encodingNameToCodec(rtpMap.EncodingName)
			if codec == 0 || (md.Type != "video" && md.Type != "audio") || (md.Type == "video") != codec.IsVideo() {
				continue
			}
			depacketizer, err := pkgrtp.NewDepacketizer(codec)
			if err != nil {
				return nil, err
			}
			track := &rtspPullTrack{depacketizer: depacketizer, clockRate: uint32(rtpMap.ClockRate)}
			if codec.IsVideo() {
				track.assembler = pkgrtp.NewAccessUnitAssembler(codec, depacketizer)
			}
			tracks[channel][uint8(pt)] = track
		}
	}
	return tracks, nil
}

func (t *rtspPullTrack) decode(pkt *pionrtp.Packet) ([]*avframe.AVFrame, error) {
	var frames []*avframe.AVFrame
	var err error
	if t.assembler != nil {
		frames, err = t.assembler.Push(pkt)
	} else {
		frames, err = pkgrtp.DepacketizeFrames(t.depacketizer, pkt)
	}
	if err != nil {
		return nil, err
	}
	valid := frames[:0]
	for _, frame := range frames {
		if frame != nil && len(frame.Payload) > 0 {
			valid = append(valid, frame)
		}
	}
	frames = valid
	for i, frame := range frames {
		ts := pkgrtp.FrameTimestamp(t.depacketizer, pkt, i)
		dts := t.clock.Tick(ts, t.clockRate) * 1000 / int64(t.clockRate)
		frame.DTS, frame.PTS = dts, dts
	}
	return frames, nil
}

func parseRTSPInterleaved(transport string) (uint8, uint8, error) {
	for _, alternative := range strings.Split(transport, ",") {
		parts := strings.Split(alternative, ";")
		if !strings.EqualFold(strings.TrimSpace(parts[0]), "RTP/AVP/TCP") {
			continue
		}
		for _, part := range parts[1:] {
			key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok || !strings.EqualFold(key, "interleaved") {
				continue
			}
			first, second, ok := strings.Cut(value, "-")
			if !ok {
				break
			}
			rtpChannel, errRTP := strconv.Atoi(strings.TrimSpace(first))
			rtcpChannel, errRTCP := strconv.Atoi(strings.TrimSpace(second))
			if errRTP == nil && errRTCP == nil && rtpChannel >= 0 && rtpChannel <= 255 && rtcpChannel >= 0 && rtcpChannel <= 255 && rtpChannel != rtcpChannel {
				return uint8(rtpChannel), uint8(rtcpChannel), nil
			}
			break
		}
	}
	return 0, 0, fmt.Errorf("missing valid RTP/AVP/TCP interleaved pair")
}

func (t *RTSPTransport) Close() error { return nil }

// --- Minimal RTSP client ---

type rtspClient struct {
	conn net.Conn
	br   *bufio.Reader
	cseq int
}

type rtspResponse struct {
	statusCode int
	headers    http.Header
	body       []byte
}

func (rc *rtspClient) doRequest(method, reqURL string, headers map[string]string, body []byte) error {
	_, err := rc.doRequestWithResponse(method, reqURL, headers, body)
	return err
}

func (rc *rtspClient) doRequestWithResponse(method, reqURL string, headers map[string]string, body []byte) (*rtspResponse, error) {
	rc.cseq++

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s %s RTSP/1.0\r\n", method, reqURL))
	sb.WriteString(fmt.Sprintf("CSeq: %d\r\n", rc.cseq))
	for k, v := range headers {
		sb.WriteString(fmt.Sprintf("%s: %s\r\n", k, v))
	}
	if body != nil && headers["Content-Length"] == "" {
		sb.WriteString(fmt.Sprintf("Content-Length: %d\r\n", len(body)))
	}
	sb.WriteString("\r\n")

	if _, err := rc.conn.Write([]byte(sb.String())); err != nil {
		return nil, err
	}
	if body != nil {
		if _, err := rc.conn.Write(body); err != nil {
			return nil, err
		}
	}

	return rc.readResponse()
}

func (rc *rtspClient) readResponse() (*rtspResponse, error) {
	line, headers, err := rtspwire.ReadHead(rc.br)
	if err != nil {
		return nil, fmt.Errorf("read status line: %w", err)
	}
	parts := strings.SplitN(line, " ", 3)
	if len(parts) < 2 {
		return nil, fmt.Errorf("malformed status line: %q", line)
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("parse status code: %w", err)
	}

	resp := &rtspResponse{
		statusCode: code,
		headers:    headers,
	}
	resp.body, err = rtspwire.ReadBody(rc.br, resp.headers)
	if err != nil {
		return nil, err
	}

	if resp.statusCode >= 400 {
		return resp, fmt.Errorf("RTSP error %d", resp.statusCode)
	}

	return resp, nil
}

// writeInterleaved writes an RTP/RTCP packet using TCP interleaved framing ($).
func writeInterleaved(w io.Writer, channel uint8, data []byte) error {
	header := [4]byte{'$', channel, 0, 0}
	binary.BigEndian.PutUint16(header[2:], uint16(len(data)))
	_, err := (&net.Buffers{header[:], data}).WriteTo(w)
	return err
}

// readInterleaved reads a TCP interleaved frame ($ marker).
func readInterleaved(r *bufio.Reader) (channel uint8, data []byte, err error) {
	marker, err := r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	if marker != '$' {
		return 0, nil, fmt.Errorf("expected '$' marker, got 0x%02x", marker)
	}
	channel, err = r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	var lenBuf [2]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return 0, nil, err
	}
	length := binary.BigEndian.Uint16(lenBuf[:])
	data = make([]byte, length)
	if _, err := io.ReadFull(r, data); err != nil {
		return 0, nil, err
	}
	return channel, data, nil
}

// sdpToMediaInfo extracts MediaInfo from a parsed SDP.
func sdpToMediaInfo(sd *sdp.SessionDescription) *avframe.MediaInfo {
	info := &avframe.MediaInfo{}
	for _, md := range sd.Media {
		if len(md.Formats) == 0 {
			continue
		}
		pt := md.Formats[0]
		rtpMap := md.RTPMap(pt)
		if rtpMap == nil {
			continue
		}
		codec := encodingNameToCodec(rtpMap.EncodingName)
		if codec == 0 {
			continue
		}
		switch md.Type {
		case "video":
			if info.VideoCodec == 0 {
				info.VideoCodec = codec
				if codec == avframe.CodecH264 {
					info.VideoSequenceHeader = sdp.ParseH264SPropParameterSets(md.FMTP(pt))
				}
			}
		case "audio":
			if info.AudioCodec == 0 {
				info.AudioCodec = codec
				info.SampleRate = rtpMap.ClockRate
				info.Channels = rtpMap.Channels
				if info.Channels == 0 {
					info.Channels = 1
				}
				if codec == avframe.CodecAAC {
					info.AudioSequenceHeader = sdp.ParseAACConfig(md.FMTP(pt))
				}
			}
		}
	}
	return info
}

// buildPTMap creates a payload-type-to-codec map from SDP.
func buildPTMap(sd *sdp.SessionDescription) map[uint8]avframe.CodecType {
	ptMap := make(map[uint8]avframe.CodecType)
	for _, md := range sd.Media {
		for _, pt := range md.Formats {
			rtpMap := md.RTPMap(pt)
			if rtpMap == nil {
				continue
			}
			codec := encodingNameToCodec(rtpMap.EncodingName)
			if codec != 0 && pt >= 0 && pt <= 127 {
				ptMap[uint8(pt)] = codec
			}
		}
	}
	return ptMap
}

var encodingNames = map[string]avframe.CodecType{
	"H264":          avframe.CodecH264,
	"H265":          avframe.CodecH265,
	"VP8":           avframe.CodecVP8,
	"VP9":           avframe.CodecVP9,
	"AV1":           avframe.CodecAV1,
	"MPEG4-GENERIC": avframe.CodecAAC,
	"MP4A-LATM":     avframe.CodecAAC,
	"OPUS":          avframe.CodecOpus,
	"MPA":           avframe.CodecMP3,
	"PCMU":          avframe.CodecG711U,
	"PCMA":          avframe.CodecG711A,
	"G722":          avframe.CodecG722,
	"G729":          avframe.CodecG729,
	"SPEEX":         avframe.CodecSpeex,
}

func encodingNameToCodec(name string) avframe.CodecType {
	return encodingNames[strings.ToUpper(name)]
}

func defaultClusterRTSPConfig() config.ClusterRTSPConfig {
	return config.ClusterRTSPConfig{Transport: "tcp"}
}
