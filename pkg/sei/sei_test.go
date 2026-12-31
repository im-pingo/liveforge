package sei

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func avccNAL(nal []byte) []byte {
	out := make([]byte, 4+len(nal))
	binary.BigEndian.PutUint32(out[:4], uint32(len(nal))) // #nosec G115 -- test NAL units are small
	copy(out[4:], nal)
	return out
}

func TestAppendAndFindUserDataSEI(t *testing.T) {
	uuid := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	accessUnit := append(avccNAL([]byte{0x65, 0x88, 0x84, 0x00}), avccNAL([]byte{0x06, 0x05, 0x01, 0x80})...)
	for _, h265 := range []bool{false, true} {
		name := "h264"
		if h265 {
			name = "h265"
		}
		t.Run(name, func(t *testing.T) {
			data := []byte(`{"v":1,"label":"AIGC","content_id":"id-0001"}`)
			withSEI := AppendUserDataSEI(accessUnit, h265, uuid, data)
			if !bytes.HasPrefix(withSEI, accessUnit) {
				t.Fatalf("original access unit bytes were modified")
			}
			got, ok := FindUserDataSEI(withSEI, h265, uuid)
			if !ok {
				t.Fatalf("user data SEI not found")
			}
			if string(got) != string(data) {
				t.Fatalf("got %q, want %q", got, data)
			}
		})
	}
}

func TestUserDataSEIEscapesStartCodeEmulation(t *testing.T) {
	uuid := [16]byte{9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9}
	// Data that contains a start-code-looking sequence must survive escaping.
	data := []byte{0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x02, 0x00, 0x00, 0x03, 0xFF}
	nal := BuildUserDataSEINAL(false, uuid, data)
	if bytes.Contains(nal, []byte{0x00, 0x00, 0x00, 0x01}) || bytes.Contains(nal, []byte{0x00, 0x00, 0x01}) {
		t.Fatalf("escaped SEI NAL still contains a start code: %x", nal)
	}
	withSEI := AppendUserDataSEI(avccNAL([]byte{0x65, 0x01}), false, uuid, data)
	got, ok := FindUserDataSEI(withSEI, false, uuid)
	if !ok || !bytes.Equal(got, data) {
		t.Fatalf("round trip failed: ok=%v got=%x", ok, got)
	}
}

func TestFindUserDataSEIMismatchAndMalformed(t *testing.T) {
	uuid := [16]byte{1}
	other := [16]byte{2}
	withSEI := AppendUserDataSEI(avccNAL([]byte{0x65, 0x01}), false, uuid, []byte("x"))
	if _, ok := FindUserDataSEI(withSEI, false, other); ok {
		t.Fatalf("found SEI for a different UUID")
	}
	// Length prefix exceeding the buffer is malformed and must not panic.
	malformed := []byte{0xFF, 0xFF, 0xFF, 0xFF, 0x06}
	if _, ok := FindUserDataSEI(malformed, false, uuid); ok {
		t.Fatalf("malformed payload reported a match")
	}
	// Truncated SEI payload size.
	truncated := append(avccNAL([]byte{0x06, 0x05, 0x10}), 0x00, 0x00)
	if _, ok := FindUserDataSEI(truncated, false, uuid); ok {
		t.Fatalf("truncated payload reported a match")
	}
}

func TestFindUserDataSEIH265SuffixSEI(t *testing.T) {
	uuid := [16]byte{7}
	nal := append([]byte{byte(h265NALTypeSuffixSEI << 1), 0x01}, escapeRBSP(append([]byte{0x05, 16}, uuid[:]...))...)
	au := avccNAL(nal)
	if _, ok := FindUserDataSEI(au, true, uuid); !ok {
		t.Fatalf("suffix SEI was not parsed")
	}
}

func TestFindUserDataSEIsCollectsAllMessages(t *testing.T) {
	first := [16]byte{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}
	second := [16]byte{2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2}
	for _, h265 := range []bool{false, true} {
		name := "h264"
		if h265 {
			name = "h265"
		}
		t.Run(name, func(t *testing.T) {
			au := avccNAL([]byte{0x65, 0x88, 0x84, 0x00})
			au = AppendUserDataSEI(au, h265, first, []byte(`{"AIGC":{"Label":"1"}}`))
			au = append(au, avccNAL([]byte{0x06, 0x05, 0x01, 0x80})...)
			au = AppendUserDataSEI(au, h265, second, []byte("second"))
			messages := FindUserDataSEIs(au, h265)
			if len(messages) != 2 {
				t.Fatalf("messages = %d, want 2: %+v", len(messages), messages)
			}
			if messages[0].UUID != first || string(messages[0].Data) != `{"AIGC":{"Label":"1"}}` {
				t.Fatalf("first message = %+v", messages[0])
			}
			if messages[1].UUID != second || string(messages[1].Data) != "second" {
				t.Fatalf("second message = %+v", messages[1])
			}
		})
	}
}

func TestFindUserDataSEIsIgnoresMalformedAndNonSEI(t *testing.T) {
	uuid := [16]byte{3}
	if got := FindUserDataSEIs([]byte{0xFF, 0xFF, 0xFF, 0xFF, 0x06}, false); len(got) != 0 {
		t.Fatalf("malformed payload returned %+v", got)
	}
	au := avccNAL([]byte{0x65, 0x88, 0x84})
	au = AppendUserDataSEI(au, false, uuid, []byte("x"))
	// A trailing truncated NAL keeps the messages found before it.
	au = append(au, 0x00, 0x00, 0x00, 0x05, 0x06)
	got := FindUserDataSEIs(au, false)
	if len(got) != 1 || got[0].UUID != uuid || string(got[0].Data) != "x" {
		t.Fatalf("messages before truncation = %+v", got)
	}
}
