package capture

import (
	"bytes"
	"testing"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestAnnexBFrameConvertsAVCC(t *testing.T) {
	frame := avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
		avframe.FrameTypeKeyframe, 0, 0, []byte{0x00, 0x00, 0x00, 0x02, 0x65, 0x01})
	got, err := annexBFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x01}
	if !bytes.Equal(got, want) {
		t.Fatalf("annexBFrame() = %x, want %x", got, want)
	}
}

func TestAnnexBFramePassesThroughAnnexB(t *testing.T) {
	payload := []byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9a}
	frame := avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
		avframe.FrameTypeInterframe, 0, 0, payload)
	got, err := annexBFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("annexBFrame() = %x, want %x", got, payload)
	}
}

func TestAnnexBFrameRejectsEmptyPayload(t *testing.T) {
	if _, err := annexBFrame(&avframe.AVFrame{}); err == nil {
		t.Fatal("empty frame should fail")
	}
}

func TestAnnexBParameterSetsFromAVCRecord(t *testing.T) {
	sps := []byte{0x67, 0x42, 0x00, 0x1E, 0x95, 0xA8}
	pps := []byte{0x68, 0xCE, 0x3C, 0x80}
	record := make([]byte, 0, 8+len(sps)+3+len(pps))
	record = append(record, 0x01, sps[1], sps[2], sps[3], 0xFF, 0xE1,
		byte(len(sps)>>8), byte(len(sps))) //nolint:gosec // fixture NAL lengths are below 256
	record = append(record, sps...)
	record = append(record, 0x01, byte(len(pps)>>8), byte(len(pps))) //nolint:gosec // fixture NAL lengths are below 256
	record = append(record, pps...)

	seq := avframe.NewAVFrame(avframe.MediaTypeVideo, avframe.CodecH264,
		avframe.FrameTypeSequenceHeader, 0, 0, record)
	got, err := annexBParameterSets(avframe.CodecH264, seq)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Join([][]byte{
		{0x00, 0x00, 0x00, 0x01}, sps,
		{0x00, 0x00, 0x00, 0x01}, pps,
	}, nil)
	if !bytes.Equal(got, want) {
		t.Fatalf("annexBParameterSets() = %x, want %x", got, want)
	}
}

func TestAnnexBParameterSetsRejectsMissingHeader(t *testing.T) {
	if _, err := annexBParameterSets(avframe.CodecH264, nil); err == nil {
		t.Fatal("missing sequence header should fail")
	}
}

func TestFFmpegInputFormat(t *testing.T) {
	if format, ok := ffmpegInputFormat(avframe.CodecH264); !ok || format != "h264" {
		t.Fatalf("H.264 format = %q, %v", format, ok)
	}
	if format, ok := ffmpegInputFormat(avframe.CodecH265); !ok || format != "hevc" {
		t.Fatalf("H.265 format = %q, %v", format, ok)
	}
	if _, ok := ffmpegInputFormat(avframe.CodecAV1); ok {
		t.Fatal("AV1 snapshots are not supported")
	}
}

func TestClipAudioSupported(t *testing.T) {
	for _, codec := range []avframe.CodecType{avframe.CodecAAC, avframe.CodecOpus, avframe.CodecMP3} {
		if !clipAudioSupported(codec) {
			t.Fatalf("%s should be supported", codec)
		}
	}
	for _, codec := range []avframe.CodecType{avframe.CodecG711A, avframe.CodecG711U, avframe.CodecG722} {
		if clipAudioSupported(codec) {
			t.Fatalf("%s should not be supported", codec)
		}
	}
}

func TestIsJPEG(t *testing.T) {
	if !isJPEG([]byte{0xFF, 0xD8, 0x01, 0xFF, 0xD9}) {
		t.Fatal("valid JPEG rejected")
	}
	if isJPEG([]byte{0xFF, 0xD8, 0x01}) {
		t.Fatal("truncated JPEG accepted")
	}
	if isJPEG(nil) {
		t.Fatal("empty payload accepted")
	}
}

func TestCappedBufferBoundsOutput(t *testing.T) {
	buffer := &cappedBuffer{max: 4}
	if _, err := buffer.Write([]byte("abcdef")); err != nil {
		t.Fatal(err)
	}
	if got := buffer.String(); got != "abcd" {
		t.Fatalf("capped output = %q", got)
	}
}
