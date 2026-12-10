package core

import (
	"errors"
	"time"
)

// ErrConsentDenied reports that AI processing was refused for a stream because
// the privacy module has no grant for the requested purpose.
var ErrConsentDenied = errors.New("consent denied for AI processing")

// ConsentPurpose names one AI processing activity subject to consent.
type ConsentPurpose string

const (
	// ConsentAnalyze gates out-of-process media analysis sessions.
	ConsentAnalyze ConsentPurpose = "analyze"
	// ConsentTranscript gates storing and returning transcript text.
	ConsentTranscript ConsentPurpose = "transcript"
	// ConsentRecording gates writing call recordings that are transcribed.
	ConsentRecording ConsentPurpose = "recording"
)

// ConsentStatusGranted and ConsentStatusDenied are the persisted decision
// values for one stream.
const (
	ConsentStatusGranted = "granted"
	ConsentStatusDenied  = "denied"
)

// ConsentPurposes lists every purpose the privacy module understands.
var ConsentPurposes = []ConsentPurpose{ConsentAnalyze, ConsentTranscript, ConsentRecording}

// ValidConsentPurpose reports whether purpose is known.
func ValidConsentPurpose(purpose ConsentPurpose) bool {
	for _, known := range ConsentPurposes {
		if purpose == known {
			return true
		}
	}
	return false
}

// ConsentRecord is the management view of one stream's consent decision.
// Default is true when no explicit record exists and the configured default
// applies instead.
type ConsentRecord struct {
	StreamKey string    `json:"stream_key"`
	Status    string    `json:"status"`
	Purposes  []string  `json:"purposes"`
	Default   bool      `json:"default,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	Note      string    `json:"note,omitempty"`
}

// ConsentService answers consent questions for AI processing entry points.
type ConsentService interface {
	// ConsentAllowed reports whether the stream grants consent for purpose.
	ConsentAllowed(streamKey string, purpose ConsentPurpose) bool
	// ConsentRecord returns the effective record, including the configured
	// default when no explicit record exists.
	ConsentRecord(streamKey string) ConsentRecord
}

// TextRedactor removes personally identifiable information from bounded text
// before it is stored or returned.
type TextRedactor interface {
	// Redact returns the cleaned text and the number of replacements.
	Redact(text string) (string, int)
}
