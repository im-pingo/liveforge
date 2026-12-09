package fmp4

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
)

// Emsg is one ISO BMFF event message. Times are milliseconds on the stream's
// media timeline, the same domain as the analyze module's dts_ms. The box is
// written with a 1000 Hz timescale.
type Emsg struct {
	SchemeIDURI string
	Value       string
	TimeMS      int64
	DurationMS  int64
	ID          uint32
	Data        []byte
}

// BuildEmsgBox serializes an emsg box (version 1). The box is meant to be
// placed before the moof of the segment that covers the event time; players
// such as Shaka and hls.js surface it as timed metadata.
func BuildEmsgBox(ev Emsg) []byte {
	scheme := sanitizeEmsgString(ev.SchemeIDURI)
	value := sanitizeEmsgString(ev.Value)

	timeMS := ev.TimeMS
	if timeMS < 0 {
		timeMS = 0
	}
	duration := ev.DurationMS
	if duration < 0 {
		duration = 0
	}
	if duration > math.MaxUint32 {
		duration = math.MaxUint32
	}

	payload := make([]byte, 0, len(scheme)+len(value)+23+len(ev.Data))
	payload = append(payload, scheme...)
	payload = append(payload, 0)
	payload = append(payload, value...)
	payload = append(payload, 0)

	var num [8]byte
	binary.BigEndian.PutUint32(num[:4], 1000) // ticks per second
	payload = append(payload, num[:4]...)
	binary.BigEndian.PutUint64(num[:8], uint64(timeMS))
	payload = append(payload, num[:8]...)
	binary.BigEndian.PutUint32(num[:4], uint32(duration)) //nolint:gosec // clamped above
	payload = append(payload, num[:4]...)
	binary.BigEndian.PutUint32(num[:4], ev.ID)
	payload = append(payload, num[:4]...)
	payload = append(payload, ev.Data...)

	var buf bytes.Buffer
	_ = WriteFullBox(&buf, BoxEmsg, 1, 0, payload)
	return buf.Bytes()
}

// sanitizeEmsgString keeps the null-terminated strings valid on the wire.
func sanitizeEmsgString(value string) string {
	if idx := strings.IndexByte(value, 0); idx >= 0 {
		return value[:idx]
	}
	return value
}

// PrependEmsgBoxes places the serialized event boxes ahead of a media segment.
func PrependEmsgBoxes(segment []byte, events []Emsg) []byte {
	if len(segment) == 0 || len(events) == 0 {
		return segment
	}
	boxes := make([][]byte, 0, len(events))
	total := len(segment)
	for _, ev := range events {
		box := BuildEmsgBox(ev)
		boxes = append(boxes, box)
		total += len(box)
	}
	out := make([]byte, 0, total)
	for _, box := range boxes {
		out = append(out, box...)
	}
	return append(out, segment...)
}
