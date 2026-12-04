package sdp

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func TestParseH264SPropParameterSetsBounds(t *testing.T) {
	valid := ParseH264SPropParameterSets("packetization-mode=1; sprop-parameter-sets=Z0LADQ==,aMuD")
	if len(valid) == 0 || valid[0] != 1 {
		t.Fatalf("valid H.264 SDP config = %x", valid)
	}
	oversized := base64.StdEncoding.EncodeToString(append([]byte{0x67}, bytes.Repeat([]byte{0x42}, 65535)...))
	if got := ParseH264SPropParameterSets("sprop-parameter-sets=" + oversized + ",aMuD"); got != nil {
		t.Fatalf("accepted oversized SPS: %d bytes", len(got))
	}
}

func TestParseAACConfig(t *testing.T) {
	if got := ParseAACConfig("mode=AAC-hbr;config=1210"); !bytes.Equal(got, []byte{0x12, 0x10}) {
		t.Fatalf("AAC SDP config = %x", got)
	}
	for _, value := range []string{"121", "zzzz", strings.Repeat("a", 130)} {
		if got := ParseAACConfig("config=" + value); got != nil {
			t.Fatalf("accepted malformed AAC config %q", value)
		}
	}
}
