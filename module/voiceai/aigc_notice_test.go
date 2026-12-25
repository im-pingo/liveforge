package voiceai

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

func writeNoticeWAV(t *testing.T, rate, channels, bits uint16, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notice.wav")
	file := make([]byte, wavHeaderSize+len(data))
	header := file[:wavHeaderSize]
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], 36+uint32(len(data))) //nolint:gosec // test payload is small
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], channels)
	binary.LittleEndian.PutUint32(header[24:28], uint32(rate))
	binary.LittleEndian.PutUint32(header[28:32], uint32(rate)*uint32(channels)*uint32(bits)/8)
	binary.LittleEndian.PutUint16(header[32:34], channels*bits/8)
	binary.LittleEndian.PutUint16(header[34:36], bits)
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], uint32(len(data))) //nolint:gosec // test payload is small
	copy(file[wavHeaderSize:], data)
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadNoticeWAV(t *testing.T) {
	pcm := make([]byte, 640)
	for i := range pcm {
		pcm[i] = byte(i)
	}
	path := writeNoticeWAV(t, 8000, 1, 16, pcm)
	got, err := loadNoticeWAV(path, 8000)
	if err != nil {
		t.Fatalf("loadNoticeWAV() error = %v", err)
	}
	if !bytes.Equal(got, pcm) {
		t.Fatalf("loaded %d bytes, want %d", len(got), len(pcm))
	}

	// 16 kHz and 24 kHz mono notices are accepted and resampled to the bridge rate.
	wide := sine16kPCM(320)
	resampled, err := loadNoticeWAV(writeNoticeWAV(t, 16000, 1, 16, wide), 16000)
	if err != nil {
		t.Fatalf("16 kHz WAV rejected: %v", err)
	}
	if !bytes.Equal(resampled, wide) {
		t.Fatalf("16 kHz notice at 16 kHz bridge was altered")
	}
	narrow, err := loadNoticeWAV(writeNoticeWAV(t, 16000, 1, 16, wide), 8000)
	if err != nil {
		t.Fatalf("16 kHz WAV rejected for 8 kHz bridge: %v", err)
	}
	if len(narrow) != len(wide)/2 {
		t.Fatalf("16 kHz -> 8 kHz notice = %d bytes, want %d", len(narrow), len(wide)/2)
	}
	if _, err := loadNoticeWAV(writeNoticeWAV(t, 24000, 1, 16, sine24kPCM(480)), 24000); err != nil {
		t.Fatalf("24 kHz WAV rejected: %v", err)
	}
	if _, err := loadNoticeWAV(writeNoticeWAV(t, 11025, 1, 16, pcm), 8000); err == nil || !strings.Contains(err.Error(), "8, 16, or 24 kHz") {
		t.Fatalf("11.025 kHz WAV accepted: %v", err)
	}
	if _, err := loadNoticeWAV(writeNoticeWAV(t, 8000, 2, 16, pcm), 8000); err == nil {
		t.Fatal("stereo WAV accepted")
	}
	if _, err := loadNoticeWAV(writeNoticeWAV(t, 8000, 1, 8, pcm), 8000); err == nil {
		t.Fatal("8-bit WAV accepted")
	}
	if _, err := loadNoticeWAV(filepath.Join(t.TempDir(), "missing.wav"), 8000); err == nil {
		t.Fatal("missing notice file accepted")
	}
	truncated := filepath.Join(t.TempDir(), "truncated.wav")
	if err := os.WriteFile(truncated, []byte("RIFF\x00\x00\x00\x00WAVEfmt "), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadNoticeWAV(truncated, 8000); err == nil {
		t.Fatal("truncated WAV accepted")
	}
}

func sine16kPCM(samples int) []byte {
	out := make([]int16, samples)
	for i := range out {
		out[i] = int16(8000 * math.Sin(2*math.Pi*440*float64(i)/16000))
	}
	return pcmSamplesToBytes(out)
}

func sine24kPCM(samples int) []byte {
	out := make([]int16, samples)
	for i := range out {
		out[i] = int16(8000 * math.Sin(2*math.Pi*440*float64(i)/24000))
	}
	return pcmSamplesToBytes(out)
}

func TestBridgeSendsAIGCNoticeAndPlaysNoticeAudio(t *testing.T) {
	hello := make(chan startMessage, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		messageType, data, err := conn.Read(r.Context())
		if err != nil || messageType != websocket.MessageText {
			return
		}
		var message startMessage
		if json.Unmarshal(data, &message) == nil {
			hello <- message
		}
		<-r.Context().Done()
	}))
	defer backend.Close()

	noticePCM := make([]byte, 640)
	for i := 0; i < len(noticePCM)/2; i++ {
		binary.LittleEndian.PutUint16(noticePCM[i*2:], uint16(int16(1000+i))) //nolint:gosec // test tone is reinterpreted as raw PCM bytes
	}
	noticePath := writeNoticeWAV(t, 8000, 1, 16, noticePCM)

	fake := &fakeBridge{played: make(chan []byte, 8), cleared: make(chan string, 1)}
	m := NewModule(fake)
	m.server = core.NewServer(config.Defaults())
	stream, err := m.server.StreamHub().GetOrCreate("sip/notice-1")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "sip-notice-1",
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1},
	}); err != nil {
		t.Fatal(err)
	}

	cfg := voiceTestConfig("ws" + strings.TrimPrefix(backend.URL, "http"))
	cfg.AIGCNotice = config.VoiceAIAIGCNoticeConfig{
		Enabled: true,
		Text:    "This call is handled by an AI assistant.",
		Audio:   noticePath,
	}
	m.cfg.Store(&cfg)
	b := newBridge(m, stream, "sip/notice-1", "sip-notice-1", cfg)
	go b.run()
	t.Cleanup(func() {
		b.stop()
		b.wait()
	})

	select {
	case message := <-hello:
		if message.AIGCNotice != cfg.AIGCNotice.Text {
			t.Fatalf("start message aigc_notice = %q, want %q", message.AIGCNotice, cfg.AIGCNotice.Text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("voice backend did not receive the start message")
	}

	chunkBytes := voiceSampleRate * 2 / 50
	wantFirst, _ := encodeFromPCM(avframe.CodecG711U, noticePCM[:chunkBytes])
	wantSecond, _ := encodeFromPCM(avframe.CodecG711U, noticePCM[chunkBytes:])
	for i, want := range [][]byte{wantFirst, wantSecond} {
		select {
		case got := <-fake.played:
			if !bytes.Equal(got, want) {
				t.Fatalf("notice payload %d = %d bytes, want %d encoded bytes", i, len(got), len(want))
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("notice payload %d was not played into the call", i)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for m.status().AIGCNotices != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("aigc_notices = %d, want 1", m.status().AIGCNotices)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !m.status().AIGCNoticeEnabled {
		t.Fatal("status should report aigc_notice_enabled")
	}
}
