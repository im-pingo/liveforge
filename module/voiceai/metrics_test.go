package voiceai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/genai"
)

func collectVoiceAIMetrics(t *testing.T, collectors []prometheus.Collector) map[string][]*dto.Metric {
	t.Helper()
	registry := prometheus.NewRegistry()
	for _, collector := range collectors {
		if err := registry.Register(collector); err != nil {
			t.Fatalf("register collector: %v", err)
		}
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	out := make(map[string][]*dto.Metric, len(families))
	for _, family := range families {
		out[family.GetName()] = family.GetMetric()
	}
	return out
}

func voiceAISampleCount(metrics []*dto.Metric, labels map[string]string) uint64 {
	for _, metric := range metrics {
		got := make(map[string]string, len(metric.GetLabel()))
		for _, label := range metric.GetLabel() {
			got[label.GetName()] = label.GetValue()
		}
		match := true
		for name, want := range labels {
			if got[name] != want {
				match = false
				break
			}
		}
		if match {
			return metric.GetHistogram().GetSampleCount()
		}
	}
	return 0
}

func loudPCM() []byte {
	pcm := make([]byte, 320)
	for i := 0; i < 160; i++ {
		pcm[i*2+1] = 0x40
	}
	return pcm
}

func silencePCM() []byte {
	return make([]byte, 320)
}

func TestVADTracksSpeechRunOnset(t *testing.T) {
	vad := newVADState(config.VoiceAIVADConfig{
		Enabled: true, ThresholdDB: -30, MinSpeechMS: 40, HangoverMS: 40,
	})
	if !vad.onset.IsZero() {
		t.Fatal("new VAD should have no speech onset")
	}
	vad.process(loudPCM())
	first := vad.onset
	if first.IsZero() {
		t.Fatal("first above-threshold frame did not record onset")
	}
	vad.process(loudPCM())
	if !vad.onset.Equal(first) {
		t.Fatal("onset changed within one speech run")
	}
	vad.process(silencePCM())
	vad.process(silencePCM())
	vad.process(loudPCM())
	if !vad.onset.After(first) {
		t.Fatal("next speech run did not record a fresh onset")
	}
}

func TestBridgeObservesTurnAndBargeInLatency(t *testing.T) {
	cfg := voiceTestConfig("ws://127.0.0.1:1/voice")
	cfg.VAD = config.VoiceAIVADConfig{Enabled: true, ThresholdDB: -30, MinSpeechMS: 20, HangoverMS: 20, BargeIn: true}
	fake := &fakeBridge{played: make(chan []byte, 4), cleared: make(chan string, 4)}
	m := NewModule(fake)
	b := newBridge(m, nil, "sip/metrics", "sip-metrics", cfg)
	b.vad = newVADState(cfg.VAD)

	b.detectSpeech(loudPCM())
	if b.module.status().SpeechStarts != 1 || b.module.status().BargeIns != 1 {
		t.Fatalf("status after barge-in = %+v", b.module.status())
	}
	select {
	case key := <-fake.cleared:
		if key != "sip/metrics" {
			t.Fatalf("cleared key = %q", key)
		}
	default:
		t.Fatal("barge-in did not clear playback")
	}
	b.detectSpeech(silencePCM())

	b.recordTurn()
	b.recordTurn()

	families := collectVoiceAIMetrics(t, m.PrometheusCollectors())
	if got := voiceAISampleCount(families["liveforge_voiceai_turn_seconds"], nil); got != 1 {
		t.Fatalf("turn observations = %d, want 1", got)
	}
	if got := voiceAISampleCount(families["liveforge_voiceai_bargein_seconds"], nil); got != 1 {
		t.Fatalf("barge-in observations = %d, want 1", got)
	}

	// A clear cancels the pending turn: later agent audio is not timed.
	b.detectSpeech(loudPCM())
	b.detectSpeech(silencePCM())
	b.stopPlayback()
	b.recordTurn()
	families = collectVoiceAIMetrics(t, m.PrometheusCollectors())
	if got := voiceAISampleCount(families["liveforge_voiceai_turn_seconds"], nil); got != 1 {
		t.Fatalf("turn observations after clear = %d, want 1", got)
	}
}

func TestProcessRecordingObservesASRAndGenAI(t *testing.T) {
	genai.Reset()
	genai.SetEnabled(true)
	t.Cleanup(func() {
		genai.SetEnabled(false)
		genai.Reset()
	})

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "audio/wav" {
			t.Errorf("content type = %q, want audio/wav", r.Header.Get("Content-Type"))
		}
		if strings.Contains(r.URL.Path, "fail") {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"segments": []map[string]any{{"start_ms": 0, "end_ms": 500, "text": "hello"}},
			"gen_ai": map[string]any{
				"provider": "openai", "request_model": "whisper-1",
				"input_tokens": 42, "output_tokens": 7,
			},
		})
	}))
	defer backend.Close()

	cfg := voiceTestConfig("ws://127.0.0.1:1/voice")
	cfg.Recording = config.VoiceAIRecordingConfig{Enabled: true, Dir: t.TempDir(), Storage: "local", Retention: time.Hour}
	cfg.Transcribe = config.VoiceAITranscribeConfig{Enabled: true, Endpoint: backend.URL, Timeout: 2 * time.Second}

	m := NewModule(nil)
	m.server = core.NewServer(config.Defaults())
	m.cfg.Store(&cfg)
	m.transcript = &fakeTranscriptWriter{}
	t.Cleanup(m.cancel)

	dir := t.TempDir()
	okPath := filepath.Join(dir, "ok.wav")
	if err := os.WriteFile(okPath, []byte("RIFF"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.processRecording("sip/asr", "call-1", okPath, time.Second)

	families := collectVoiceAIMetrics(t, m.PrometheusCollectors())
	asr := families["liveforge_voiceai_asr_seconds"]
	if got := voiceAISampleCount(asr, map[string]string{"result": "ok"}); got != 1 {
		t.Fatalf("asr ok observations = %d, want 1", got)
	}

	genAI := collectVoiceAIMetrics(t, genai.Collectors())
	durations := genAI["gen_ai_client_operation_duration_seconds"]
	found := false
	for _, metric := range durations {
		labels := make(map[string]string, len(metric.GetLabel()))
		for _, label := range metric.GetLabel() {
			labels[label.GetName()] = label.GetValue()
		}
		if labels["gen_ai_operation_name"] == transcribeOperation && labels["gen_ai_request_model"] == "whisper-1" && labels["gen_ai_provider_name"] == "openai" {
			found = true
		}
	}
	if !found {
		t.Fatalf("gen_ai duration with fallback transcribe operation not found: %v", durations)
	}
	if got := voiceAISampleCount(genAI["gen_ai_client_token_usage"], map[string]string{
		"gen_ai_operation_name": transcribeOperation,
		"gen_ai_token_type":     "input",
	}); got != 1 {
		t.Fatalf("gen_ai input token observations = %d, want 1", got)
	}

	// A failing backend records the error result and never fails the call.
	cfg.Transcribe.Endpoint = backend.URL + "/fail"
	m.cfg.Store(&cfg)
	failPath := filepath.Join(dir, "fail.wav")
	if err := os.WriteFile(failPath, []byte("RIFF"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.processRecording("sip/asr", "call-2", failPath, time.Second)
	// A missing local file still counts the transcription attempt as a failure.
	m.processRecording("sip/asr", "call-3", filepath.Join(dir, "missing.wav"), time.Second)

	families = collectVoiceAIMetrics(t, m.PrometheusCollectors())
	asr = families["liveforge_voiceai_asr_seconds"]
	if got := voiceAISampleCount(asr, map[string]string{"result": "error"}); got != 2 {
		t.Fatalf("asr error observations = %d, want 2", got)
	}
	if got := voiceAISampleCount(asr, map[string]string{"result": "ok"}); got != 1 {
		t.Fatalf("asr ok observations after failures = %d, want 1", got)
	}
}

func TestTranscribeGenAIRecordsBackendError(t *testing.T) {
	genai.Reset()
	genai.SetEnabled(true)
	t.Cleanup(func() {
		genai.SetEnabled(false)
		genai.Reset()
	})

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer backend.Close()

	cfg := voiceTestConfig("ws://127.0.0.1:1/voice")
	cfg.Transcribe = config.VoiceAITranscribeConfig{Enabled: true, Endpoint: backend.URL, Timeout: time.Second}
	m := NewModule(nil)
	m.transcript = &fakeTranscriptWriter{}
	path := filepath.Join(t.TempDir(), "call.wav")
	if err := os.WriteFile(path, []byte("RIFF"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := m.transcribeRecording(ctx, cfg, "sip/asr", "call-1", path, time.Second); err == nil {
		t.Fatal("expected transcribe error")
	}

	genAI := collectVoiceAIMetrics(t, genai.Collectors())
	durations := genAI["gen_ai_client_operation_duration_seconds"]
	if len(durations) == 0 {
		t.Fatal("expected gen_ai duration observation on backend error")
	}
	for _, metric := range durations {
		labels := make(map[string]string, len(metric.GetLabel()))
		for _, label := range metric.GetLabel() {
			labels[label.GetName()] = label.GetValue()
		}
		if labels["gen_ai_operation_name"] != transcribeOperation || labels["error_type"] != "backend_error" {
			t.Fatalf("unexpected error labels: %v", labels)
		}
	}
}
