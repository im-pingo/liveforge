package core

// AnalysisEvent is one bounded result produced by an external analysis
// backend. Producers validate and bound every field before emitting it, so
// consumers can rely on the size limits.
type AnalysisEvent struct {
	Type       string         `json:"type"`
	Text       string         `json:"text,omitempty"`
	StartMS    int64          `json:"start_ms,omitempty"`
	EndMS      int64          `json:"end_ms,omitempty"`
	Confidence float64        `json:"confidence,omitempty"`
	Labels     []string       `json:"labels,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
}

// AnalysisWindow is the media time window, in stream DTS milliseconds,
// covered by one analysis job. It is attached to EventAnalysisResult as
// "window" so consumers can align moderation actions and subtitles with the
// frames that produced the event.
type AnalysisWindow struct {
	StartMS int64 `json:"start_ms"`
	EndMS   int64 `json:"end_ms"`
}
