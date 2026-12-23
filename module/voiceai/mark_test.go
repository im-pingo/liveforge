package voiceai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestPlaybackTrackerMarks(t *testing.T) {
	t.Parallel()

	t.Run("immediate when idle", func(t *testing.T) {
		tracker := newPlaybackTracker()
		if ready := tracker.mark("idle"); len(ready) != 1 || ready[0] != "idle" {
			t.Fatalf("ready = %v, want [idle]", ready)
		}
	})

	t.Run("waits for queued audio", func(t *testing.T) {
		tracker := newPlaybackTracker()
		tracker.add(40 * time.Millisecond)
		if ready := tracker.mark("m1"); len(ready) != 0 {
			t.Fatalf("ready before playback = %v", ready)
		}
		if ready := tracker.advance(20 * time.Millisecond); len(ready) != 0 {
			t.Fatalf("ready after half playback = %v", ready)
		}
		if ready := tracker.advance(20 * time.Millisecond); len(ready) != 1 || ready[0] != "m1" {
			t.Fatalf("ready after playback = %v", ready)
		}
	})

	t.Run("ordered by queued position", func(t *testing.T) {
		tracker := newPlaybackTracker()
		tracker.add(20 * time.Millisecond)
		tracker.mark("first")
		tracker.add(20 * time.Millisecond)
		tracker.mark("second")
		if ready := tracker.advance(20 * time.Millisecond); len(ready) != 1 || ready[0] != "first" {
			t.Fatalf("ready after first chunk = %v", ready)
		}
		if ready := tracker.advance(20 * time.Millisecond); len(ready) != 1 || ready[0] != "second" {
			t.Fatalf("ready after second chunk = %v", ready)
		}
	})

	t.Run("clear settles pending marks", func(t *testing.T) {
		tracker := newPlaybackTracker()
		tracker.add(time.Second)
		tracker.mark("a")
		tracker.add(time.Second)
		tracker.mark("b")
		if ready := tracker.advance(100 * time.Millisecond); len(ready) != 0 {
			t.Fatalf("ready before clear = %v", ready)
		}
		ready := tracker.clear()
		if len(ready) != 2 || ready[0] != "a" || ready[1] != "b" {
			t.Fatalf("settled by clear = %v", ready)
		}
		if ready := tracker.mark("c"); len(ready) != 1 || ready[0] != "c" {
			t.Fatalf("mark after clear = %v, want immediate", ready)
		}
		if ready := tracker.advance(time.Hour); len(ready) != 0 {
			t.Fatalf("played exceeded queued after clear: %v", ready)
		}
	})

	t.Run("evicts oldest pending mark at limit", func(t *testing.T) {
		tracker := newPlaybackTracker()
		tracker.add(time.Second)
		for i := 0; i <= maxPendingMarks; i++ {
			tracker.mark(fmt.Sprintf("m%d", i))
		}
		ready := tracker.advance(time.Second)
		if len(ready) != maxPendingMarks {
			t.Fatalf("pending marks = %d, want %d", len(ready), maxPendingMarks)
		}
		if ready[0] != "m1" || ready[len(ready)-1] != fmt.Sprintf("m%d", maxPendingMarks) {
			t.Fatalf("ready = [%s … %s], want oldest mark evicted", ready[0], ready[len(ready)-1])
		}
		if len(tracker.marks) != 0 {
			t.Fatalf("marks left = %d", len(tracker.marks))
		}
	})

	t.Run("nil tracker is inert", func(t *testing.T) {
		var tracker *playbackTracker
		tracker.add(time.Second)
		if ready := tracker.mark("x"); ready != nil {
			t.Fatalf("nil mark = %v", ready)
		}
		if ready := tracker.advance(time.Second); ready != nil {
			t.Fatalf("nil advance = %v", ready)
		}
		if ready := tracker.clear(); ready != nil {
			t.Fatalf("nil clear = %v", ready)
		}
	})
}

func TestPayloadDuration(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		codec   avframe.CodecType
		payload []byte
		want    time.Duration
	}{
		{name: "g711u 160 bytes", codec: avframe.CodecG711U, payload: make([]byte, 160), want: 20 * time.Millisecond},
		{name: "g711a 80 bytes", codec: avframe.CodecG711A, payload: make([]byte, 80), want: 10 * time.Millisecond},
		{name: "g722 160 bytes", codec: avframe.CodecG722, payload: make([]byte, 160), want: 20 * time.Millisecond},
		{name: "opus frame", codec: avframe.CodecOpus, payload: make([]byte, 40), want: 20 * time.Millisecond},
		{name: "unknown codec", codec: avframe.CodecG729, payload: make([]byte, 40), want: 20 * time.Millisecond},
		{name: "empty payload", codec: avframe.CodecG711U, payload: nil, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := payloadDuration(tc.codec, tc.payload); got != tc.want {
				t.Fatalf("payloadDuration = %v, want %v", got, tc.want)
			}
		})
	}
}

// rejectingBridge refuses all playback so the bridge counts no queued audio.
type rejectingBridge struct{}

func (rejectingBridge) PlayAudio(string, []byte) bool { return false }
func (rejectingBridge) ClearPlayback(string)          {}

func newNativeMarkTestBridge(t *testing.T, gateway audioBridge, backendURL string) (*Module, *bridge) {
	t.Helper()
	m := NewModule(gateway)
	m.server = core.NewServer(config.Defaults())
	stream, err := m.server.StreamHub().GetOrCreate("sip/marks")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "sip-marks",
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1},
	}); err != nil {
		t.Fatal(err)
	}
	cfg := voiceTestConfig(backendURL)
	cfg.Recording.Enabled = false
	b := newBridge(m, stream, "sip/marks", "sip-marks", cfg)
	go b.run()
	t.Cleanup(func() {
		b.stop()
		b.wait()
	})
	return m, b
}

func TestBridgeNativeMarkReceipts(t *testing.T) {
	started := make(chan struct{}, 1)
	receipts := make(chan controlMessage, 8)
	audioSent := make(chan time.Time, 1)
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		if _, data, err := conn.Read(ctx); err != nil {
			return
		} else {
			var start startMessage
			if json.Unmarshal(data, &start) != nil {
				return
			}
		}
		started <- struct{}{}
		<-release
		// One idle mark is due immediately.
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"mark","name":"idle"}`))
		// Ten 320-byte PCM chunks queue 200 ms of playback before this mark.
		pcm := make([]byte, 320)
		for i := 0; i < 10; i++ {
			if err := conn.Write(ctx, websocket.MessageBinary, pcm); err != nil {
				return
			}
		}
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"mark","name":"after-audio"}`))
		audioSent <- time.Now()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var message controlMessage
			if json.Unmarshal(data, &message) == nil && message.Type == "mark" {
				receipts <- message
			}
		}
	}))
	defer backend.Close()

	fake := &fakeBridge{played: make(chan []byte, 16), cleared: make(chan string, 4)}
	m, _ := newNativeMarkTestBridge(t, fake, "ws"+strings.TrimPrefix(backend.URL, "http"))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive start")
	}
	// Drain the audio the backend sends so writes never block.
	go func() {
		for range fake.played {
		}
	}()
	close(release)

	select {
	case receipt := <-receipts:
		if receipt.Name != "idle" || receipt.Played == nil || !*receipt.Played {
			t.Fatalf("idle receipt = %+v", receipt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle mark receipt did not arrive")
	}

	// Wait for the audio-backed mark; it must be delayed by the queued audio.
	sent := <-audioSent
	select {
	case receipt := <-receipts:
		elapsed := time.Since(sent)
		if receipt.Name != "after-audio" || receipt.Played == nil || !*receipt.Played {
			t.Fatalf("audio receipt = %+v", receipt)
		}
		if elapsed < 100*time.Millisecond {
			t.Fatalf("mark receipt after %v, want queued audio to delay it", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("audio mark receipt did not arrive")
	}

	if got := m.status().Marks; got != 2 {
		t.Fatalf("status marks = %d, want 2", got)
	}
}

func TestBridgeClearSettlesPendingMarks(t *testing.T) {
	started := make(chan struct{}, 1)
	receipts := make(chan controlMessage, 8)
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		started <- struct{}{}
		<-release
		pcm := make([]byte, 320)
		for i := 0; i < 10; i++ {
			if err := conn.Write(ctx, websocket.MessageBinary, pcm); err != nil {
				return
			}
		}
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"mark","name":"dropped"}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"clear"}`))
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var message controlMessage
			if json.Unmarshal(data, &message) == nil && message.Type == "mark" {
				receipts <- message
			}
		}
	}))
	defer backend.Close()

	fake := &fakeBridge{played: make(chan []byte, 32), cleared: make(chan string, 4)}
	m, _ := newNativeMarkTestBridge(t, fake, "ws"+strings.TrimPrefix(backend.URL, "http"))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive start")
	}
	close(release)

	select {
	case receipt := <-receipts:
		if receipt.Name != "dropped" || receipt.Played == nil || !*receipt.Played {
			t.Fatalf("receipt = %+v", receipt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("clear did not settle the pending mark")
	}
	select {
	case key := <-fake.cleared:
		if key != "sip/marks" {
			t.Fatalf("cleared stream = %q", key)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("clear was not forwarded to the gateway")
	}
	if got := m.status().Marks; got != 1 {
		t.Fatalf("status marks = %d, want 1", got)
	}
}

func TestBridgeMarkIsImmediateWhenPlaybackRejected(t *testing.T) {
	started := make(chan struct{}, 1)
	receipts := make(chan controlMessage, 4)
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		started <- struct{}{}
		<-release
		_ = conn.Write(ctx, websocket.MessageBinary, make([]byte, 320))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"mark","name":"rejected"}`))
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var message controlMessage
			if json.Unmarshal(data, &message) == nil && message.Type == "mark" {
				receipts <- message
			}
		}
	}))
	defer backend.Close()

	m, _ := newNativeMarkTestBridge(t, rejectingBridge{}, "ws"+strings.TrimPrefix(backend.URL, "http"))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive start")
	}
	close(release)

	select {
	case receipt := <-receipts:
		if receipt.Name != "rejected" || receipt.Played == nil || !*receipt.Played {
			t.Fatalf("receipt = %+v", receipt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("mark after rejected playback was not immediate")
	}
	if got := m.status().Dropped; got == 0 {
		t.Fatal("rejected playback was not counted as dropped")
	}
}
