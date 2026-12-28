package voiceai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/internal/genai"
)

const transcribeOperation = "transcribe"

const maxTranscribeResponse = 1 << 20

type transcribeSegment struct {
	StartMS    int64   `json:"start_ms"`
	EndMS      int64   `json:"end_ms"`
	Text       string  `json:"text"`
	Speaker    string  `json:"speaker"`
	Confidence float64 `json:"confidence"`
}

type transcribeResponse struct {
	Segments []transcribeSegment `json:"segments"`
	Text     string              `json:"text"`
	GenAI    json.RawMessage     `json:"gen_ai,omitempty"`
}

// transcribeRecording posts a completed WAV to the transcription backend and
// writes the returned segments into the transcript module.
func (m *Module) transcribeRecording(ctx context.Context, cfg config.VoiceAIConfig, streamKey, callID, path string, duration time.Duration) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open recording: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat recording: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(cfg.Transcribe.Endpoint), file)
	if err != nil {
		return fmt.Errorf("build transcribe request: %w", err)
	}
	req.ContentLength = info.Size()
	req.Header.Set("Content-Type", "audio/wav")
	for name, value := range cfg.Transcribe.Headers {
		req.Header.Set(name, value)
	}
	client := &http.Client{Timeout: cfg.Transcribe.Timeout}
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		genai.ObserveOperation(transcribeOperation, time.Since(started), genai.Usage{}, err)
		return fmt.Errorf("transcribe request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		statusErr := fmt.Errorf("transcribe backend status %d", resp.StatusCode)
		genai.ObserveOperation(transcribeOperation, time.Since(started), genai.Usage{}, statusErr)
		return statusErr
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTranscribeResponse))
	if err != nil {
		genai.ObserveOperation(transcribeOperation, time.Since(started), genai.Usage{}, err)
		return fmt.Errorf("read transcribe response: %w", err)
	}
	var parsed transcribeResponse
	if unmarshalErr := json.Unmarshal(body, &parsed); unmarshalErr != nil {
		genai.ObserveOperation(transcribeOperation, time.Since(started), genai.Usage{}, unmarshalErr)
		return fmt.Errorf("decode transcribe response: %w", unmarshalErr)
	}
	usage, _ := genai.Parse(parsed.GenAI)
	genai.ObserveOperation(transcribeOperation, time.Since(started), usage, nil)
	segments := make([]core.TranscriptSegment, 0, len(parsed.Segments)+1)
	for _, segment := range parsed.Segments {
		segments = append(segments, core.TranscriptSegment{
			StartMS:    segment.StartMS,
			EndMS:      segment.EndMS,
			Text:       segment.Text,
			Speaker:    segment.Speaker,
			Confidence: segment.Confidence,
		})
	}
	if len(segments) == 0 && strings.TrimSpace(parsed.Text) != "" {
		segments = append(segments, core.TranscriptSegment{
			StartMS: 0,
			EndMS:   duration.Milliseconds(),
			Text:    parsed.Text,
		})
	}
	if len(segments) == 0 {
		return nil
	}
	if len(segments) > 256 {
		segments = segments[:256]
	}
	idPrefix := callID
	if idPrefix == "" {
		idPrefix = "voiceai"
	}
	for i := range segments {
		segments[i].ID = fmt.Sprintf("call-%s-%d", idPrefix, i)
		segments[i].Source = "voiceai"
		if language := strings.TrimSpace(cfg.Transcribe.Language); language != "" {
			segments[i].Language = language
		}
	}
	writer := m.transcriptWriter()
	if writer == nil {
		return errors.New("transcript module is not enabled")
	}
	accepted, err := writer.AppendTranscript(streamKey, segments)
	if err != nil {
		return fmt.Errorf("append transcript: %w", err)
	}
	if accepted == 0 {
		return errors.New("transcript rejected every segment")
	}
	return nil
}

func (m *Module) transcriptWriter() core.TranscriptWriter {
	if m.transcript != nil {
		return m.transcript
	}
	if m.server == nil {
		return nil
	}
	writer, _ := m.server.ModuleByName("transcript").(core.TranscriptWriter)
	return writer
}
