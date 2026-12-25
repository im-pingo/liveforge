package voiceai

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/pkg/avframe"
)

type fakeTranscriptWriter struct {
	mu        sync.Mutex
	streamKey string
	segments  []core.TranscriptSegment
}

func (f *fakeTranscriptWriter) AppendTranscript(streamKey string, segments []core.TranscriptSegment) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.streamKey = streamKey
	f.segments = append(f.segments, segments...)
	return len(segments), nil
}

func (f *fakeTranscriptWriter) snapshot() (string, []core.TranscriptSegment) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.streamKey, append([]core.TranscriptSegment(nil), f.segments...)
}

func TestCallRecorderFinalizesWAV(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newCallRecorder(dir, time.Minute, time.Hour, 8000, false)
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 3200) // 200 ms of PCM16 mono
	recorder.write(payload)
	path, duration, err := recorder.finalize()
	if err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if duration < 200*time.Millisecond || duration > 210*time.Millisecond {
		t.Fatalf("duration = %v, want about 200ms", duration)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != wavHeaderSize+len(payload) {
		t.Fatalf("file size = %d, want %d", len(data), wavHeaderSize+len(payload))
	}
	if string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" || string(data[36:40]) != "data" {
		t.Fatalf("WAV header = %q", data[:wavHeaderSize])
	}
	if size := binary.LittleEndian.Uint32(data[4:8]); size != 3236 {
		t.Fatalf("RIFF size = %d, want 3236", size)
	}
	if size := binary.LittleEndian.Uint32(data[40:44]); size != 3200 {
		t.Fatalf("data size = %d, want 3200", size)
	}
}

func TestCallRecorderClampsToMaxDuration(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newCallRecorder(dir, 100*time.Millisecond, time.Hour, 8000, false)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		recorder.write(make([]byte, 320))
	}
	if size := recorder.size(); size != int64(100*time.Millisecond)*voiceSampleRate*2/int64(time.Second) {
		t.Fatalf("recorded bytes = %d, want the 100ms budget", size)
	}
	if _, _, err := recorder.finalize(); err != nil {
		t.Fatal(err)
	}
}

func TestBridgeRecordsAndTranscribesCall(t *testing.T) {
	transcribed := make(chan struct{}, 1)
	var contentType string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType = r.Header.Get("Content-Type")
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "read failed", http.StatusBadRequest)
			return
		}
		transcribed <- struct{}{}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"segments": []map[string]any{{
				"start_ms": 0, "end_ms": 500, "text": "hello there", "speaker": "caller", "confidence": 0.9,
			}},
		})
	}))
	defer backend.Close()

	started := make(chan struct{}, 1)
	wsBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		<-ctx.Done()
	}))
	defer wsBackend.Close()

	cfg := voiceTestConfig("ws" + strings.TrimPrefix(wsBackend.URL, "http"))
	cfg.Reconnect = false
	dir := t.TempDir()
	cfg.Recording = config.VoiceAIRecordingConfig{
		Enabled: true, Dir: dir, Storage: "local", Retention: time.Hour, MaxDuration: time.Minute,
	}
	cfg.Transcribe = config.VoiceAITranscribeConfig{
		Enabled: true, Endpoint: backend.URL, Timeout: 2 * time.Second, Language: "en",
	}

	m := NewModule(nil)
	m.server = core.NewServer(config.Defaults())
	m.cfg.Store(&cfg)
	writer := &fakeTranscriptWriter{}
	m.transcript = writer
	stream, err := m.server.StreamHub().GetOrCreate("sip/record")
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SetPublisher(&testPublisher{
		id:   "sip-record",
		info: &avframe.MediaInfo{AudioCodec: avframe.CodecG711U, SampleRate: 8000, Channels: 1},
	}); err != nil {
		t.Fatal(err)
	}

	b := newBridge(m, stream, "sip/record", "sip-record", cfg)
	b.callID = "call-record"
	go b.run()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("voice backend did not connect")
	}
	recorder := b.recorder
	if recorder == nil {
		t.Fatal("bridge did not create a recorder")
	}
	payload := make([]byte, 160)
	for i := range payload {
		payload[i] = 0x80
	}
	for i := 0; i < 4; i++ {
		stream.WriteFrame(avframe.NewAVFrame(avframe.MediaTypeAudio, avframe.CodecG711U, avframe.FrameTypeInterframe, 0, 0, payload))
	}
	deadline := time.Now().Add(2 * time.Second)
	for recorder.size() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if recorder.size() == 0 {
		t.Fatal("caller audio was not recorded")
	}

	b.stop()
	b.wait()

	select {
	case <-transcribed:
	case <-time.After(2 * time.Second):
		t.Fatal("transcription backend was not called")
	}
	if contentType != "audio/wav" {
		t.Fatalf("transcription content type = %q", contentType)
	}
	streamKey, segments := writer.snapshot()
	if streamKey != "sip/record" || len(segments) != 1 {
		t.Fatalf("transcript = %q %+v", streamKey, segments)
	}
	if segments[0].Text != "hello there" || segments[0].ID != "call-call-record-0" ||
		segments[0].Source != "voiceai" || segments[0].Language != "en" {
		t.Fatalf("segment = %+v", segments[0])
	}
	files, err := filepath.Glob(filepath.Join(dir, "voiceai-*.wav"))
	if err != nil || len(files) != 1 {
		t.Fatalf("recordings = %v err=%v", files, err)
	}
	if m.status().Recordings != 1 || m.status().Transcriptions != 1 || m.status().RecordingMS == 0 {
		t.Fatalf("status = %+v", m.status())
	}
}

func TestCallRecorderDuplexWritesStereoWAV(t *testing.T) {
	dir := t.TempDir()
	recorder, err := newCallRecorder(dir, time.Minute, time.Hour, 16000, true)
	if err != nil {
		t.Fatal(err)
	}
	left := make([]byte, 640) // one 20 ms frame at 16 kHz mono
	for i := 0; i < 320; i++ {
		binary.LittleEndian.PutUint16(left[i*2:], uint16(int16(1000+i))) //nolint:gosec // test tone is reinterpreted as raw PCM bytes
	}
	right := make([]byte, 640)
	for i := 0; i < 320; i++ {
		binary.LittleEndian.PutUint16(right[i*2:], uint16(int16(-1000-i))) //nolint:gosec // test tone is reinterpreted as raw PCM bytes
	}
	recorder.write(left)
	recorder.writeAgent(right)
	if size := recorder.size(); size != 1280 {
		t.Fatalf("duplex size after full frame = %d, want 1280 interleaved bytes", size)
	}
	// A one-sided trailing frame is zero-padded on the missing side.
	trailing := make([]byte, 320) // 160 samples on the agent side
	binary.LittleEndian.PutUint16(trailing[0:2], 500)
	recorder.writeAgent(trailing)
	path, duration, err := recorder.finalize()
	if err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if duration < 30*time.Millisecond || duration > 45*time.Millisecond {
		t.Fatalf("duration = %v, want about 40ms", duration)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if channels := binary.LittleEndian.Uint16(data[22:24]); channels != 2 {
		t.Fatalf("channels = %d, want 2", channels)
	}
	if rate := binary.LittleEndian.Uint32(data[24:28]); rate != 16000 {
		t.Fatalf("sample rate = %d, want 16000", rate)
	}
	if byteRate := binary.LittleEndian.Uint32(data[28:32]); byteRate != 16000*4 {
		t.Fatalf("byte rate = %d, want %d", byteRate, 16000*4)
	}
	if align := binary.LittleEndian.Uint16(data[32:34]); align != 4 {
		t.Fatalf("block align = %d, want 4", align)
	}
	payload := data[wavHeaderSize:]
	if len(payload) != 1280+640 {
		t.Fatalf("payload = %d bytes, want %d", len(payload), 1280+640)
	}
	if l := pcm16At(payload, 0); l != 1000 {
		t.Fatalf("left sample 0 = %d, want 1000", l)
	}
	if r := pcm16At(payload, 2); r != -1000 {
		t.Fatalf("right sample 0 = %d, want -1000", r)
	}
	// Trailing 160 samples: caller side is silent, agent side carries audio.
	offset := 1280
	if l := pcm16At(payload, offset); l != 0 {
		t.Fatalf("padded left sample = %d, want 0", l)
	}
	if r := pcm16At(payload, offset+2); r != 500 {
		t.Fatalf("trailing right sample = %d, want 500", r)
	}
}

func TestWAVHeaderWidebandMono(t *testing.T) {
	header := wavHeader(3200, 16000, 1)
	if rate := binary.LittleEndian.Uint32(header[24:28]); rate != 16000 {
		t.Fatalf("rate = %d, want 16000", rate)
	}
	if rate := binary.LittleEndian.Uint32(header[28:32]); rate != 32000 {
		t.Fatalf("byte rate = %d, want 32000", rate)
	}
	if channels := binary.LittleEndian.Uint16(header[22:24]); channels != 1 {
		t.Fatalf("channels = %d, want 1", channels)
	}
}

// pcm16At reads the little-endian 16-bit PCM sample at offset.
func pcm16At(payload []byte, offset int) int16 {
	return int16(binary.LittleEndian.Uint16(payload[offset : offset+2])) //nolint:gosec // reinterpret 16-bit PCM bytes
}
