// Package cmcd parses Common Media Client Data (CTA-5004) key/value pairs
// carried in the CMCD query parameter or the CMCD-* request headers. Only the
// fields LiveForge uses for viewing quality aggregation are retained; unknown
// keys and malformed values are ignored.
package cmcd

import (
	"net/http"
	"strconv"
	"strings"
)

const (
	// maxStringLen bounds string keys such as sid and cid.
	maxStringLen = 128
	// maxMetric bounds numeric keys (buffer length in ms, throughput and
	// bitrate in kbps). Values above it are clamped.
	maxMetric = 100000000
)

// Data is the subset of CMCD fields LiveForge accepts.
type Data struct {
	SessionID              string // sid
	ContentID              string // cid
	ObjectType             string // ot
	StreamingFormat        string // sf
	StreamType             string // st
	Version                string // v
	BufferMs               int64  // bl
	HasBuffer              bool
	MeasuredThroughputKbps int64 // mtp
	HasThroughput          bool
	BitrateKbps            int64 // br
	HasBitrate             bool
	Startup                bool // su
	Starvation             bool // bs
}

// Empty reports whether no recognized CMCD field was present.
func (d Data) Empty() bool {
	return d.SessionID == "" && d.ContentID == "" && d.ObjectType == "" &&
		d.StreamingFormat == "" && d.StreamType == "" && d.Version == "" &&
		!d.HasBuffer && !d.HasThroughput && !d.HasBitrate && !d.Startup && !d.Starvation
}

// Parse decodes one comma-separated CMCD string, either a query parameter
// value or one of the CMCD headers. String values may be double-quoted and
// boolean keys (su, bs) are true when present without a value.
func Parse(raw string) Data {
	var data Data
	for _, field := range strings.Split(raw, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		key, value, hasValue := strings.Cut(field, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		value = strings.TrimSpace(value)
		switch key {
		case "sid":
			data.SessionID = clipString(value)
		case "cid":
			data.ContentID = clipString(value)
		case "ot":
			data.ObjectType = clipString(value)
		case "sf":
			data.StreamingFormat = clipString(value)
		case "st":
			data.StreamType = clipString(value)
		case "v":
			data.Version = clipString(value)
		case "bl":
			if n, ok := parseMetric(value, hasValue); ok {
				data.BufferMs, data.HasBuffer = n, true
			}
		case "mtp":
			if n, ok := parseMetric(value, hasValue); ok {
				data.MeasuredThroughputKbps, data.HasThroughput = n, true
			}
		case "br":
			if n, ok := parseMetric(value, hasValue); ok {
				data.BitrateKbps, data.HasBitrate = n, true
			}
		case "su":
			data.Startup = parseBool(value, hasValue)
		case "bs":
			data.Starvation = parseBool(value, hasValue)
		}
	}
	return data
}

func clipString(value string) string {
	if len(value) > maxStringLen {
		return value[:maxStringLen]
	}
	return value
}

func parseMetric(value string, hasValue bool) (int64, bool) {
	if !hasValue {
		return 0, false
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	if n > maxMetric {
		n = maxMetric
	}
	return n, true
}

// parseBool treats a key without a value as true; explicit values accept 1 and
// true.
func parseBool(value string, hasValue bool) bool {
	if !hasValue {
		return true
	}
	return value == "1" || strings.EqualFold(value, "true")
}

// ParseRequest extracts CMCD data from a request. The CMCD query parameter is
// read first, followed by the combined CMCD header and the typed CMCD-Object,
// CMCD-Request, CMCD-Session, and CMCD-Status headers; later values override
// earlier ones field by field.
func ParseRequest(r *http.Request) (Data, bool) {
	if r == nil {
		return Data{}, false
	}
	var data Data
	present := false
	for _, raw := range r.URL.Query()["CMCD"] {
		data = merge(data, Parse(raw))
		present = true
	}
	for _, name := range []string{"CMCD", "CMCD-Object", "CMCD-Request", "CMCD-Session", "CMCD-Status"} {
		for _, raw := range r.Header.Values(name) {
			data = merge(data, Parse(raw))
			present = true
		}
	}
	if !present || data.Empty() {
		return Data{}, false
	}
	return data, true
}

func merge(base, next Data) Data {
	if next.SessionID != "" {
		base.SessionID = next.SessionID
	}
	if next.ContentID != "" {
		base.ContentID = next.ContentID
	}
	if next.ObjectType != "" {
		base.ObjectType = next.ObjectType
	}
	if next.StreamingFormat != "" {
		base.StreamingFormat = next.StreamingFormat
	}
	if next.StreamType != "" {
		base.StreamType = next.StreamType
	}
	if next.Version != "" {
		base.Version = next.Version
	}
	if next.HasBuffer {
		base.BufferMs, base.HasBuffer = next.BufferMs, true
	}
	if next.HasThroughput {
		base.MeasuredThroughputKbps, base.HasThroughput = next.MeasuredThroughputKbps, true
	}
	if next.HasBitrate {
		base.BitrateKbps, base.HasBitrate = next.BitrateKbps, true
	}
	base.Startup = base.Startup || next.Startup
	base.Starvation = base.Starvation || next.Starvation
	return base
}
