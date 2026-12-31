package transcript

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/core"
)

const (
	maxInsightRequestBytes = 1 << 20
	maxInsightSummaryBytes = 16 << 10
	maxChapterTitleBytes   = 256
	maxChapterSummaryBytes = 2048
	maxInsightChapters     = 200
	maxChapterDuration     = 24 * time.Hour
)

type insightRequest struct {
	Summary  string           `json:"summary"`
	Language string           `json:"language,omitempty"`
	Chapters []insightChapter `json:"chapters,omitempty"`
}

type insightChapter struct {
	ID      string `json:"id,omitempty"`
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Title   string `json:"title"`
	Summary string `json:"summary,omitempty"`
}

// validateInsightRequest normalizes and bounds an insight submitted through
// the management API. Text is redacted later, after the consent check.
func validateInsightRequest(streamKey string, input insightRequest, now time.Time) (core.TranscriptInsight, error) {
	summary, err := boundedInsightText(input.Summary, maxInsightSummaryBytes, "summary")
	if err != nil {
		return core.TranscriptInsight{}, err
	}
	language := strings.TrimSpace(input.Language)
	if len(language) > maxLanguageBytes {
		return core.TranscriptInsight{}, fmt.Errorf("language must not exceed %d bytes", maxLanguageBytes)
	}
	if len(input.Chapters) > maxInsightChapters {
		return core.TranscriptInsight{}, fmt.Errorf("chapters must not exceed %d entries", maxInsightChapters)
	}
	if summary == "" && len(input.Chapters) == 0 {
		return core.TranscriptInsight{}, errors.New("insight must include a summary or at least one chapter")
	}
	chapters := make([]core.TranscriptChapter, 0, len(input.Chapters))
	seen := make(map[string]bool, len(input.Chapters))
	for i, raw := range input.Chapters {
		chapter, err := validateInsightChapter(raw, len(chapters)+1)
		if err != nil {
			return core.TranscriptInsight{}, fmt.Errorf("chapters[%d]: %w", i, err)
		}
		if len(chapters) > 0 && chapter.StartMS < chapters[len(chapters)-1].EndMS {
			return core.TranscriptInsight{}, fmt.Errorf("chapters[%d]: chapters must be ordered and must not overlap", i)
		}
		if seen[chapter.ID] {
			return core.TranscriptInsight{}, fmt.Errorf("chapters[%d]: duplicate id %q", i, chapter.ID)
		}
		seen[chapter.ID] = true
		chapters = append(chapters, chapter)
	}
	return core.TranscriptInsight{
		StreamKey: streamKey,
		Language:  language,
		Summary:   summary,
		Chapters:  chapters,
		Source:    "api",
		UpdatedAt: now,
	}, nil
}

func validateInsightChapter(raw insightChapter, position int) (core.TranscriptChapter, error) {
	title, err := boundedInsightText(raw.Title, maxChapterTitleBytes, "title")
	if err != nil {
		return core.TranscriptChapter{}, err
	}
	if title == "" {
		return core.TranscriptChapter{}, errors.New("title must not be blank")
	}
	summary, err := boundedInsightText(raw.Summary, maxChapterSummaryBytes, "summary")
	if err != nil {
		return core.TranscriptChapter{}, err
	}
	id := strings.TrimSpace(raw.ID)
	if !utf8.ValidString(id) || len(id) > maxIDBytes {
		return core.TranscriptChapter{}, fmt.Errorf("id must be valid UTF-8 and at most %d bytes", maxIDBytes)
	}
	if id == "" {
		id = "ch_" + strconv.Itoa(position)
	}
	if raw.StartMS < 0 {
		return core.TranscriptChapter{}, errors.New("start_ms must not be negative")
	}
	if raw.EndMS <= raw.StartMS {
		return core.TranscriptChapter{}, errors.New("end_ms must be greater than start_ms")
	}
	if raw.EndMS-raw.StartMS > maxChapterDuration.Milliseconds() {
		return core.TranscriptChapter{}, fmt.Errorf("chapter must not span more than %s", maxChapterDuration)
	}
	return core.TranscriptChapter{ID: id, StartMS: raw.StartMS, EndMS: raw.EndMS, Title: title, Summary: summary}, nil
}

func boundedInsightText(text string, limit int, field string) (string, error) {
	if !utf8.ValidString(text) {
		return "", fmt.Errorf("%s must be valid UTF-8", field)
	}
	cleaned := normalizeText(text)
	if len(cleaned) > limit {
		return "", fmt.Errorf("%s must not exceed %d bytes", field, limit)
	}
	return cleaned, nil
}

func (m *Module) handlePutInsight(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return
	}
	streamKey, ok := transcriptStreamKey(w, r)
	if !ok {
		return
	}
	if !matchStreamPattern(cfg.StreamPattern, streamKey) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "stream is not tracked by transcript"})
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxInsightRequestBytes))
	decoder.DisallowUnknownFields()
	var request insightRequest
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid insight request body"})
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid insight request body"})
		return
	}
	insight, err := validateInsightRequest(streamKey, request, time.Now().UTC())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if !m.consentAllowed(streamKey) {
		m.consentDrops.Add(1)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": core.ErrConsentDenied.Error()})
		return
	}
	insight.Summary = m.redactText(insight.Summary)
	for i := range insight.Chapters {
		insight.Chapters[i].Title = m.redactText(insight.Chapters[i].Title)
		insight.Chapters[i].Summary = m.redactText(insight.Chapters[i].Summary)
	}
	stored, evicted := m.store.setInsight(streamKey, insight, *cfg)
	m.persistChanged(streamKey, evicted)
	writeJSON(w, http.StatusOK, stored)
}

func (m *Module) handleGetInsight(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return
	}
	streamKey, ok := transcriptStreamKey(w, r)
	if !ok {
		return
	}
	insight, ok := m.store.insight(streamKey, cfg.Retention)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "insight not found"})
		return
	}
	writeJSON(w, http.StatusOK, insight)
}

func (m *Module) handleDeleteInsight(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return
	}
	streamKey, ok := transcriptStreamKey(w, r)
	if !ok {
		return
	}
	deleted, err := m.removeInsight(streamKey)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errTranscriptPersist.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "stream_key": streamKey})
}
