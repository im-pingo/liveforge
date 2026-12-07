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

// extractTrackID extracts the track index from an RTSP URL. Clients address
// tracks through the a=control value they announced (ffmpeg uses streamid=N,
// GStreamer stream=N) or through the trackID=N convention LiveForge publishes
// in DESCRIBE responses.
// e.g., "rtsp://host/live/test/streamid=0" -> 0, true
// Returns -1, false if no supported track suffix is found.
func extractTrackID(rawURL string) (int, bool) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return -1, false
	}
	segment := path.Base(u.Path)
	for _, prefix := range []string{"trackID=", "streamid=", "stream="} {
		value, ok := strings.CutPrefix(segment, prefix)
		if !ok {
			continue
		}
		if value == "" {
			return -1, false
		}
		id, err := strconv.Atoi(value)
		if err != nil || id < 0 {
			return -1, false
		}
		return id, true
	}
	return -1, false
}

// announcedControlPaths maps track IDs to the URL path a SETUP request must
// carry for each track a client announced. Tracks without a usable control
// value are absent and fall back to the URL suffix convention.
func announcedControlPaths(sd *sdp.SessionDescription, req *Request) map[int]string {
	if sd == nil || req == nil {
		return nil
	}
	base := req.URL
	if contentBase := req.Headers.Get("Content-Base"); contentBase != "" {
		base = contentBase
	}
	sessionControl := ""
	for _, attr := range sd.Attributes {
		if attr.Key == "control" {
			sessionControl = attr.Value
			break
		}
	}

	hasVideo := false
	for _, md := range sd.Media {
		if md.Type == "video" && mediaHasSupportedCodec(md) {
			hasVideo = true
			break
		}
	}

	paths := make(map[int]string)
	for _, md := range sd.Media {
		if !mediaHasSupportedCodec(md) {
			continue
		}
		trackID := -1
		switch md.Type {
		case "video":
			trackID = 0
		case "audio":
			if hasVideo {
				trackID = 1
			} else {
				trackID = 0
			}
		}
		if trackID < 0 {
			continue
		}
		if _, exists := paths[trackID]; exists {
			continue
		}
		control := md.Control()
		if control == "" {
			control = sessionControl
		}
		if controlPath := resolveControlPath(base, control); controlPath != "" {
			paths[trackID] = controlPath
		}
	}
	return paths
}

// mediaHasSupportedCodec mirrors sdpToMediaInfoWithPT: only the first format
// of a media section is inspected, and it must map to a known codec.
func mediaHasSupportedCodec(md *sdp.MediaDescription) bool {
	if len(md.Formats) == 0 {
		return false
	}
	pt := md.Formats[0]
	if pt < 0 || pt > 127 {
		return false
	}
	rtpMap := md.RTPMap(pt)
	if rtpMap == nil {
		return false
	}
	_, ok := encodingNameToCodec[strings.ToUpper(rtpMap.EncodingName)]
	return ok
}

// resolveControlPath resolves an SDP a=control value against the announce base
// URL and returns the URL path it addresses. Empty and session-level "*"
// values are not individually addressable and yield no path.
func resolveControlPath(baseURL, control string) string {
	control = strings.TrimSpace(control)
	if control == "" || control == "*" {
		return ""
	}
	if u, err := url.Parse(control); err == nil && u.IsAbs() {
		return normalizeControlPath(u.Path)
	}
	if strings.HasPrefix(control, "/") {
		return normalizeControlPath(control)
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	return normalizeControlPath(strings.TrimRight(base.Path, "/") + "/" + control)
}

// normalizeControlPath makes control values comparable across URL forms.
func normalizeControlPath(p string) string {
	p = strings.TrimRight(p, "/")
	if p == "" {
		return "/"
	}
	return p
}
