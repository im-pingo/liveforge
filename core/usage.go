package core

// UsageRecorder receives completed tenant-scoped usage quantities. Modules
// that account usage over time, such as the quota rolling window or billing
// meters, implement it and receive calls from the Server recording helpers.
type UsageRecorder interface {
	RecordCaptureBytes(streamKey string, bytes int64)
	RecordAnalyzeBytes(streamKey string, bytes int64)
	RecordVoiceSeconds(streamKey string, seconds int64)
}

// RecordCaptureBytes delivers completed capture artifact bytes to every
// registered module implementing UsageRecorder. Non-positive values are
// ignored. A nil server is a no-op.
func (s *Server) RecordCaptureBytes(streamKey string, bytes int64) {
	if s == nil || bytes <= 0 {
		return
	}
	for _, m := range s.moduleSnapshot() {
		if recorder, ok := m.(UsageRecorder); ok {
			recorder.RecordCaptureBytes(streamKey, bytes)
		}
	}
}

// RecordAnalyzeBytes delivers media bytes submitted to an analysis backend to
// every registered module implementing UsageRecorder.
func (s *Server) RecordAnalyzeBytes(streamKey string, bytes int64) {
	if s == nil || bytes <= 0 {
		return
	}
	for _, m := range s.moduleSnapshot() {
		if recorder, ok := m.(UsageRecorder); ok {
			recorder.RecordAnalyzeBytes(streamKey, bytes)
		}
	}
}

// RecordVoiceSeconds delivers connected voice AI call time to every registered
// module implementing UsageRecorder.
func (s *Server) RecordVoiceSeconds(streamKey string, seconds int64) {
	if s == nil || seconds <= 0 {
		return
	}
	for _, m := range s.moduleSnapshot() {
		if recorder, ok := m.(UsageRecorder); ok {
			recorder.RecordVoiceSeconds(streamKey, seconds)
		}
	}
}
