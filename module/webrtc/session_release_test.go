package webrtc

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/pion/webrtc/v4"
)

// These tests pin when the server releases WHIP and WHEP sessions without a
// DELETE: a clean client shutdown and a failed DTLS handshake.

// releaseWait bounds how long a release may take. It is far below pion's
// default ICE failure time (5 s to disconnected, then 25 s to failed), so a
// pass shows the session was released through DTLS, not by an ICE timeout.
const releaseWait = 3 * time.Second

var offerFingerprint = regexp.MustCompile(`a=fingerprint:sha-256 ([0-9A-F]{2})`)

// corruptFingerprint changes the first byte of the offer's DTLS fingerprint,
// so the server rejects the client certificate during the handshake while ICE
// still connects.
func corruptFingerprint(t *testing.T, offer string) string {
	t.Helper()
	loc := offerFingerprint.FindStringSubmatchIndex(offer)
	if loc == nil {
		t.Fatal("offer has no sha-256 fingerprint")
	}
	replacement := "00"
	if offer[loc[2]:loc[3]] == replacement {
		replacement = "11"
	}
	return offer[:loc[2]] + replacement + offer[loc[3]:]
}

// dialWebRTC completes a gathered offer/answer exchange against path and
// returns the client and the session resource from Location.
func dialWebRTC(t *testing.T, m *Module, path string, client *webrtc.PeerConnection, edit func(string) string) string {
	t.Helper()
	offer, err := client.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(client)
	if err := client.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	body := client.LocalDescription().SDP
	if edit != nil {
		body = edit(body)
	}
	rr := serveWebRTC(t, m, http.MethodPost, path, "application/sdp", body, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST %s = %d: %s", path, rr.Code, rr.Body.String())
	}
	if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: rr.Body.String()}); err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(rr.Header().Get("Location"), "/webrtc/session/")
}

func newWHIPClient(t *testing.T) *webrtc.PeerConnection {
	t.Helper()
	client, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000}, "video", "release")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.AddTrack(track); err != nil {
		t.Fatal(err)
	}
	return client
}

func newWHEPClient(t *testing.T) *webrtc.PeerConnection {
	t.Helper()
	client, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	return client
}

// waitBothConnected waits until the client and the server side of resource
// report a connected PeerConnection, so DTLS is established on both ends.
func waitBothConnected(t *testing.T, m *Module, client *webrtc.PeerConnection, resource string) {
	t.Helper()
	sess, ok := m.findSession(resource)
	if !ok {
		t.Fatalf("session %q is not stored", resource)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if client.ConnectionState() == webrtc.PeerConnectionStateConnected && sess.pc.ConnectionState() == webrtc.PeerConnectionStateConnected {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("client %s, server %s; want both connected", client.ConnectionState(), sess.pc.ConnectionState())
}

// requireReleased waits up to releaseWait for the session to leave the store
// and for its connection slot to return.
func requireReleased(t *testing.T, m *Module, resource string) {
	t.Helper()
	deadline := time.Now().Add(releaseWait)
	for time.Now().Before(deadline) {
		if _, ok := m.findSession(resource); !ok && m.server.ConnectionCount() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, stored := m.findSession(resource)
	t.Fatalf("after %v: session stored = %v, connections = %d; want released", releaseWait, stored, m.server.ConnectionCount())
}

func TestCleanClientCloseReleasesSessions(t *testing.T) {
	// A clean shutdown sends DTLS close_notify; pion closes the server
	// PeerConnection in response, which releases the session at once.
	t.Run("WHIP", func(t *testing.T) {
		m, _ := newTestModule(t)
		client := newWHIPClient(t)
		resource := dialWebRTC(t, m, "/webrtc/whip/live/clean-close-whip", client, nil)
		waitBothConnected(t, m, client, resource)
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		requireReleased(t, m, resource)
	})

	t.Run("WHEP", func(t *testing.T) {
		m, s := newTestModule(t)
		stream, err := s.StreamHub().GetOrCreate("live/clean-close-whep")
		if err != nil {
			t.Fatal(err)
		}
		pub := &authorizationTestPublisher{id: "clean-close-publisher", info: &avframe.MediaInfo{VideoCodec: avframe.CodecH264}}
		if err := stream.SetPublisher(pub); err != nil {
			t.Fatal(err)
		}
		// A decodable AVC configuration keeps the WHEP feed alive until the
		// client closes.
		stream.WriteFrame(&avframe.AVFrame{
			MediaType: avframe.MediaTypeVideo,
			Codec:     avframe.CodecH264,
			FrameType: avframe.FrameTypeSequenceHeader,
			Payload: buildTestAVCConfigPayload(
				[]byte{0x67, 0x42, 0x00, 0x1f, 0xe9, 0x40, 0x14, 0x04, 0x78},
				[]byte{0x68, 0xce, 0x38, 0x80},
			),
		})
		client := newWHEPClient(t)
		resource := dialWebRTC(t, m, "/webrtc/whep/live/clean-close-whep", client, nil)
		waitBothConnected(t, m, client, resource)
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		requireReleased(t, m, resource)
		if got := stream.Subscribers()["webrtc"]; got != 0 {
			t.Fatalf("WebRTC subscribers after a clean close = %d, want 0", got)
		}
	})
}

func TestDTLSFailureReleasesWHIPSession(t *testing.T) {
	m, _ := newTestModule(t)
	client := newWHIPClient(t)
	resource := dialWebRTC(t, m, "/webrtc/whip/live/dtls-failure", client, func(offer string) string {
		return corruptFingerprint(t, offer)
	})
	requireReleased(t, m, resource)
}
