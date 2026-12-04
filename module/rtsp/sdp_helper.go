package rtsp

import (
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/im-pingo/liveforge/pkg/avframe"
	"github.com/im-pingo/liveforge/pkg/sdp"
)

// encodingNameToCodec maps SDP encoding names to internal codec types.
var encodingNameToCodec = map[string]avframe.CodecType{
	"H264":          avframe.CodecH264,
	"H265":          avframe.CodecH265,
	"VP8":           avframe.CodecVP8,
	"VP9":           avframe.CodecVP9,
	"AV1":           avframe.CodecAV1,
	"MPEG4-GENERIC": avframe.CodecAAC,
	"MP4A-LATM":     avframe.CodecAAC,
	"OPUS":          avframe.CodecOpus,
	"MPA":           avframe.CodecMP3,
	"PCMU":          avframe.CodecG711U,
	"PCMA":          avframe.CodecG711A,
	"G722":          avframe.CodecG722,
	"G729":          avframe.CodecG729,
	"SPEEX":         avframe.CodecSpeex,
}

// sdpToMediaInfo extracts MediaInfo from a parsed SDP SessionDescription.
func sdpToMediaInfo(sd *sdp.SessionDescription) *avframe.MediaInfo {
	info, _ := sdpToMediaInfoWithPT(sd)
	return info
}

// PTMap maps RTP payload types to codec types, as declared in the SDP.
type PTMap map[uint8]avframe.CodecType

// sdpToMediaInfoWithPT extracts MediaInfo and a PT-to-codec mapping from SDP.
func sdpToMediaInfoWithPT(sd *sdp.SessionDescription) (*avframe.MediaInfo, PTMap) {
	info := &avframe.MediaInfo{}
	ptMap := make(PTMap)

	for _, md := range sd.Media {
		if len(md.Formats) == 0 {
			continue
		}
		pt := md.Formats[0]
		rtpMap := md.RTPMap(pt)
		if rtpMap == nil {
			continue
		}

		codec, ok := encodingNameToCodec[strings.ToUpper(rtpMap.EncodingName)]
		if !ok {
			continue
		}

		// Record the SDP-declared PT for this codec.
		if pt >= 0 && pt <= 127 {
			ptMap[uint8(pt)] = codec
		}

		switch md.Type {
		case "video":
			if info.VideoCodec == 0 {
				info.VideoCodec = codec
				// Extract sprop-parameter-sets for H.264 sequence header
				if codec == avframe.CodecH264 {
					fmtp := md.FMTP(pt)
					if seqHeader := parseSPropParameterSets(fmtp); len(seqHeader) > 0 {
						info.VideoSequenceHeader = seqHeader
					}
				}
			}
		case "audio":
			if info.AudioCodec == 0 {
				info.AudioCodec = codec
				info.SampleRate = rtpMap.ClockRate
				info.Channels = rtpMap.Channels
				if info.Channels == 0 {
					info.Channels = 1
				}
				if codec == avframe.CodecAAC {
					info.AudioSequenceHeader = sdp.ParseAACConfig(md.FMTP(pt))
				}
			}
		}
	}

	return info, ptMap
}

// parseSPropParameterSets extracts SPS/PPS from the fmtp sprop-parameter-sets
// value and returns them as an AVCDecoderConfigurationRecord (matching RTMP/FLV format).
func parseSPropParameterSets(fmtp string) []byte {
	return sdp.ParseH264SPropParameterSets(fmtp)
}

// extractTrackID extracts the trackID from an RTSP URL.
// e.g., "rtsp://host/live/test/trackID=0" -> 0, true
// Returns -1, false if no trackID is found.
func extractTrackID(rawURL string) (int, bool) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return -1, false
	}
	segment := path.Base(u.Path)
	value, ok := strings.CutPrefix(segment, "trackID=")
	if !ok || value == "" {
		return -1, false
	}
	id, err := strconv.Atoi(value)
	if err != nil || id < 0 {
		return -1, false
	}
	return id, true
}
