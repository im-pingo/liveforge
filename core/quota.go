package core

import "errors"

// ErrQuotaExceeded reports that admitting work for a stream would exceed its
// tenant quota. Callers translate it to a retryable rejection: a failed
// publish, a failed subscribe, or HTTP 429 on management actions.
var ErrQuotaExceeded = errors.New("tenant quota exceeded")

// QuotaService admits and accounts tenant-scoped media and AI work. Modules
// resolve it through ModuleByName("quota"); a nil service means quota
// enforcement is disabled.
//
// Acquire and release calls are keyed by stable IDs so that release is
// idempotent across hangup, bridge teardown, and shutdown paths.
type QuotaService interface {
	AcquireAnalyzeSession(streamKey, sessionID string) error
	ReleaseAnalyzeSession(sessionID string)
	AcquireVoiceCall(streamKey, callID string) error
	ReleaseVoiceCall(callID string)
	AllowCapture(streamKey string) error
	RecordCaptureBytes(streamKey string, bytes int64)
	RecordAnalyzeBytes(streamKey string, bytes int64)
	RecordVoiceSeconds(streamKey string, seconds int64)
}
