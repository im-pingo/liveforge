package gb28181

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
)

func TestTTSClientSynthesizePostsOpenAISpeechRequest(t *testing.T) {
	var (
		gotMethod      string
		gotPath        string
		gotContentType string
		gotAccept      string
		gotAuth        string
		gotBody        map[string]string
	)
	wav := buildTestWAV([]int16{100, -100, 200}, broadcastSampleRate, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		gotAccept = r.Header.Get("Accept")
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Errorf("decode request JSON: %v", err)
		}
		w.Header().Set("Content-Type", " audio/wav ")
		_, _ = w.Write(wav)
	}))
	defer server.Close()

	client := newTTSClient()
	audio, contentType, err := client.synthesize(context.Background(), config.GB28181VoiceBroadcastConfig{
		TTSURL:     server.URL + "/v1/audio/speech",
		TTSToken:   "test-token",
		TTSModel:   "tts-1",
		TTSVoice:   "alloy",
		TTSTimeout: 2 * time.Second,
	}, "请尽快离开危险区域")
	if err != nil {
		t.Fatalf("synthesize: %v", err)
	}
	if !bytes.Equal(audio, wav) {
		t.Fatalf("audio bytes = %d, want %d", len(audio), len(wav))
	}
	if contentType != "audio/wav" {
		t.Fatalf("content type = %q, want audio/wav", contentType)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/audio/speech" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if gotContentType != "application/json" {
		t.Fatalf("Content-Type = %q", gotContentType)
	}
	if !strings.Contains(gotAccept, "audio/wav") {
		t.Fatalf("Accept = %q, want audio/wav", gotAccept)
	}
	if gotAuth != "Bearer test-token" {
		t.Fatalf("Authorization = %q, want Bearer token", gotAuth)
	}
	wantBody := map[string]string{
		"model":           "tts-1",
		"input":           "请尽快离开危险区域",
		"voice":           "alloy",
		"response_format": "wav",
	}
	for key, want := range wantBody {
		if gotBody[key] != want {
			t.Fatalf("request body %q = %q, want %q", key, gotBody[key], want)
		}
	}
}

func TestTTSClientSynthesizeOmitsAuthorizationWithoutToken(t *testing.T) {
	var sawAuth bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, sawAuth = r.Header["Authorization"]
		w.Header().Set("Content-Type", "audio/l16;rate=16000")
		_, _ = w.Write(rawPCM16([]int16{1, 2, 3, 4}))
	}))
	defer server.Close()

	client := newTTSClient()
	audio, contentType, err := client.synthesize(context.Background(), config.GB28181VoiceBroadcastConfig{
		TTSURL: server.URL,
	}, "hello")
	if err != nil {
		t.Fatalf("synthesize: %v", err)
	}
	if sawAuth {
		t.Fatal("Authorization header sent without tts_token")
	}
	if len(audio) != 8 || contentType != "audio/l16;rate=16000" {
		t.Fatalf("audio=%d content type=%q", len(audio), contentType)
	}
}

func TestTTSClientSynthesizeErrors(t *testing.T) {
	t.Run("missing-url", func(t *testing.T) {
		_, _, err := newTTSClient().synthesize(context.Background(), config.GB28181VoiceBroadcastConfig{}, "hello")
		if !errors.Is(err, ErrVoiceBroadcastTTSFailed) || !strings.Contains(err.Error(), "tts_url") {
			t.Fatalf("error = %v, want tts_url TTS failure", err)
		}
	})
	t.Run("invalid-url", func(t *testing.T) {
		_, _, err := newTTSClient().synthesize(context.Background(), config.GB28181VoiceBroadcastConfig{TTSURL: "://missing-scheme"}, "hello")
		if !errors.Is(err, ErrVoiceBroadcastTTSFailed) {
			t.Fatalf("error = %v, want TTS failure", err)
		}
	})
	t.Run("backend-error-with-message", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "model not found", http.StatusNotFound)
		}))
		defer server.Close()
		_, _, err := newTTSClient().synthesize(context.Background(), config.GB28181VoiceBroadcastConfig{TTSURL: server.URL}, "hello")
		if !errors.Is(err, ErrVoiceBroadcastTTSFailed) || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "model not found") {
			t.Fatalf("error = %v, want 404 with backend message", err)
		}
	})
	t.Run("backend-error-empty-body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()
		_, _, err := newTTSClient().synthesize(context.Background(), config.GB28181VoiceBroadcastConfig{TTSURL: server.URL}, "hello")
		if !errors.Is(err, ErrVoiceBroadcastTTSFailed) || !strings.Contains(err.Error(), "503") {
			t.Fatalf("error = %v, want 503 TTS failure", err)
		}
	})
	t.Run("response-too-large", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(bytes.Repeat([]byte{0}, maxTTSResponseBytes+1))
		}))
		defer server.Close()
		_, _, err := newTTSClient().synthesize(context.Background(), config.GB28181VoiceBroadcastConfig{TTSURL: server.URL}, "hello")
		if !errors.Is(err, ErrVoiceBroadcastTTSFailed) || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("error = %v, want response size TTS failure", err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer server.Close()
		defer close(release)
		started := time.Now()
		_, _, err := newTTSClient().synthesize(context.Background(), config.GB28181VoiceBroadcastConfig{
			TTSURL:     server.URL,
			TTSTimeout: 50 * time.Millisecond,
		}, "hello")
		if !errors.Is(err, ErrVoiceBroadcastTTSFailed) {
			t.Fatalf("error = %v, want TTS timeout failure", err)
		}
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Fatalf("synthesize took %s, want timeout near 50ms", elapsed)
		}
	})
	t.Run("canceled-context", func(t *testing.T) {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer server.Close()
		defer close(release)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, err := newTTSClient().synthesize(ctx, config.GB28181VoiceBroadcastConfig{TTSURL: server.URL}, "hello")
		if !errors.Is(err, ErrVoiceBroadcastTTSFailed) {
			t.Fatalf("error = %v, want TTS failure on canceled context", err)
		}
	})
}
