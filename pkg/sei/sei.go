// Package sei encodes and parses H.264/H.265 SEI user_data_unregistered
// messages carried inside length-prefixed (AVCC/HVCC) access units.
//
// LiveForge media frames store H.264 and H.265 payloads in AVCC/HVCC form:
// every NAL unit is prefixed by a four-byte big-endian length. The helpers in
// this package append a NAL unit without touching existing NAL units and scan
// an access unit for a user_data_unregistered message identified by a 16-byte
// UUID.
package sei

import (
	"encoding/binary"
	"errors"
)

// PayloadTypeUserDataUnregistered is the SEI payload type for unregistered
// user data.
const PayloadTypeUserDataUnregistered = 5

// UserDataSEI is one user_data_unregistered message found in an access unit.
type UserDataSEI struct {
	UUID [16]byte
	Data []byte
}

const (
	h264NALTypeSEI         = 6
	h265NALTypePrefixSEI   = 39
	h265NALTypeSuffixSEI   = 40
	maxSEINALPayloadLength = 1 << 20 // defensive bound for one SEI NAL unit
)

// ErrMalformed reports an access unit or SEI message that cannot be parsed.
var ErrMalformed = errors.New("sei: malformed payload")

// AppendUserDataSEI appends a user_data_unregistered SEI NAL unit to an
// AVCC/HVCC access unit. codec identifies H.264 (6) or H.265 (39); callers pass
// the NAL type for the codec family they hold. The returned slice is a new
// allocation; the input payload is not modified.
func AppendUserDataSEI(payload []byte, h265 bool, uuid [16]byte, data []byte) []byte {
	nal := BuildUserDataSEINAL(h265, uuid, data)
	out := make([]byte, 0, len(payload)+4+len(nal))
	out = append(out, payload...)
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(nal))) // #nosec G115 -- SEI carries small metadata, far below the 4-byte length limit
	out = append(out, length[:]...)
	out = append(out, nal...)
	return out
}

// BuildUserDataSEINAL builds one SEI NAL unit (including its NAL header) that
// carries a user_data_unregistered message with the given UUID and data bytes.
func BuildUserDataSEINAL(h265 bool, uuid [16]byte, data []byte) []byte {
	messageLen := 16 + len(data)
	rbsp := make([]byte, 0, 2+messageLen+4)
	// payloadType and payloadSize are both < 255 in practice; emit the
	// repeated 0xFF form for completeness.
	rbsp = appendSEIValue(rbsp, PayloadTypeUserDataUnregistered)
	rbsp = appendSEIValue(rbsp, messageLen)
	rbsp = append(rbsp, uuid[:]...)
	rbsp = append(rbsp, data...)
	// rbsp_trailing_bits: a stop bit followed by zero alignment bits.
	rbsp = append(rbsp, 0x80)
	escaped := escapeRBSP(rbsp)
	nal := make([]byte, 0, 2+len(escaped))
	if h265 {
		// HEVC NAL header: forbidden_zero(1)=0, nal_unit_type(6)=39,
		// nuh_layer_id(6)=0, nuh_temporal_id_plus1(3)=1.
		nal = append(nal, byte(h265NALTypePrefixSEI<<1), 0x01)
	} else {
		// AVC NAL header: forbidden_zero(1)=0, nal_ref_idc(2)=0, type(5)=6.
		nal = append(nal, byte(h264NALTypeSEI))
	}
	return append(nal, escaped...)
}

func appendSEIValue(dst []byte, value int) []byte {
	for value >= 255 {
		dst = append(dst, 0xFF)
		value -= 255
	}
	return append(dst, byte(value)) // #nosec G115 -- the loop leaves 0 <= value < 255 for the non-negative sizes callers pass
}

// FindUserDataSEI scans a length-prefixed access unit for a
// user_data_unregistered message with the given UUID and returns a copy of its
// data bytes. codecNALType selects the NAL type used for SEI in the codec
// family (H.264 type 6, H.265 prefix/suffix SEI 39/40).
func FindUserDataSEI(payload []byte, h265 bool, uuid [16]byte) ([]byte, bool) {
	for offset := 0; offset+4 <= len(payload); {
		nalLen := int(binary.BigEndian.Uint32(payload[offset : offset+4]))
		offset += 4
		if nalLen <= 0 || nalLen > maxSEINALPayloadLength || offset+nalLen > len(payload) {
			return nil, false
		}
		nal := payload[offset : offset+nalLen]
		offset += nalLen
		if !isSEINAL(nal, h265) {
			continue
		}
		headerLen := 1
		if h265 {
			headerLen = 2
		}
		if len(nal) <= headerLen {
			continue
		}
		if data, ok := findUserDataInRBSP(nal[headerLen:], uuid); ok {
			return data, true
		}
	}
	return nil, false
}

// FindUserDataSEIs scans a length-prefixed access unit and returns every
// user_data_unregistered message in order. Malformed or truncated data stops
// the scan and returns the messages collected so far.
func FindUserDataSEIs(payload []byte, h265 bool) []UserDataSEI {
	var out []UserDataSEI
	for offset := 0; offset+4 <= len(payload); {
		nalLen := int(binary.BigEndian.Uint32(payload[offset : offset+4]))
		offset += 4
		if nalLen <= 0 || nalLen > maxSEINALPayloadLength || offset+nalLen > len(payload) {
			return out
		}
		nal := payload[offset : offset+nalLen]
		offset += nalLen
		if !isSEINAL(nal, h265) {
			continue
		}
		headerLen := 1
		if h265 {
			headerLen = 2
		}
		if len(nal) <= headerLen {
			continue
		}
		out = append(out, collectUserDataInRBSP(nal[headerLen:])...)
	}
	return out
}

func isSEINAL(nal []byte, h265 bool) bool {
	if len(nal) == 0 {
		return false
	}
	if h265 {
		if len(nal) < 2 {
			return false
		}
		nalType := (nal[0] >> 1) & 0x3F
		return nalType == h265NALTypePrefixSEI || nalType == h265NALTypeSuffixSEI
	}
	return nal[0]&0x1F == h264NALTypeSEI
}

// findUserDataInRBSP parses escaped SEI RBSP bytes, returning the first
// user_data_unregistered payload whose first 16 bytes match uuid.
func findUserDataInRBSP(escaped []byte, uuid [16]byte) ([]byte, bool) {
	for _, msg := range collectUserDataInRBSP(escaped) {
		if msg.UUID == uuid {
			return msg.Data, true
		}
	}
	return nil, false
}

// collectUserDataInRBSP parses escaped SEI RBSP bytes and returns every
// user_data_unregistered payload in order. Payloads shorter than the 16-byte
// UUID are skipped; malformed data stops the scan.
func collectUserDataInRBSP(escaped []byte) []UserDataSEI {
	rbsp := unescapeRBSP(escaped)
	var out []UserDataSEI
	offset := 0
	for offset < len(rbsp) {
		payloadType, next, ok := readSEIValue(rbsp, offset)
		if !ok {
			return out
		}
		offset = next
		payloadSize, next, ok := readSEIValue(rbsp, offset)
		if !ok {
			return out
		}
		offset = next
		if payloadSize > len(rbsp)-offset {
			return out
		}
		message := rbsp[offset : offset+payloadSize]
		offset += payloadSize
		if payloadType != PayloadTypeUserDataUnregistered || payloadSize < 16 {
			continue
		}
		var uuid [16]byte
		copy(uuid[:], message[:16])
		data := make([]byte, payloadSize-16)
		copy(data, message[16:])
		out = append(out, UserDataSEI{UUID: uuid, Data: data})
	}
	return out
}

func readSEIValue(data []byte, offset int) (int, int, bool) {
	value := 0
	for {
		if offset >= len(data) {
			return 0, 0, false
		}
		b := data[offset]
		offset++
		value += int(b)
		if b != 0xFF {
			if value > maxSEINALPayloadLength {
				return 0, 0, false
			}
			return value, offset, true
		}
		if value > maxSEINALPayloadLength {
			return 0, 0, false
		}
	}
}

// escapeRBSP inserts emulation_prevention_three_byte (0x03) after any two
// consecutive zero bytes when the following byte could be mistaken for a start
// code prefix.
func escapeRBSP(rbsp []byte) []byte {
	out := make([]byte, 0, len(rbsp)+len(rbsp)/8)
	zeros := 0
	for _, b := range rbsp {
		if zeros >= 2 && b <= 0x03 {
			out = append(out, 0x03)
			zeros = 0
		}
		out = append(out, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// unescapeRBSP removes emulation_prevention_three_byte sequences.
func unescapeRBSP(data []byte) []byte {
	out := make([]byte, 0, len(data))
	zeros := 0
	for i := 0; i < len(data); i++ {
		b := data[i]
		if zeros >= 2 && b == 0x03 {
			zeros = 0
			continue
		}
		out = append(out, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}
