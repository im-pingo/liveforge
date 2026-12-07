package record

import (
	"testing"

	"github.com/im-pingo/liveforge/pkg/avframe"
)

func TestMP4FrameWriterRejectsUnsupportedCodecs(t *testing.T) {
	writer := &mp4FrameWriter{}
	tests := []struct {
		name  string
		frame *avframe.AVFrame
	}{
		{
			name: "H.265 video",
			frame: &avframe.AVFrame{
				MediaType: avframe.MediaTypeVideo, Codec: avframe.CodecH265,
				FrameType: avframe.FrameTypeSequenceHeader, Payload: []byte{1, 2},
			},
		},
		{
			name: "G.711 audio",
			frame: &avframe.AVFrame{
				MediaType: avframe.MediaTypeAudio, Codec: avframe.CodecG711A,
				FrameType: avframe.FrameTypeInterframe, Payload: []byte{1, 2},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := writer.writeFrame(nil, tt.frame); err == nil {
				t.Fatalf("classic MP4 writer accepted %s", tt.name)
			}
		})
	}
}
