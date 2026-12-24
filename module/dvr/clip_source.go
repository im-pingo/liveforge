package dvr

import (
	"math"

	"github.com/im-pingo/liveforge/core"
)

var _ core.DVRClipSource = (*Module)(nil)

// DVRClipSegments returns the finalized segments retained for streamKey in
// timeline order. It implements core.DVRClipSource so the capture module can
// remux rewind clips without importing the DVR module. The session may have
// stopped publishing; its retained index stays available until cleanup.
func (m *Module) DVRClipSegments(streamKey string) ([]core.DVRClipSegment, bool) {
	m.mu.Lock()
	session := m.sessions[streamKey]
	m.mu.Unlock()
	if session == nil {
		return nil, false
	}
	segments := session.Index().Segments()
	out := make([]core.DVRClipSegment, 0, len(segments))
	for _, seg := range segments {
		if seg.DiskPath == "" || seg.StartDTS < 0 || seg.Duration <= 0 {
			continue
		}
		durationMS := int64(math.Round(seg.Duration * 1000))
		if durationMS <= 0 {
			continue
		}
		out = append(out, core.DVRClipSegment{
			SeqNum:     seg.SeqNum,
			StartTime:  seg.StartTime.UTC(),
			StartDTS:   seg.StartDTS,
			DurationMS: durationMS,
			Size:       seg.Size,
			Path:       seg.DiskPath,
		})
	}
	return out, true
}
