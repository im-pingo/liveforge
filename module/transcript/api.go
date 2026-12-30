package transcript

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const maxIngestRequestBytes = 1 << 20

type ingestRequest struct {
	Segments []ingestSegment `json:"segments"`
}

type ingestSegment struct {
	ID         string  `json:"id,omitempty"`
	StartMS    int64   `json:"start_ms"`
	EndMS      int64   `json:"end_ms"`
	Text       string  `json:"text"`
	Language   string  `json:"language,omitempty"`
	Speaker    string  `json:"speaker,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
}

func (m *Module) handleIngest(w http.ResponseWriter, r *http.Request) {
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
	limit := int64(cfg.MaxSegmentsPerRequest) * int64(cfg.MaxTextBytes+256)
	if limit < 64<<10 {
		limit = 64 << 10
	}
	if limit > maxIngestRequestBytes {
		limit = maxIngestRequestBytes
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	var request ingestRequest
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid transcript request body"})
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid transcript request body"})
		return
	}
	if len(request.Segments) == 0 || len(request.Segments) > cfg.MaxSegmentsPerRequest {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("segments must contain between 1 and %d entries", cfg.MaxSegmentsPerRequest),
		})
		return
	}
	if !m.consentAllowed(streamKey) {
		m.consentDrops.Add(uint64(len(request.Segments))) // #nosec G115 -- request segments are positive and bounded.
		writeJSON(w, http.StatusForbidden, map[string]string{"error": core.ErrConsentDenied.Error()})
		return
	}
	now := time.Now().UTC()
	segments := make([]core.TranscriptSegment, 0, len(request.Segments))
	for i, input := range request.Segments {
		segment, err := validateIngestSegment(input, *cfg, now)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("segments[%d]: %v", i, err),
			})
			return
		}
		segment.Text = m.redactText(segment.Text)
		segments = append(segments, segment)
	}
	evicted := m.store.add(streamKey, segments, *cfg)
	m.persistChanged(streamKey, evicted)
	m.accepted.Add(uint64(len(segments))) // #nosec G115 -- segment count is positive and bounded.
	writeJSON(w, http.StatusOK, map[string]any{
		"accepted": len(segments),
		"segments": m.store.count(streamKey),
	})
}

func validateIngestSegment(input ingestSegment, cfg config.TranscriptConfig, now time.Time) (core.TranscriptSegment, error) {
	if !utf8.ValidString(input.Text) {
		return core.TranscriptSegment{}, errors.New("text must be valid UTF-8")
	}
	text := normalizeText(input.Text)
	if text == "" {
		return core.TranscriptSegment{}, errors.New("text must not be blank")
	}
	if len(text) > cfg.MaxTextBytes {
		return core.TranscriptSegment{}, fmt.Errorf("text must not exceed %d bytes", cfg.MaxTextBytes)
	}
	if input.StartMS < 0 {
		return core.TranscriptSegment{}, errors.New("start_ms must not be negative")
	}
	if input.EndMS <= input.StartMS {
		return core.TranscriptSegment{}, errors.New("end_ms must be greater than start_ms")
	}
	if input.EndMS-input.StartMS > maxSegmentDuration.Milliseconds() {
		return core.TranscriptSegment{}, fmt.Errorf("segment must not span more than %s", maxSegmentDuration)
	}
	id := strings.TrimSpace(input.ID)
	if len(id) > maxIDBytes || !utf8.ValidString(id) {
		return core.TranscriptSegment{}, fmt.Errorf("id must be valid UTF-8 and at most %d bytes", maxIDBytes)
	}
	language := strings.TrimSpace(input.Language)
	if len(language) > maxLanguageBytes {
		return core.TranscriptSegment{}, fmt.Errorf("language must not exceed %d bytes", maxLanguageBytes)
	}
	speaker := strings.TrimSpace(input.Speaker)
	if len(speaker) > maxSpeakerBytes {
		return core.TranscriptSegment{}, fmt.Errorf("speaker must not exceed %d bytes", maxSpeakerBytes)
	}
	if input.Confidence < 0 || input.Confidence > 1 {
		return core.TranscriptSegment{}, errors.New("confidence must be between 0 and 1")
	}
	return core.TranscriptSegment{
		ID:         id,
		StartMS:    input.StartMS,
		EndMS:      input.EndMS,
		Text:       text,
		Language:   language,
		Speaker:    speaker,
		Confidence: input.Confidence,
		Source:     "api",
		ReceivedAt: now,
	}, nil
}

func (m *Module) handleQuery(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return
	}
	streamKey, ok := transcriptStreamKey(w, r)
	if !ok {
		return
	}
	params := r.URL.Query()
	sinceMS, err := parseTranscriptMS(params.Get("since_ms"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "since_ms " + err.Error()})
		return
	}
	untilMS, err := parseTranscriptMS(params.Get("until_ms"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "until_ms " + err.Error()})
		return
	}
	if untilMS > 0 && untilMS <= sinceMS {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "until_ms must be greater than since_ms"})
		return
	}
	search := strings.TrimSpace(params.Get("q"))
	if len(search) > maxSearchBytes {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("q must not exceed %d bytes", maxSearchBytes),
		})
		return
	}
	limit := defaultQueryLimit
	if raw := strings.TrimSpace(params.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		limit = parsed
	}
	if limit > maxQueryLimit {
		limit = maxQueryLimit
	}
	if cfg.MaxSegments > 0 && limit > cfg.MaxSegments {
		limit = cfg.MaxSegments
	}

	result := m.store.query(streamKey, sinceMS, untilMS, search, limit, cfg.Retention)
	switch format := strings.ToLower(strings.TrimSpace(params.Get("format"))); format {
	case "", "json":
		if insight, ok := m.store.insight(streamKey, cfg.Retention); ok {
			result.Insight = &insight
		}
		writeJSON(w, http.StatusOK, result)
	case "vtt":
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(renderWebVTT(result.Segments))
	case "srt":
		w.Header().Set("Content-Type", "application/x-subrip; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(renderSRT(result.Segments))
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "format must be json, vtt, or srt"})
	}
}

// handleSearch matches a case-insensitive substring against every retained
// stream transcript and returns the newest matches first.
func (m *Module) handleSearch(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return
	}
	params := r.URL.Query()
	search := strings.TrimSpace(params.Get("q"))
	if search == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "q must not be blank"})
		return
	}
	if len(search) > maxSearchBytes {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("q must not exceed %d bytes", maxSearchBytes),
		})
		return
	}
	limit := defaultSearchLimit
	if raw := strings.TrimSpace(params.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		limit = parsed
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	results, total, truncated := m.store.search(search, limit, cfg.Retention)
	if results == nil {
		results = []core.TranscriptSegment{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query":     search,
		"total":     total,
		"count":     len(results),
		"truncated": truncated,
		"results":   results,
	})
}

func (m *Module) handleClear(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return
	}
	streamKey, ok := transcriptStreamKey(w, r)
	if !ok {
		return
	}
	if err := m.clearStream(streamKey); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errTranscriptPersist.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cleared": true, "stream_key": streamKey})
}

func (m *Module) handleEraseAll(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return
	}
	if strings.TrimSpace(r.URL.Query().Get("confirm")) != "erase_all" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "erasing every transcript requires confirm=erase_all"})
		return
	}
	erased, err := m.eraseAllStreams()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errTranscriptPersist.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"erased": erased})
}

// handleExport returns every retained transcript as one bulk document. The
// per-stream query endpoint remains the bounded view; export is intended for
// compliance export and backup.
func (m *Module) handleExport(w http.ResponseWriter, r *http.Request) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errDisabled.Error()})
		return
	}
	keys := m.store.keys()
	sort.Strings(keys)
	transcripts := make([]transcriptDoc, 0, len(keys))
	for _, key := range keys {
		segments := m.store.export(key, cfg.Retention)
		insight, hasInsight := m.store.insight(key, cfg.Retention)
		if len(segments) == 0 && !hasInsight {
			continue
		}
		if segments == nil {
			segments = []core.TranscriptSegment{}
		}
		doc := transcriptDoc{StreamKey: key, Segments: segments}
		if hasInsight {
			doc.Insight = &insight
		}
		transcripts = append(transcripts, doc)
	}
	switch format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format"))); format {
	case "", "json":
		writeJSON(w, http.StatusOK, map[string]any{"count": len(transcripts), "transcripts": transcripts})
	case "ndjson":
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		for _, transcript := range transcripts {
			if err := enc.Encode(transcript); err != nil {
				return
			}
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "format must be json or ndjson"})
	}
}

func (m *Module) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, m.status())
}

func transcriptStreamKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	streamKey := strings.TrimPrefix(r.PathValue("stream_key"), "/")
	streamKey = strings.TrimSpace(streamKey)
	if streamKey == "" || len(streamKey) > 512 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "stream key must not be empty"})
		return "", false
	}
	return streamKey, true
}

func parseTranscriptMS(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, errors.New("must be a non-negative integer")
	}
	return value, nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// renderWebVTT exports the retained segments as one WebVTT document rebased to
// the earliest segment so the file starts at 00:00:00.000.
func renderWebVTT(segments []core.TranscriptSegment) []byte {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	if len(segments) == 0 {
		return []byte(b.String())
	}
	base := segments[0].StartMS
	if base < 0 {
		base = 0
	}
	for _, segment := range segments {
		from := segment.StartMS - base
		to := segment.EndMS - base
		if to <= from {
			continue
		}
		text := escapeVTTCueText(segment.Text)
		if text == "" {
			continue
		}
		fmt.Fprintf(&b, "%s --> %s\n%s\n\n", formatVTTTimestamp(from), formatVTTTimestamp(to), text)
	}
	return []byte(b.String())
}

// renderSRT exports the retained segments as one SubRip document rebased to
// the earliest segment so the file starts at 00:00:00,000.
func renderSRT(segments []core.TranscriptSegment) []byte {
	var b strings.Builder
	if len(segments) == 0 {
		return []byte(b.String())
	}
	base := segments[0].StartMS
	if base < 0 {
		base = 0
	}
	index := 0
	for _, segment := range segments {
		from := segment.StartMS - base
		to := segment.EndMS - base
		if to <= from {
			continue
		}
		text := normalizeSubtitleText(segment.Text)
		if text == "" {
			continue
		}
		index++
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", index, formatSRTTimestamp(from), formatSRTTimestamp(to), text)
	}
	return []byte(b.String())
}

func normalizeSubtitleText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	for strings.Contains(text, "\n\n") {
		text = strings.ReplaceAll(text, "\n\n", "\n")
	}
	return strings.TrimSpace(text)
}

func escapeVTTCueText(text string) string {
	text = normalizeSubtitleText(text)
	text = strings.ReplaceAll(text, "&", "&amp;")
	text = strings.ReplaceAll(text, "<", "&lt;")
	text = strings.ReplaceAll(text, ">", "&gt;")
	return text
}

func formatSRTTimestamp(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	hours := ms / 3_600_000
	ms %= 3_600_000
	minutes := ms / 60_000
	ms %= 60_000
	seconds := ms / 1_000
	millis := ms % 1_000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", hours, minutes, seconds, millis)
}

func formatVTTTimestamp(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	hours := ms / 3_600_000
	ms %= 3_600_000
	minutes := ms / 60_000
	ms %= 60_000
	seconds := ms / 1_000
	millis := ms % 1_000
	return fmt.Sprintf("%02d:%02d:%02d.%03d", hours, minutes, seconds, millis)
}
