package webrtc

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/pion/webrtc/v4"
)

// TestWHEPMetadataDataChannel verifies the full path from a client-created
// DataChannel to a metadata event emitted on the server bus.
func TestWHEPMetadataDataChannel(t *testing.T) {
	cfg := &config.Config{
		Stream: config.StreamConfig{
			RingBufferSize: 256,
			GOPCache:       true,
			GOPCacheNum:    1,
		},
		WebRTC: config.WebRTCConfig{
			Enabled:         true,
			Listen:          ":0",
			TLS:             func() *bool { b := false; return &b }(),
			UDPPortRange:    []int{0, 0},
			MetadataChannel: config.MetadataChannelConfig{Enabled: true},
		},
	}
	s := core.NewServer(cfg)
	m := NewModule()
	if err := m.Init(s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	for _, hook := range m.Hooks() {
		s.GetEventBus().Register(hook)
	}

	stream, err := s.StreamHub().GetOrCreate("live/test")
	if err != nil {
		t.Fatal(err)
	}
	pub := &authorizationTestPublisher{
		id:   "test-pub",
		info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264},
	}
	if setErr := stream.SetPublisher(pub); setErr != nil {
		t.Fatal(setErr)
	}
	stream.WriteFrame(&avframe.AVFrame{
		MediaType: avframe.MediaTypeVideo,
		Codec:     avframe.CodecH264,
		FrameType: avframe.FrameTypeSequenceHeader,
		Payload: buildTestAVCConfigPayload(
			[]byte{0x67, 0x42, 0x00, 0x1f, 0xe9, 0x40, 0x14, 0x04, 0x78},
			[]byte{0x68, 0xce, 0x38, 0x80},
		),
	})

	clientPC, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientPC.Close() })

	ordered := true
	dc, err := clientPC.CreateDataChannel(metadataChannelLabel, &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{})
	var openedOnce sync.Once
	dc.OnOpen(func() { openedOnce.Do(func() { close(opened) }) })
	messages := make(chan string, 8)
	dc.OnMessage(func(msg webrtc.DataChannelMessage) { messages <- string(msg.Data) })

	if _, transceiverErr := clientPC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); transceiverErr != nil {
		t.Fatal(transceiverErr)
	}
	offer, err := clientPC.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gatherDone := webrtc.GatheringCompletePromise(clientPC)
	if err := clientPC.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gatherDone

	req := httptest.NewRequest(http.MethodPost, "/webrtc/whep/live/test",
		bytes.NewReader([]byte(clientPC.LocalDescription().SDP)))
	req.Header.Set("Content-Type", "application/sdp")
	rr := httptest.NewRecorder()
	m.httpSrv.Handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("WHEP returned %d: %s", rr.Code, rr.Body.String())
	}
	if err := clientPC.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  rr.Body.String(),
	}); err != nil {
		t.Fatalf("SetRemoteDescription: %v", err)
	}

	select {
	case <-opened:
	case <-time.After(10 * time.Second):
		t.Fatal("metadata data channel did not open")
	}
	waitServerMetadataChannelOpen(t, m, "live/test")

	if err := s.GetEventBus().EmitSync(core.EventMetadata, &core.EventContext{
		StreamKey: "live/test",
		Extra: map[string]any{core.MetadataEventsExtraKey: []core.MetadataEvent{{
			TimeMS:      12000,
			DurationMS:  500,
			SchemeIDURI: "urn:test",
			Value:       "detection",
			ID:          7,
			Data:        []byte(`{"label":"person"}`),
		}}},
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case payload := <-messages:
		var msg metadataChannelMessage
		if err := json.Unmarshal([]byte(payload), &msg); err != nil {
			t.Fatalf("message is not JSON: %v (%s)", err, payload)
		}
		if msg.Type != "metadata" || msg.StreamKey != "live/test" || msg.Event.TimeMS != 12000 || msg.Event.ID != 7 {
			t.Fatalf("unexpected message: %+v", msg)
		}
		if string(msg.Event.Data) != `{"label":"person"}` {
			t.Fatalf("data = %s", msg.Event.Data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no metadata message received")
	}
}

// waitServerMetadataChannelOpen waits until the server side of the stream's
// metadata DataChannel is registered and open. The client's OnOpen fires once
// it has sent DATA_CHANNEL_OPEN, before the server has accepted the channel,
// and events reach only channels that are open on the server.
func waitServerMetadataChannelOpen(t *testing.T, m *Module, streamKey string) {
	t.Helper()
	open := func() bool {
		m.metadataMu.Lock()
		channels := make([]*metadataChannel, 0, len(m.metadataChannels[streamKey]))
		for ch := range m.metadataChannels[streamKey] {
			channels = append(channels, ch)
		}
		m.metadataMu.Unlock()
		for _, ch := range channels {
			if ch.dc.ReadyState() == webrtc.DataChannelStateOpen {
				return true
			}
		}
		return false
	}
	waitForCondition(t, 10*time.Second, open, "server did not open the metadata data channel")
	if t.Failed() {
		t.FailNow()
	}
}

// TestWHEPMetadataDataChannelDisabled verifies that an ignored channel stays
// silent when the feature is disabled.
func TestWHEPMetadataDataChannelDisabled(t *testing.T) {
	m := NewModule()
	s := core.NewServer(&config.Config{
		WebRTC: config.WebRTCConfig{MetadataChannel: config.MetadataChannelConfig{Enabled: false}},
	})
	m.server = s
	if err := m.onMetadataEvent(&core.EventContext{
		StreamKey: "live/test",
		Extra:     map[string]any{core.MetadataEventsExtraKey: []core.MetadataEvent{{TimeMS: 1}}},
	}); err != nil {
		t.Fatal(err)
	}
	if m.metadataChannelEnabled() {
		t.Fatal("metadata channel reported enabled")
	}
}
