package sipgateway

import (
	"bytes"
	"net"
	"testing"
	"time"

	pionrtp "github.com/pion/rtp/v2"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func playbackTestCodec() negotiatedCodec {
	return negotiatedCodec{Codec: avframe.CodecG711U, PT: 0, ClockRate: 8000, EncodingName: "PCMU"}
}

func TestPlaybackQueueBoundsAndClears(t *testing.T) {
	cs := newCallSession("call-1", "sip/test", playbackTestCodec(), "inbound", 0, 0)
	for i := 0; i < playbackQueueDepth; i++ {
		if !cs.queuePlayback([]byte{byte(i)}) {
			t.Fatalf("queue rejected payload %d", i)
		}
	}
	if cs.queuePlayback([]byte{0xFF}) {
		t.Fatal("queue accepted a payload beyond its bound")
	}
	cs.clearPlayback()
	if payload := cs.dequeuePlayback(); payload != nil {
		t.Fatalf("queue retained %v after clear", payload)
	}
}

func TestGatewayPlayAudioRoutesOnlyDuplexCalls(t *testing.T) {
	codec := playbackTestCodec()
	inbound := newCallSession("call-1", "sip/in", codec, "inbound", 0, 0)
	inbound.playbackEnabled.Store(true)
	interactive := newCallSession("call-2", "sip/out", codec, "outbound", 0, 0)
	interactive.playbackEnabled.Store(true)
	dial := newCallSession("call-3", "sip/dial", codec, "outbound", 0, 0)
	gw := &Gateway{sessions: map[string]*CallSession{
		"call-1": inbound, "call-2": interactive, "call-3": dial,
	}}

	if !gw.PlayAudio("sip/in", []byte{1}) {
		t.Fatal("inbound call rejected playback")
	}
	if !gw.PlayAudio("sip/out", []byte{1}) {
		t.Fatal("interactive outbound call rejected playback")
	}
	if gw.PlayAudio("sip/dial", []byte{1}) {
		t.Fatal("stream-feeding outbound call accepted playback")
	}
	if gw.PlayAudio("sip/missing", []byte{1}) {
		t.Fatal("missing call accepted playback")
	}
	gw.ClearPlayback("sip/in")
	gw.ClearPlayback("sip/out")
}

func TestPlaybackLoopSendsPacedRTP(t *testing.T) {
	listener, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	local, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()

	cs := newCallSession("call-1", "sip/test", playbackTestCodec(), "inbound", 0, 0)
	cs.conn = local
	cs.rtcpConn = local
	cs.remoteAddr = listener.LocalAddr().(*net.UDPAddr)

	finished := make(chan struct{})
	go func() {
		cs.playbackLoop()
		close(finished)
	}()
	t.Cleanup(func() {
		close(cs.mediaClosed)
		<-finished
	})

	payload := bytes.Repeat([]byte{0x11}, playbackFrameBytes*2)
	if !cs.queuePlayback(payload) {
		t.Fatal("queue rejected playback payload")
	}

	if err := listener.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 1500)
	for sent := 0; sent < 2; {
		n, _, readErr := listener.ReadFromUDP(buffer)
		if readErr != nil {
			t.Fatalf("no RTP packet was sent: %v", readErr)
		}
		var packet pionrtp.Packet
		if unmarshalErr := packet.Unmarshal(buffer[:n]); unmarshalErr != nil {
			continue
		}
		want := payload[sent*playbackFrameBytes : (sent+1)*playbackFrameBytes]
		if !bytes.Equal(packet.Payload, want) {
			t.Fatalf("RTP payload %d = %x, want %x", sent, packet.Payload, want)
		}
		if packet.PayloadType != 0 {
			t.Fatalf("RTP payload type = %d, want 0", packet.PayloadType)
		}
		if wantTimestamp := uint32(sent * playbackFrameBytes); packet.Timestamp != wantTimestamp {
			t.Fatalf("RTP timestamp %d = %d, want %d", sent, packet.Timestamp, wantTimestamp)
		}
		sent++
	}
}

func TestPlaybackLoopSendsOpusPacketsWhole(t *testing.T) {
	listener, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	local, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()

	codec := negotiatedCodec{Codec: avframe.CodecOpus, PT: 111, ClockRate: 48000, EncodingName: "opus"}
	cs := newCallSession("call-opus", "sip/opus", codec, "inbound", 0, 0)
	cs.conn = local
	cs.rtcpConn = local
	cs.remoteAddr = listener.LocalAddr().(*net.UDPAddr)

	finished := make(chan struct{})
	go func() {
		cs.playbackLoop()
		close(finished)
	}()
	t.Cleanup(func() {
		close(cs.mediaClosed)
		<-finished
	})

	payloads := [][]byte{{0xf8, 0xff, 0xfe}, {0xf8, 0xff, 0x01, 0x02}}
	for i, payload := range payloads {
		if !cs.queuePlayback(payload) {
			t.Fatalf("queue rejected Opus payload %d", i)
		}
	}

	if err := listener.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 1500)
	for sent := 0; sent < len(payloads); {
		n, _, readErr := listener.ReadFromUDP(buffer)
		if readErr != nil {
			t.Fatalf("no Opus RTP packet was sent: %v", readErr)
		}
		var packet pionrtp.Packet
		if unmarshalErr := packet.Unmarshal(buffer[:n]); unmarshalErr != nil {
			continue
		}
		if !bytes.Equal(packet.Payload, payloads[sent]) {
			t.Fatalf("RTP payload %d = %x, want the whole Opus packet %x", sent, packet.Payload, payloads[sent])
		}
		if packet.PayloadType != 111 {
			t.Fatalf("RTP payload type = %d, want 111", packet.PayloadType)
		}
		if wantTimestamp := uint32(sent * 960); packet.Timestamp != wantTimestamp {
			t.Fatalf("RTP timestamp %d = %d, want %d", sent, packet.Timestamp, wantTimestamp)
		}
		sent++
	}
}
