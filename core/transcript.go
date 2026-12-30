package core

import "time"

// TranscriptSegment is one finalized transcript segment retained for a
// stream. Times are in the media DTS domain (milliseconds), matching
// analysis events and subtitle cues.
type TranscriptSegment struct {
	ID         string    `json:"id"`
	StreamKey  string    `json:"stream_key"`
	StartMS    int64     `json:"start_ms"`
	EndMS      int64     `json:"end_ms"`
	Text       string    `json:"text"`
	Language   string    `json:"language,omitempty"`
	Speaker    string    `json:"speaker,omitempty"`
	Confidence float64   `json:"confidence,omitempty"`
	Source     string    `json:"source,omitempty"`
	ReceivedAt time.Time `json:"received_at"`
}

// TranscriptChapter is one titled span of a stream insight. Times are in the
// media DTS domain (milliseconds), matching TranscriptSegment.
type TranscriptChapter struct {
	ID      string `json:"id,omitempty"`
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
	Title   string `json:"title"`
	Summary string `json:"summary,omitempty"`
}

// TranscriptInsight is an externally produced summary and chapter outline of
// a stream transcript, for example the result of an LLM pass over the
// segments. One insight is retained per stream.
type TranscriptInsight struct {
	StreamKey string              `json:"stream_key"`
	Language  string              `json:"language,omitempty"`
	Summary   string              `json:"summary"`
	Chapters  []TranscriptChapter `json:"chapters"`
	Source    string              `json:"source,omitempty"`
	UpdatedAt time.Time           `json:"updated_at"`
}

// TranscriptResult is one bounded transcript query result. Segments are in
// chronological order and Truncated reports that older matches were dropped
// by the requested limit. Insight carries the stream insight when one exists.
type TranscriptResult struct {
	StreamKey string              `json:"stream_key"`
	Segments  []TranscriptSegment `json:"segments"`
	Total     int                 `json:"total"`
	Truncated bool                `json:"truncated"`
	Insight   *TranscriptInsight  `json:"insight,omitempty"`
}

// TranscriptReader exposes the rolling transcript to the management plane
// without importing the transcript module.
type TranscriptReader interface {
	Transcript(streamKey string, sinceMS, untilMS int64, query string, limit int) (TranscriptResult, error)
}

// TranscriptWriter appends externally produced segments, for example the
// result of transcribing a recorded call. It reports how many segments were
// accepted.
type TranscriptWriter interface {
	AppendTranscript(streamKey string, segments []TranscriptSegment) (int, error)
}
