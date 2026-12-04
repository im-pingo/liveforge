package sdp

import (
	"encoding/base64"
	"encoding/hex"
	"strings"

	pkgrtp "github.com/im-pingo/liveforge/pkg/rtp"
)

func fmtpParameter(fmtp, key string) string {
	for _, part := range strings.Split(fmtp, ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && strings.EqualFold(strings.TrimSpace(name), key) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// ParseH264SPropParameterSets returns an AVC configuration record from SDP fmtp.
// Oversized or incomplete parameter sets are ignored.
func ParseH264SPropParameterSets(fmtp string) []byte {
	encoded := fmtpParameter(fmtp, "sprop-parameter-sets")
	if encoded == "" {
		return nil
	}
	var sps, pps []byte
	for _, value := range strings.Split(encoded, ",") {
		value = strings.TrimSpace(value)
		if len(value) == 0 || len(value) > 87384 {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(value)
		if err != nil || len(data) == 0 || len(data) > 65535 {
			continue
		}
		switch data[0] & 0x1f {
		case 7:
			if sps == nil {
				sps = data
			}
		case 8:
			if pps == nil {
				pps = data
			}
		}
	}
	if len(sps) < 4 || len(pps) == 0 {
		return nil
	}
	annexB := make([]byte, 0, 8+len(sps)+len(pps))
	annexB = append(annexB, 0, 0, 0, 1)
	annexB = append(annexB, sps...)
	annexB = append(annexB, 0, 0, 0, 1)
	annexB = append(annexB, pps...)
	return pkgrtp.BuildAVCDecoderConfig(annexB)
}

// ParseAACConfig returns the AudioSpecificConfig from an SDP fmtp config value.
func ParseAACConfig(fmtp string) []byte {
	value := fmtpParameter(fmtp, "config")
	if len(value) == 0 || len(value) > 128 || len(value)%2 != 0 {
		return nil
	}
	config, err := hex.DecodeString(value)
	if err != nil {
		return nil
	}
	return config
}
