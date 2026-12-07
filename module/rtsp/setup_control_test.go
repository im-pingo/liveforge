package rtsp

import (
	"net/http"
	"testing"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/sdp"
)

// ffmpegSDP is the SDP ffmpeg sends in ANNOUNCE: each media section declares
// a control value of the form streamid=N.
const ffmpegSDP = "v=0\r\n" +
	"o=- 0 0 IN IP4 0.0.0.0\r\n" +
	"s=probe\r\n" +
	"t=0 0\r\n" +
	"a=control:*\r\n" +
	"m=video 0 RTP/AVP 96\r\n" +
	"a=rtpmap:96 H264/90000\r\n" +
	"a=control:streamid=0\r\n" +
	"m=audio 0 RTP/AVP 101\r\n" +
	"a=rtpmap:101 MPEG4-GENERIC/48000/2\r\n" +
	"a=fmtp:101 mode=AAC-hbr;config=1210\r\n" +
	"a=control:streamid=1\r\n"

func TestExtractTrackIDAcceptsClientControlNames(t *testing.T) {
	tests := []struct {
		url  string
		want int
		ok   bool
	}{
		{"rtsp://host/live/test/trackID=0", 0, true},
		{"rtsp://host/live/test/streamid=1", 1, true},
		{"rtsp://host/live/test/stream=0", 0, true},
		{"rtsp://host/live/test/streamid=x", -1, false},
		{"rtsp://host/live/test/stream=1junk", -1, false},
		{"rtsp://host/live/test/player=0", -1, false},
		{"rtsp://host/live/test", -1, false},
	}
	for _, tt := range tests {
		got, ok := extractTrackID(tt.url)
		if ok != tt.ok || got != tt.want {
			t.Errorf("extractTrackID(%q) = %d,%v want %d,%v", tt.url, got, ok, tt.want, tt.ok)
		}
	}
}

func TestAnnouncedControlPaths(t *testing.T) {
	t.Run("relative media controls resolve against the announce URL", func(t *testing.T) {
		sd, err := sdp.Parse([]byte(ffmpegSDP))
		if err != nil {
			t.Fatal(err)
		}
		req := &Request{Method: "ANNOUNCE", URL: "rtsp://host/live/probe", Headers: make(http.Header)}
		got := announcedControlPaths(sd, req)
		want := map[int]string{0: "/live/probe/streamid=0", 1: "/live/probe/streamid=1"}
		if len(got) != len(want) {
			t.Fatalf("control paths = %v, want %v", got, want)
		}
		for trackID, path := range want {
			if got[trackID] != path {
				t.Errorf("track %d control path = %q, want %q", trackID, got[trackID], path)
			}
		}
	})

	t.Run("content-base header overrides the announce URL", func(t *testing.T) {
		sd, err := sdp.Parse([]byte(ffmpegSDP))
		if err != nil {
			t.Fatal(err)
		}
		req := &Request{Method: "ANNOUNCE", URL: "rtsp://host/live/probe", Headers: make(http.Header)}
		req.Headers.Set("Content-Base", "rtsp://10.0.0.9/live/probe/")
		got := announcedControlPaths(sd, req)
		if got[0] != "/live/probe/streamid=0" || got[1] != "/live/probe/streamid=1" {
			t.Fatalf("control paths = %v", got)
		}
	})

	t.Run("absolute controls keep their path", func(t *testing.T) {
		body := "v=0\r\no=- 0 0 IN IP4 0.0.0.0\r\ns=probe\r\nt=0 0\r\n" +
			"m=video 0 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=control:rtsp://elsewhere/live/x/track-7\r\n"
		sd, err := sdp.Parse([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		req := &Request{Method: "ANNOUNCE", URL: "rtsp://host/live/probe", Headers: make(http.Header)}
		got := announcedControlPaths(sd, req)
		if got[0] != "/live/x/track-7" {
			t.Fatalf("control path = %q, want /live/x/track-7", got[0])
		}
	})
}

func TestHandleSetupUsesAnnouncedControlURLs(t *testing.T) {
	cfg := &config.Config{Stream: config.StreamConfig{RingBufferSize: 16}}
	server := core.NewServer(cfg)
	h := NewHandler(server, nil, nil)
	session := NewRTSPSession("ffmpeg-push", "live/probe")
	t.Cleanup(func() {
		if pub := session.Snapshot().Publisher; pub != nil {
			pub.Close()
		}
	})

	announce := &Request{Method: "ANNOUNCE", URL: "rtsp://host/live/probe", Headers: make(http.Header), Body: []byte(ffmpegSDP)}
	announce.Headers.Set("CSeq", "1")
	if resp := h.HandleAnnounce(announce, session, "127.0.0.1:12345"); resp.StatusCode != http.StatusOK {
		t.Fatalf("ANNOUNCE status = %d", resp.StatusCode)
	}

	setup := func(cseq, rawURL, interleaved string) *Response {
		req := &Request{Method: "SETUP", URL: rawURL, Headers: make(http.Header)}
		req.Headers.Set("CSeq", cseq)
		req.Headers.Set("Transport", "RTP/AVP/TCP;unicast;interleaved="+interleaved)
		return h.HandleSetup(req, session, "127.0.0.1:12345")
	}
	if resp := setup("2", "rtsp://host/live/probe/streamid=0", "0-1"); resp.StatusCode != http.StatusOK {
		t.Fatalf("SETUP streamid=0 status = %d", resp.StatusCode)
	}
	if resp := setup("3", "rtsp://host/live/probe/streamid=1", "2-3"); resp.StatusCode != http.StatusOK {
		t.Fatalf("SETUP streamid=1 status = %d", resp.StatusCode)
	}

	snapshot := session.Snapshot()
	if snapshot.State != StateReady {
		t.Fatalf("state = %d, want Ready", snapshot.State)
	}
	if len(snapshot.Tracks) != 2 {
		t.Fatalf("tracks = %d, want 2", len(snapshot.Tracks))
	}
	if snapshot.Tracks[0].TrackID != 0 || snapshot.Tracks[0].Codec != avframe.CodecH264 {
		t.Errorf("track 0 = id %d codec %v, want H264", snapshot.Tracks[0].TrackID, snapshot.Tracks[0].Codec)
	}
	if snapshot.Tracks[1].TrackID != 1 || snapshot.Tracks[1].Codec != avframe.CodecAAC {
		t.Errorf("track 1 = id %d codec %v, want AAC", snapshot.Tracks[1].TrackID, snapshot.Tracks[1].Codec)
	}
}

func TestHandleSetupStillAcceptsTrackIDAfterAnnounce(t *testing.T) {
	cfg := &config.Config{Stream: config.StreamConfig{RingBufferSize: 16}}
	server := core.NewServer(cfg)
	h := NewHandler(server, nil, nil)
	session := NewRTSPSession("trackid-push", "live/probe2")
	t.Cleanup(func() {
		if pub := session.Snapshot().Publisher; pub != nil {
			pub.Close()
		}
	})

	announce := &Request{Method: "ANNOUNCE", URL: "rtsp://host/live/probe2", Headers: make(http.Header), Body: []byte(ffmpegSDP)}
	announce.Headers.Set("CSeq", "1")
	if resp := h.HandleAnnounce(announce, session, "127.0.0.1:12345"); resp.StatusCode != http.StatusOK {
		t.Fatalf("ANNOUNCE status = %d", resp.StatusCode)
	}

	req := &Request{Method: "SETUP", URL: "rtsp://host/live/probe2/trackID=0", Headers: make(http.Header)}
	req.Headers.Set("CSeq", "2")
	req.Headers.Set("Transport", "RTP/AVP/TCP;unicast;interleaved=0-1")
	if resp := h.HandleSetup(req, session, "127.0.0.1:12345"); resp.StatusCode != http.StatusOK {
		t.Fatalf("SETUP trackID=0 status = %d", resp.StatusCode)
	}
}
