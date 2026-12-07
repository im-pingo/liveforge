package cluster

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/internal/rtspwire"
	"github.com/im-pingo/liveforge/pkg/avframe"
	pkgrtp "github.com/im-pingo/liveforge/pkg/rtp"
	"github.com/im-pingo/liveforge/pkg/sdp"
	pionrtp "github.com/pion/rtp/v2"
)

func TestRTSPTransportScheme(t *testing.T) {
	cfg := defaultClusterRTSPConfig()
	tr := NewRTSPTransport(cfg)
	if tr.Scheme() != "rtsp" {
		t.Errorf("Scheme = %q, want %q", tr.Scheme(), "rtsp")
	}
}

func TestRTSPTransportPushBadURL(t *testing.T) {
	cfg := defaultClusterRTSPConfig()
	tr := NewRTSPTransport(cfg)
	defer tr.Close()

	hub, _ := newTestHub()
	stream, _ := hub.GetOrCreate("live/test")
	if err := stream.SetPublisher(&originPublisher{id: "rtsp-bad-url", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	err := tr.Push(ctx, "rtsp://127.0.0.1:19999/live/test", stream)
	if err == nil {
		t.Error("expected error for connection to non-existent server")
	}
}

func TestRTSPTransportPullBadURL(t *testing.T) {
	cfg := defaultClusterRTSPConfig()
	tr := NewRTSPTransport(cfg)
	defer tr.Close()

	hub, _ := newTestHub()
	stream, _ := hub.GetOrCreate("live/test")

	ctx := context.Background()
	err := tr.Pull(ctx, "rtsp://127.0.0.1:19999/live/test", stream)
	if err == nil {
		t.Error("expected error for connection to non-existent server")
	}
}

func TestRTSPTransportInterfaceCompliance(t *testing.T) {
	cfg := defaultClusterRTSPConfig()
	var _ RelayTransport = NewRTSPTransport(cfg)
}

func TestWriteReadInterleaved(t *testing.T) {
	var buf bytes.Buffer
	payload := []byte{0x80, 0x60, 0x00, 0x01, 0x00, 0x00, 0x00, 0xA0}

	if err := writeInterleaved(&buf, 0, payload); err != nil {
		t.Fatalf("writeInterleaved: %v", err)
	}

	// Verify framing: '$' + channel + 2-byte length + payload
	data := buf.Bytes()
	if data[0] != '$' {
		t.Errorf("marker = 0x%02x, want '$'", data[0])
	}
	if data[1] != 0 {
		t.Errorf("channel = %d, want 0", data[1])
	}
	length := binary.BigEndian.Uint16(data[2:4])
	if int(length) != len(payload) {
		t.Errorf("length = %d, want %d", length, len(payload))
	}

	// Read back
	br := bufio.NewReader(&buf)
	// Reset buffer with same data
	buf.Reset()
	buf.Write(data)
	br = bufio.NewReader(&buf)

	ch, readData, err := readInterleaved(br)
	if err != nil {
		t.Fatalf("readInterleaved: %v", err)
	}
	if ch != 0 {
		t.Errorf("channel = %d, want 0", ch)
	}
	if !bytes.Equal(readData, payload) {
		t.Errorf("data mismatch: got %x, want %x", readData, payload)
	}
}

func TestReadInterleavedBadMarker(t *testing.T) {
	buf := bytes.NewBuffer([]byte{0x00, 0x00, 0x00, 0x04, 0x01, 0x02, 0x03, 0x04})
	br := bufio.NewReader(buf)
	_, _, err := readInterleaved(br)
	if err == nil {
		t.Error("expected error for bad marker byte")
	}
}

func TestEncodingNameToCodec(t *testing.T) {
	tests := []struct {
		name  string
		codec avframe.CodecType
	}{
		{"H264", avframe.CodecH264},
		{"h264", avframe.CodecH264},
		{"H265", avframe.CodecH265},
		{"OPUS", avframe.CodecOpus},
		{"PCMU", avframe.CodecG711U},
		{"PCMA", avframe.CodecG711A},
		{"MPEG4-GENERIC", avframe.CodecAAC},
		{"unknown", 0},
	}
	for _, tt := range tests {
		got := encodingNameToCodec(tt.name)
		if got != tt.codec {
			t.Errorf("encodingNameToCodec(%q) = %v, want %v", tt.name, got, tt.codec)
		}
	}
}

func TestSdpToMediaInfo(t *testing.T) {
	mi := &avframe.MediaInfo{
		VideoCodec: avframe.CodecH264,
		AudioCodec: avframe.CodecAAC,
		SampleRate: 44100,
	}
	sd := sdp.BuildFromMediaInfo(mi, "rtsp://localhost/live/test", "0.0.0.0")

	parsed := sdpToMediaInfo(sd)
	if parsed.VideoCodec != avframe.CodecH264 {
		t.Errorf("VideoCodec = %v, want H264", parsed.VideoCodec)
	}
	if parsed.AudioCodec != avframe.CodecAAC {
		t.Errorf("AudioCodec = %v, want AAC", parsed.AudioCodec)
	}
}

func TestBuildPTMap(t *testing.T) {
	mi := &avframe.MediaInfo{
		VideoCodec: avframe.CodecH264,
		AudioCodec: avframe.CodecOpus,
		SampleRate: 48000,
	}
	sd := sdp.BuildFromMediaInfo(mi, "rtsp://localhost/live/test", "0.0.0.0")

	ptMap := buildPTMap(sd)
	if len(ptMap) == 0 {
		t.Fatal("ptMap is empty")
	}

	// Verify that at least one entry maps to H264 and one to Opus
	var hasH264, hasOpus bool
	for _, codec := range ptMap {
		if codec == avframe.CodecH264 {
			hasH264 = true
		}
		if codec == avframe.CodecOpus {
			hasOpus = true
		}
	}
	if !hasH264 {
		t.Error("ptMap missing H264")
	}
	if !hasOpus {
		t.Error("ptMap missing Opus")
	}
}

func TestDefaultClusterRTSPConfig(t *testing.T) {
	cfg := defaultClusterRTSPConfig()
	if cfg.Transport != "tcp" {
		t.Errorf("Transport = %q, want %q", cfg.Transport, "tcp")
	}
}

func TestRTSPTransportClose(t *testing.T) {
	cfg := defaultClusterRTSPConfig()
	tr := NewRTSPTransport(cfg)
	if err := tr.Close(); err != nil {
		t.Errorf("Close() = %v, want nil", err)
	}
}

func TestRTSPPushTracksUseSDPPayloadAndClock(t *testing.T) {
	info := &avframe.MediaInfo{VideoCodec: avframe.CodecH265, AudioCodec: avframe.CodecAAC, SampleRate: 44100}
	sd := sdp.BuildFromMediaInfo(info, "rtsp://localhost/live/test", "0.0.0.0")
	for _, md := range sd.Media {
		codec := info.VideoCodec
		if md.Type == "audio" {
			codec = info.AudioCodec
		}
		_, session, err := newRTSPPushTrack(codec, md)
		if err != nil {
			t.Fatal(err)
		}
		if int(session.PayloadType) != md.Formats[0] || int64(session.ClockRate) != int64(md.RTPMap(md.Formats[0]).ClockRate) {
			t.Fatalf("%s RTP PT/clock = %d/%d, SDP = %d/%d", md.Type, session.PayloadType, session.ClockRate, md.Formats[0], md.RTPMap(md.Formats[0]).ClockRate)
		}
	}
}

func TestRTSPRejectsOutOfRangeClock(t *testing.T) {
	sd := sdp.BuildFromMediaInfo(&avframe.MediaInfo{VideoCodec: avframe.CodecH264}, "rtsp://localhost/live/test", "0.0.0.0")
	for i, attribute := range sd.Media[0].Attributes {
		if attribute.Key == "rtpmap" {
			sd.Media[0].Attributes[i].Value = "96 H264/4294967296"
		}
	}
	if _, _, err := newRTSPPushTrack(avframe.CodecH264, sd.Media[0]); err == nil {
		t.Fatal("accepted RTP clock that overflows uint32")
	}
	tracks, err := newRTSPPullTracks(sd)
	if err != nil || len(tracks[0]) != 0 {
		t.Fatalf("accepted origin RTP clock: tracks=%v error=%v", tracks, err)
	}
}

func TestRTSPPullTrackAssemblesAndTimestamps(t *testing.T) {
	info := &avframe.MediaInfo{VideoCodec: avframe.CodecH264, AudioCodec: avframe.CodecG711A, SampleRate: 8000}
	tracks, err := newRTSPPullTracks(sdp.BuildFromMediaInfo(info, "rtsp://localhost/live/test", "0.0.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	video := tracks[0][96]
	packet := func(seq uint16, ts uint32, marker bool, payload ...byte) *pionrtp.Packet {
		return &pionrtp.Packet{Header: pionrtp.Header{PayloadType: 96, SSRC: 42, SequenceNumber: seq, Timestamp: ts, Marker: marker}, Payload: payload}
	}
	frames, err := video.decode(packet(1, 90000, false, 0x67, 0x42, 0xc0, 0x0d))
	if err != nil || len(frames) != 0 {
		t.Fatalf("early video output: %d frames, %v", len(frames), err)
	}
	frames, err = video.decode(packet(2, 90000, true, 0x65, 0xaa))
	if err != nil || len(frames) != 1 || frames[0].FrameType != avframe.FrameTypeKeyframe || frames[0].DTS != 0 {
		t.Fatalf("first assembled video unit: %+v, %v", frames, err)
	}
	frames, err = video.decode(packet(3, 99000, true, 0x41, 0xbb))
	if err != nil || len(frames) != 1 || frames[0].DTS != 100 || frames[0].PTS != 100 {
		t.Fatalf("next video timestamp: %+v, %v", frames, err)
	}
	frames, err = tracks[2][8].decode(&pionrtp.Packet{Header: pionrtp.Header{PayloadType: 8, Timestamp: 8000}, Payload: []byte{0x12}})
	if err != nil || len(frames) != 1 || frames[0].DTS != 0 {
		t.Fatalf("first audio packet: %+v, %v", frames, err)
	}
	frames, err = tracks[2][8].decode(&pionrtp.Packet{Header: pionrtp.Header{PayloadType: 8, Timestamp: 8160}, Payload: []byte{0x12}})
	if err != nil || len(frames) != 1 || frames[0].DTS != 20 {
		t.Fatalf("audio clock step: %+v, %v", frames, err)
	}
}

func TestRTSPPullSDPProvidesStartupHeaders(t *testing.T) {
	videoHeader := []byte{1, 0x42, 0xc0, 0x0d, 0xff, 0xe1, 0, 4, 0x67, 0x42, 0xc0, 0x0d, 1, 0, 3, 0x68, 0xcb, 0x83}
	audioHeader := []byte{0x12, 0x10}
	info := &avframe.MediaInfo{
		VideoCodec: avframe.CodecH264, VideoSequenceHeader: videoHeader,
		AudioCodec: avframe.CodecAAC, AudioSequenceHeader: audioHeader, SampleRate: 44100,
	}
	sd := sdp.BuildFromMediaInfo(info, "rtsp://localhost/live/test", "0.0.0.0")
	parsed, err := sdp.Parse(sd.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	pulled := sdpToMediaInfo(parsed)
	if !bytes.Equal(pulled.VideoSequenceHeader, videoHeader) || !bytes.Equal(pulled.AudioSequenceHeader, audioHeader) {
		t.Fatalf("RTSP SDP lost startup headers: video=%x audio=%x", pulled.VideoSequenceHeader, pulled.AudioSequenceHeader)
	}
	hub, _ := newTestHub()
	stream, _ := hub.GetOrCreate("live/rtsp-startup")
	if err := stream.SetPublisher(newOriginPublisher("rtsp-pull", stream.Key(), pulled)); err != nil {
		t.Fatal(err)
	}
	if !stream.StartupSnapshot().Ready || stream.VideoSeqHeader() == nil || stream.AudioSeqHeader() == nil {
		t.Fatal("RTSP origin stream is not ready from SDP codec configuration")
	}
}

func TestRTSPPullTrackIgnoresDamagedFirstTimestamp(t *testing.T) {
	info := &avframe.MediaInfo{AudioCodec: avframe.CodecAAC, SampleRate: 44100}
	tracks, err := newRTSPPullTracks(sdp.BuildFromMediaInfo(info, "rtsp://localhost/live/test", "0.0.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	track := tracks[0][101]
	if frames, decodeErr := track.decode(&pionrtp.Packet{Header: pionrtp.Header{PayloadType: 101, Timestamp: 8000}, Payload: []byte{0}}); decodeErr == nil || len(frames) != 0 {
		t.Fatalf("malformed first packet: frames=%v error=%v", frames, decodeErr)
	}
	if frames, decodeErr := track.decode(&pionrtp.Packet{Header: pionrtp.Header{PayloadType: 101, Timestamp: 8000}, Payload: []byte{0, 16, 0, 0}}); decodeErr == nil || len(frames) != 0 {
		t.Fatalf("empty first AU: frames=%v error=%v", frames, decodeErr)
	}
	frames, err := track.decode(&pionrtp.Packet{Header: pionrtp.Header{PayloadType: 101, Timestamp: 0}, Payload: []byte{0, 16, 0, 8, 0xaa}})
	if err != nil || len(frames) != 1 || frames[0].DTS != 0 {
		t.Fatalf("first valid AAC sample DTS: frames=%v error=%v", frames, err)
	}
}

func TestRTSPPullFromPeerPreservesStartupAndMedia(t *testing.T) {
	info := &avframe.MediaInfo{
		VideoCodec:          avframe.CodecH264,
		VideoSequenceHeader: []byte{1, 0x42, 0xc0, 0x0d, 0xff, 0xe1, 0, 4, 0x67, 0x42, 0xc0, 0x0d, 1, 0, 3, 0x68, 0xcb, 0x83},
		AudioCodec:          avframe.CodecAAC, AudioSequenceHeader: []byte{0x12, 0x10}, SampleRate: 44100,
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := "rtsp://" + listener.Addr().String() + "/live/test"
	sdpBody := sdp.BuildFromMediaInfo(info, address, "0.0.0.0").Marshal()
	peerDone := make(chan error, 1)
	releasePeer := make(chan struct{})
	defer close(releasePeer)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			peerDone <- err
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		setupIndex := 0
		for _, method := range []string{"DESCRIBE", "SETUP", "SETUP", "PLAY"} {
			line, err := reader.ReadString('\n')
			if err != nil {
				peerDone <- err
				return
			}
			if !strings.HasPrefix(line, method+" ") {
				peerDone <- fmt.Errorf("RTSP request = %q, want %s", line, method)
				return
			}
			for {
				line, err = reader.ReadString('\n')
				if err != nil {
					peerDone <- err
					return
				}
				if line == "\r\n" {
					break
				}
			}
			response := "RTSP/1.0 200 OK\r\nCSeq: 1\r\nContent-Length: 0\r\n\r\n"
			switch method {
			case "DESCRIBE":
				response = fmt.Sprintf("RTSP/1.0 200 OK\r\nCSeq: 1\r\nContent-Length: %d\r\n\r\n%s", len(sdpBody), sdpBody)
			case "SETUP":
				channel := 4 + setupIndex*2
				response = fmt.Sprintf("RTSP/1.0 200 OK\r\nCSeq: 1\r\nTransport: RTP/AVP/TCP;unicast;interleaved=%d-%d\r\nContent-Length: 0\r\n\r\n", channel, channel+1)
				setupIndex++
			}
			if _, err := conn.Write([]byte(response)); err != nil {
				peerDone <- err
				return
			}
		}
		packets := []struct {
			channel uint8
			packet  *pionrtp.Packet
		}{
			{4, &pionrtp.Packet{Header: pionrtp.Header{Version: 2, PayloadType: 96, SSRC: 1, SequenceNumber: 1, Timestamp: 90000, Marker: true}, Payload: []byte{0x65, 0xaa}}},
			{6, &pionrtp.Packet{Header: pionrtp.Header{Version: 2, PayloadType: 101, SSRC: 2, SequenceNumber: 1, Timestamp: 44100, Marker: true}, Payload: []byte{0, 16, 0, 8, 0xaa}}},
		}
		for _, item := range packets {
			raw, err := item.packet.Marshal()
			if err == nil {
				err = writeInterleaved(conn, item.channel, raw)
			}
			if err != nil {
				peerDone <- err
				return
			}
		}
		peerDone <- nil
		<-releasePeer
	}()
	hub, _ := newTestHub()
	stream, _ := hub.GetOrCreate("live/rtsp-origin")
	mediaReader := stream.RingBuffer().NewReader()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pullDone := make(chan error, 1)
	go func() { pullDone <- NewRTSPTransport(defaultClusterRTSPConfig()).Pull(ctx, address, stream) }()
	select {
	case err := <-peerDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("RTSP peer handshake timed out")
	}
	for _, want := range []avframe.MediaType{avframe.MediaTypeVideo, avframe.MediaTypeAudio} {
		frame, ok := mediaReader.ReadContext(ctx)
		if !ok || frame.MediaType != want || frame.DTS != 0 {
			t.Fatalf("pulled media = %+v, want type %v at DTS 0", frame, want)
		}
	}
	if !stream.StartupSnapshot().Ready || stream.VideoSeqHeader() == nil || stream.AudioSeqHeader() == nil {
		t.Fatal("pulled stream lacks SDP startup headers")
	}
	cancel()
	if err := <-pullDone; err != nil {
		t.Fatal(err)
	}
}

func TestRTSPPushUsesNegotiatedInterleavedChannel(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := "rtsp://" + listener.Addr().String() + "/live/test"
	channelResult := make(chan int, 1)
	recordReady := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			channelResult <- -1
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		for _, method := range []string{"ANNOUNCE", "SETUP", "RECORD"} {
			line, headers, readErr := rtspwire.ReadHead(reader)
			if readErr != nil || !strings.HasPrefix(line, method+" ") {
				channelResult <- -1
				return
			}
			if _, err = rtspwire.ReadBody(reader, headers); err != nil {
				channelResult <- -1
				return
			}
			response := "RTSP/1.0 200 OK\r\nCSeq: 1\r\nContent-Length: 0\r\n\r\n"
			if method == "SETUP" {
				response = "RTSP/1.0 200 OK\r\nCSeq: 1\r\nTransport: RTP/AVP/TCP;unicast;interleaved=4-5\r\nContent-Length: 0\r\n\r\n"
			}
			if _, err = conn.Write([]byte(response)); err != nil {
				channelResult <- -1
				return
			}
		}
		close(recordReady)
		channel, _, err := readInterleaved(reader)
		if err != nil {
			channelResult <- -1
			return
		}
		channelResult <- int(channel)
	}()
	hub, _ := newTestHub()
	stream, _ := hub.GetOrCreate("live/rtsp-push-remap")
	pub := newOriginPublisher("test", stream.Key(), &avframe.MediaInfo{VideoCodec: avframe.CodecH264})
	if err := stream.SetPublisher(pub); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pushDone := make(chan error, 1)
	go func() { pushDone <- NewRTSPTransport(defaultClusterRTSPConfig()).Push(ctx, address, stream) }()
	select {
	case <-recordReady:
	case err := <-pushDone:
		t.Fatalf("RTSP push ended before RECORD: %v", err)
	case <-ctx.Done():
		t.Fatal("RTSP push handshake timed out")
	}
	stream.WriteFrameForPublisher(pub, avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264, avframe.FrameTypeKeyframe, 0, 0, []byte{0x65, 0xaa}))
	select {
	case channel := <-channelResult:
		if channel != 4 {
			t.Fatalf("RTP channel = %d, want negotiated channel 4", channel)
		}
	case <-ctx.Done():
		t.Fatal("RTSP push sent no media")
	}
	cancel()
	<-pushDone
}

func TestParseRTSPInterleavedChannels(t *testing.T) {
	for _, tc := range []struct {
		transport string
		rtp       uint8
		rtcp      uint8
		valid     bool
	}{
		{"RTP/AVP/TCP;unicast;interleaved=4-5", 4, 5, true},
		{"rtp/avp/tcp;interleaved=7-6", 7, 6, true},
		{"RTP/AVP/TCP;interleaved=256-1", 0, 0, false},
		{"RTP/AVP/TCP;interleaved=4-4", 0, 0, false},
		{"RTP/AVP;interleaved=4-5", 0, 0, false},
	} {
		rtp, rtcp, err := parseRTSPInterleaved(tc.transport)
		if (err == nil) != tc.valid || (tc.valid && (rtp != tc.rtp || rtcp != tc.rtcp)) {
			t.Fatalf("parse %q = %d/%d, %v", tc.transport, rtp, rtcp, err)
		}
	}
}

func TestRTSPSendFrameFailsClosed(t *testing.T) {
	transport := NewRTSPTransport(defaultClusterRTSPConfig())
	frame := rtpTestFrame()
	want := errors.New("packetizer failed")
	malformed := &pionrtp.Packet{Header: pionrtp.Header{Extension: true}, Payload: []byte{0x01}}
	malformed.ExtensionProfile = 0
	if err := malformed.SetExtension(0, []byte{0x01}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		pkt  pkgrtp.Packetizer
	}{
		{"packetizer error", failingRTPPacketizer{err: want}},
		{"empty output", failingRTPPacketizer{}},
		{"nil packet", failingRTPPacketizer{packets: []*pionrtp.Packet{nil}}},
		{"marshal error", failingRTPPacketizer{packets: []*pionrtp.Packet{malformed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := transport.sendRTSPFrame(context.Background(), &bytes.Buffer{}, frame, tc.pkt, pkgrtp.NewSession(96, 90000), 0); err == nil {
				t.Fatal("invalid RTP output was accepted")
			}
		})
	}
}
