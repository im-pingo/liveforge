package core

import "time"

// DVRClipSegment describes one finalized DVR segment that can be remuxed into
// a rewind clip. StartDTS and DurationMS use the stream's media timeline in
// milliseconds; StartTime is the wall clock when the segment started.
type DVRClipSegment struct {
	SeqNum     int       `json:"seq_num"`
	StartTime  time.Time `json:"start_time"`
	StartDTS   int64     `json:"start_dts_ms"`
	DurationMS int64     `json:"duration_ms"`
	Size       int64     `json:"size_bytes,omitempty"`
	// Path is the local segment file path used by in-process remuxing. It is
	// never serialized to API responses.
	Path string `json:"-"`
}

// DVRClipSource exposes retained DVR segments to the capture module without
// importing it. It is implemented by the DVR module and resolved by name.
type DVRClipSource interface {
	DVRClipSegments(streamKey string) ([]DVRClipSegment, bool)
}
