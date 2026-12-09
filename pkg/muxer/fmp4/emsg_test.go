package fmp4

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestBuildEmsgBox(t *testing.T) {
	ev := Emsg{
		SchemeIDURI: "urn:liveforge:ai",
		Value:       "detection",
		TimeMS:      12500,
		DurationMS:  750,
		ID:          42,
		Data:        []byte(`{"label":"person"}`),
	}
	box := BuildEmsgBox(ev)

	if len(box) < 12 {
		t.Fatalf("box too short: %d", len(box))
	}
	size := int(binary.BigEndian.Uint32(box[0:4]))
	if size != len(box) {
		t.Fatalf("box size = %d, want %d", size, len(box))
	}
	if !bytes.Equal(box[4:8], BoxEmsg[:]) {
		t.Fatalf("box type = %q, want emsg", box[4:8])
	}
	if box[8] != 1 {
		t.Fatalf("version = %d, want 1", box[8])
	}

	offset := 12
	schemeEnd := bytes.IndexByte(box[offset:], 0)
	if schemeEnd < 0 || string(box[offset:offset+schemeEnd]) != ev.SchemeIDURI {
		t.Fatalf("scheme = %q", box[offset:offset+schemeEnd])
	}
	offset += schemeEnd + 1

	valueEnd := bytes.IndexByte(box[offset:], 0)
	if valueEnd < 0 || string(box[offset:offset+valueEnd]) != ev.Value {
		t.Fatalf("value = %q", box[offset:offset+valueEnd])
	}
	offset += valueEnd + 1

	if got := binary.BigEndian.Uint32(box[offset:]); got != 1000 {
		t.Errorf("timescale = %d, want 1000", got)
	}
	offset += 4
	if got := binary.BigEndian.Uint64(box[offset:]); got != 12500 {
		t.Errorf("presentation_time = %d, want 12500", got)
	}
	offset += 8
	if got := binary.BigEndian.Uint32(box[offset:]); got != 750 {
		t.Errorf("event_duration = %d, want 750", got)
	}
	offset += 4
	if got := binary.BigEndian.Uint32(box[offset:]); got != 42 {
		t.Errorf("id = %d, want 42", got)
	}
	offset += 4
	if !bytes.Equal(box[offset:], ev.Data) {
		t.Errorf("data = %q, want %q", box[offset:], ev.Data)
	}
}

func TestBuildEmsgBoxSanitizes(t *testing.T) {
	box := BuildEmsgBox(Emsg{
		SchemeIDURI: "urn:test\x00ignored",
		Value:       "v\x00ignored",
		TimeMS:      -5,
		DurationMS:  -1,
	})
	offset := 12
	schemeEnd := bytes.IndexByte(box[offset:], 0)
	if got := string(box[offset : offset+schemeEnd]); got != "urn:test" {
		t.Errorf("scheme = %q, want urn:test", got)
	}
	offset += schemeEnd + 1
	valueEnd := bytes.IndexByte(box[offset:], 0)
	if got := string(box[offset : offset+valueEnd]); got != "v" {
		t.Errorf("value = %q, want v", got)
	}
	offset += valueEnd + 1
	offset += 4
	if got := binary.BigEndian.Uint64(box[offset:]); got != 0 {
		t.Errorf("presentation_time = %d, want 0", got)
	}
	offset += 8
	if got := binary.BigEndian.Uint32(box[offset:]); got != 0 {
		t.Errorf("event_duration = %d, want 0", got)
	}
}

func TestPrependEmsgBoxes(t *testing.T) {
	segment := []byte("moof-mdAT")
	out := PrependEmsgBoxes(segment, []Emsg{
		{SchemeIDURI: "a", TimeMS: 1},
		{SchemeIDURI: "b", TimeMS: 2},
	})
	if !bytes.HasSuffix(out, segment) {
		t.Fatalf("segment suffix missing")
	}
	first := binary.BigEndian.Uint32(out[0:4])
	if !bytes.Equal(out[4:8], BoxEmsg[:]) {
		t.Fatalf("first box type = %q", out[4:8])
	}
	if !bytes.Equal(out[first+4:first+8], BoxEmsg[:]) {
		t.Fatalf("second box type = %q", out[first+4:first+8])
	}
	if got := PrependEmsgBoxes(segment, nil); !bytes.Equal(got, segment) {
		t.Fatalf("empty events changed the segment")
	}
}

func TestWriteSegmentWithEvents(t *testing.T) {
	payload := make([]byte, 20)
	payload[0] = 0x65 // IDR slice
	frame := &avframe.AVFrame{
		MediaType: avframe.MediaTypeVideo,
		Codec:     avframe.CodecH264,
		FrameType: avframe.FrameTypeKeyframe,
		Payload:   payload,
	}
	muxer := NewMuxer(avframe.CodecH264, 0)
	seg := muxer.WriteSegmentWithEvents([]*avframe.AVFrame{frame}, []Emsg{{SchemeIDURI: "urn:test", TimeMS: 10}})
	if len(seg) == 0 {
		t.Fatal("empty segment")
	}
	if !bytes.Equal(seg[4:8], BoxEmsg[:]) {
		t.Fatalf("segment does not start with emsg: %q", seg[4:8])
	}
	if got := muxer.WriteSegmentWithEvents(nil, []Emsg{{SchemeIDURI: "x"}}); got != nil {
		t.Fatalf("empty frames produced %d bytes", len(got))
	}
}
