package rtmp

import (
	"encoding/binary"
	"fmt"
	"math"
	"sort"
)

// AMF0 type markers.
const (
	amf0Number      byte = 0x00
	amf0Boolean     byte = 0x01
	amf0String      byte = 0x02
	amf0Object      byte = 0x03
	amf0Null        byte = 0x05
	amf0ECMAArray   byte = 0x08
	amf0ObjectEnd   byte = 0x09
	amf0StrictArray byte = 0x0A
)

// amf0MaxDepth bounds nesting of objects and arrays in a decoded value.
// Real commands nest a handful of levels; deeper input is hostile.
const amf0MaxDepth = 32

// amf0CommandMaxBytes bounds a single AMF0 command message. Commands never
// need megabyte payloads, and chunk-level framing allows up to 16 MiB.
const amf0CommandMaxBytes = 64 << 10

// AMF0Encode encodes Go values to AMF0 bytes.
func AMF0Encode(vals ...any) ([]byte, error) {
	var buf []byte
	for _, v := range vals {
		encoded, err := amf0EncodeValue(v)
		if err != nil {
			return nil, err
		}
		buf = append(buf, encoded...)
	}
	return buf, nil
}

// AMF0Decode decodes AMF0 bytes to Go values.
func AMF0Decode(data []byte) ([]any, error) {
	var vals []any
	offset := 0
	for offset < len(data) {
		val, n, err := amf0DecodeValue(data[offset:], 0)
		if err != nil {
			return nil, err
		}
		vals = append(vals, val)
		offset += n
	}
	return vals, nil
}

func amf0EncodeValue(v any) ([]byte, error) {
	switch val := v.(type) {
	case string:
		return amf0EncodeString(val), nil
	case float64:
		return amf0EncodeNumber(val), nil
	case bool:
		return amf0EncodeBool(val), nil
	case nil:
		return []byte{amf0Null}, nil
	case map[string]any:
		return amf0EncodeObject(val)
	case []any:
		return amf0EncodeStrictArray(val)
	default:
		return nil, fmt.Errorf("unsupported AMF0 type: %T", v)
	}
}

func amf0EncodeString(s string) []byte {
	buf := make([]byte, 1+2+len(s))
	buf[0] = amf0String
	binary.BigEndian.PutUint16(buf[1:3], uint16(len(s)))
	copy(buf[3:], s)
	return buf
}

func amf0EncodeNumber(n float64) []byte {
	buf := make([]byte, 9)
	buf[0] = amf0Number
	binary.BigEndian.PutUint64(buf[1:], math.Float64bits(n))
	return buf
}

func amf0EncodeBool(b bool) []byte {
	buf := []byte{amf0Boolean, 0}
	if b {
		buf[1] = 1
	}
	return buf
}

func amf0EncodeObject(obj map[string]any) ([]byte, error) {
	var buf []byte
	buf = append(buf, amf0Object)

	// Sort keys for deterministic output
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		// Property name (without type marker)
		buf = append(buf, byte(len(k)>>8), byte(len(k)))
		buf = append(buf, k...)
		// Property value
		encoded, err := amf0EncodeValue(obj[k])
		if err != nil {
			return nil, fmt.Errorf("AMF0 object property %q: %w", k, err)
		}
		buf = append(buf, encoded...)
	}

	// Object end marker: 0x00 0x00 0x09
	buf = append(buf, 0x00, 0x00, amf0ObjectEnd)
	return buf, nil
}

func amf0EncodeStrictArray(values []any) ([]byte, error) {
	if len(values) > math.MaxInt32 {
		return nil, fmt.Errorf("AMF0 strict array: too many elements: %d", len(values))
	}
	buf := make([]byte, 0, 5)
	buf = append(buf, amf0StrictArray, 0, 0, 0, 0)
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(values))) //nolint:gosec // len is bounded to MaxInt32 above.
	for i, value := range values {
		encoded, err := amf0EncodeValue(value)
		if err != nil {
			return nil, fmt.Errorf("AMF0 strict array element %d: %w", i, err)
		}
		buf = append(buf, encoded...)
	}
	return buf, nil
}

func amf0DecodeValue(data []byte, depth int) (any, int, error) {
	if depth > amf0MaxDepth {
		return nil, 0, fmt.Errorf("AMF0: nesting exceeds %d levels", amf0MaxDepth)
	}
	if len(data) < 1 {
		return nil, 0, fmt.Errorf("AMF0: empty data")
	}

	switch data[0] {
	case amf0Number:
		if len(data) < 9 {
			return nil, 0, fmt.Errorf("AMF0 number: need 9 bytes, got %d", len(data))
		}
		bits := binary.BigEndian.Uint64(data[1:9])
		return math.Float64frombits(bits), 9, nil

	case amf0Boolean:
		if len(data) < 2 {
			return nil, 0, fmt.Errorf("AMF0 boolean: need 2 bytes")
		}
		return data[1] != 0, 2, nil

	case amf0String:
		if len(data) < 3 {
			return nil, 0, fmt.Errorf("AMF0 string: need at least 3 bytes")
		}
		slen := int(binary.BigEndian.Uint16(data[1:3]))
		if len(data) < 3+slen {
			return nil, 0, fmt.Errorf("AMF0 string: need %d bytes, got %d", 3+slen, len(data))
		}
		return string(data[3 : 3+slen]), 3 + slen, nil

	case amf0Null:
		return nil, 1, nil

	case amf0Object:
		return amf0DecodeObject(data[1:], depth)

	case amf0ECMAArray:
		return amf0DecodeECMAArray(data[1:], depth)

	case amf0StrictArray:
		return amf0DecodeStrictArray(data[1:], depth)

	default:
		return nil, 0, fmt.Errorf("AMF0: unsupported type marker 0x%02x", data[0])
	}
}

func amf0DecodeObject(data []byte, depth int) (map[string]any, int, error) {
	obj, n, err := amf0DecodeObjectProperties(data, "object", depth+1)
	if err != nil {
		return nil, 0, err
	}
	return obj, n + 1, nil // +1 for the initial amf0Object marker
}

func amf0DecodeECMAArray(data []byte, depth int) (map[string]any, int, error) {
	if len(data) < 4 {
		return nil, 0, fmt.Errorf("AMF0 ECMA array: need 4-byte count, got %d", len(data))
	}

	// The associative count is advisory; the object-end marker is the
	// authoritative boundary for an ECMA array.
	obj, n, err := amf0DecodeObjectProperties(data[4:], "ECMA array", depth+1)
	if err != nil {
		return nil, 0, err
	}
	return obj, n + 5, nil // marker and associative count
}

func amf0DecodeStrictArray(data []byte, depth int) ([]any, int, error) {
	if len(data) < 4 {
		return nil, 0, fmt.Errorf("AMF0 strict array: need 4-byte count, got %d", len(data))
	}

	count := binary.BigEndian.Uint32(data[:4])
	remaining := len(data) - 4
	if remaining > math.MaxInt32 || int64(count) > int64(remaining) {
		return nil, 0, fmt.Errorf("AMF0 strict array: count %d exceeds available data", count)
	}

	values := make([]any, int(count))
	offset := 4
	for i := range values {
		if offset < 4 || offset >= len(data) {
			return nil, 0, fmt.Errorf("AMF0 strict array element %d: unexpected end", i)
		}
		value, n, err := amf0DecodeValue(data[offset:], depth+1) //nolint:gosec // offset is bounds-checked above.
		if err != nil {
			return nil, 0, fmt.Errorf("AMF0 strict array element %d: %w", i, err)
		}
		if n <= 0 || n > len(data)-offset {
			return nil, 0, fmt.Errorf("AMF0 strict array element %d: invalid length %d", i, n)
		}
		values[i] = value
		offset += n
	}
	return values, offset + 1, nil // +1 for the initial strict-array marker
}

func amf0DecodeObjectProperties(data []byte, kind string, depth int) (map[string]any, int, error) {
	obj := make(map[string]any)
	offset := 0

	for {
		if offset+3 > len(data) {
			return nil, 0, fmt.Errorf("AMF0 %s: unexpected end", kind)
		}

		// Check for object end marker
		if data[offset] == 0x00 && data[offset+1] == 0x00 && data[offset+2] == amf0ObjectEnd {
			return obj, offset + 3, nil
		}

		// Property name
		nameLen := int(binary.BigEndian.Uint16(data[offset : offset+2]))
		offset += 2
		if offset+nameLen > len(data) {
			return nil, 0, fmt.Errorf("AMF0 %s: property name overflow", kind)
		}
		name := string(data[offset : offset+nameLen])
		offset += nameLen

		// Property value
		val, n, err := amf0DecodeValue(data[offset:], depth) //nolint:gosec // offset+nameLen was bounds-checked against len(data) above.
		if err != nil {
			return nil, 0, fmt.Errorf("AMF0 %s property %q: %w", kind, name, err)
		}
		obj[name] = val
		offset += n
	}
}
