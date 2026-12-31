package cmcd

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestParseCombinedString(t *testing.T) {
	data := Parse(`sid="6e23f1ab-0000-4000-8000-000000000001",cid="live/demo",ot=v,br=3200,bl=21300,mtp=25400,sf=h,st=l,v=1,su,bs`)
	if data.SessionID != "6e23f1ab-0000-4000-8000-000000000001" {
		t.Errorf("SessionID = %q", data.SessionID)
	}
	if data.ContentID != "live/demo" {
		t.Errorf("ContentID = %q", data.ContentID)
	}
	if data.ObjectType != "v" || data.StreamingFormat != "h" || data.StreamType != "l" || data.Version != "1" {
		t.Errorf("tokens = %+v", data)
	}
	if !data.HasBuffer || data.BufferMs != 21300 {
		t.Errorf("buffer = %d (has %v)", data.BufferMs, data.HasBuffer)
	}
	if !data.HasThroughput || data.MeasuredThroughputKbps != 25400 {
		t.Errorf("throughput = %d (has %v)", data.MeasuredThroughputKbps, data.HasThroughput)
	}
	if !data.HasBitrate || data.BitrateKbps != 3200 {
		t.Errorf("bitrate = %d (has %v)", data.BitrateKbps, data.HasBitrate)
	}
	if !data.Startup || !data.Starvation {
		t.Errorf("startup = %v starvation = %v, want both true", data.Startup, data.Starvation)
	}
	if data.Empty() {
		t.Error("Empty() = true for a populated value")
	}
}

func TestParseEmptyAndZeroBuffer(t *testing.T) {
	if data := Parse(""); !data.Empty() {
		t.Errorf("Empty() = false for empty input: %+v", data)
	}
	data := Parse(`bl=0`)
	if !data.HasBuffer || data.BufferMs != 0 {
		t.Errorf("bl=0 must be recorded as a present zero buffer: %+v", data)
	}
}

func TestParseIgnoresUnknownAndBadValues(t *testing.T) {
	data := Parse(`zz=1,bl=-5,mtp=abc, sid = " spaced " ,ot=,bs=0`)
	if data.HasBuffer || data.HasThroughput {
		t.Errorf("invalid numbers were accepted: %+v", data)
	}
	if data.SessionID != "spaced" {
		t.Errorf("SessionID = %q, want trimmed value without quotes", data.SessionID)
	}
	if data.Starvation {
		t.Error("bs=0 must not set Starvation")
	}
	if data.Empty() {
		t.Error("expected recognized fields")
	}
}

func TestParseClampsLengthsAndRanges(t *testing.T) {
	long := make([]byte, 300)
	for i := range long {
		long[i] = 'a'
	}
	data := Parse(`sid="` + string(long) + `",bl=99999999999999,mtp=99999999999999`)
	if len(data.SessionID) != maxStringLen {
		t.Errorf("SessionID len = %d, want %d", len(data.SessionID), maxStringLen)
	}
	if data.BufferMs > maxMetric || data.MeasuredThroughputKbps > maxMetric {
		t.Errorf("huge metrics not clamped: %+v", data)
	}
}

func TestParseRequestQuery(t *testing.T) {
	raw := `sid="sess-1",bl=500,bs`
	req := httptest.NewRequest(http.MethodGet, "/live/demo/0.ts?CMCD="+url.QueryEscape(raw), nil)
	data, ok := ParseRequest(req)
	if !ok {
		t.Fatal("ParseRequest = not ok")
	}
	if data.SessionID != "sess-1" || data.BufferMs != 500 || !data.Starvation {
		t.Errorf("data = %+v", data)
	}
	if _, ok := ParseRequest(httptest.NewRequest(http.MethodGet, "/live/demo/0.ts", nil)); ok {
		t.Error("request without CMCD must not report ok")
	}
}

func TestParseRequestHeadersAndMerge(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/live/demo/0.ts", nil)
	req.Header.Set("CMCD-Session", `sid="sess-2",cid="live/demo",sf=h,st=l`)
	req.Header.Set("CMCD-Object", `ot=v,br=1500`)
	req.Header.Set("CMCD-Request", `bl=1200,mtp=3000,su`)
	req.Header.Set("CMCD-Status", `bs`)
	data, ok := ParseRequest(req)
	if !ok {
		t.Fatal("ParseRequest = not ok")
	}
	if data.SessionID != "sess-2" || data.ContentID != "live/demo" || data.ObjectType != "v" || data.BitrateKbps != 1500 {
		t.Errorf("object/session fields = %+v", data)
	}
	if data.BufferMs != 1200 || data.MeasuredThroughputKbps != 3000 || !data.Startup || !data.Starvation {
		t.Errorf("request/status fields = %+v", data)
	}

	// A query CMCD and a CMCD header both present: headers fill in or override.
	req2 := httptest.NewRequest(http.MethodGet, "/live/demo/0.ts?CMCD="+url.QueryEscape(`sid="q",mtp=100`), nil)
	req2.Header.Set("CMCD", `sid="h",bl=200`)
	data, ok = ParseRequest(req2)
	if !ok {
		t.Fatal("ParseRequest = not ok")
	}
	if data.SessionID != "h" {
		t.Errorf("SessionID = %q, want header value to win", data.SessionID)
	}
	if !data.HasThroughput || data.MeasuredThroughputKbps != 100 {
		t.Errorf("throughput from query lost: %+v", data)
	}
	if !data.HasBuffer || data.BufferMs != 200 {
		t.Errorf("buffer from header lost: %+v", data)
	}
}

func TestParseRequestNil(t *testing.T) {
	if _, ok := ParseRequest(nil); ok {
		t.Error("ParseRequest(nil) = ok")
	}
}
