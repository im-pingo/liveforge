package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

func TestHandleQoEReportAndSummary(t *testing.T) {
	h, _ := newTestHandlers(t)

	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/qoe", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.handleQoEReport(w, req)
		return w
	}

	w := post(`{"stream_key":"live/a","session_id":"s1","protocol":"hls","event":"start"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"accepted":true`) {
		t.Fatalf("body = %s", w.Body.String())
	}
	if w := post(`{"stream_key":"live/a","session_id":"s1","event":"bogus"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid event status = %d, want 400", w.Code)
	}
	if w := post(`{"stream_key":`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid json status = %d, want 400", w.Code)
	}
	oversized := `{"stream_key":"live/a","session_id":"s1","event":"error","error":"` + strings.Repeat("a", qoeBodyLimit+64) + `"}`
	if w := post(oversized); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want 413", w.Code)
	}

	if w := post(`{"stream_key":"live/b","session_id":"s2","protocol":"webrtc","event":"start"}`); w.Code != http.StatusOK {
		t.Fatalf("live/b status = %d", w.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/qoe/summary?stream_key=live/a", nil)
	w = httptest.NewRecorder()
	h.handleQoESummary(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("summary status = %d", w.Code)
	}
	var summary core.QoESummary
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &summary); err != nil {
		t.Fatal(err)
	}
	if len(summary.Streams) != 1 || summary.Streams[0].StreamKey != "live/a" {
		t.Fatalf("filtered summary = %+v", summary.Streams)
	}
	if summary.Streams[0].Tenant != core.DefaultTenantName {
		t.Fatalf("tenant = %q, want %q", summary.Streams[0].Tenant, core.DefaultTenantName)
	}
	if summary.From != nil || summary.To != nil {
		t.Fatalf("lifetime summary must not include a range: %v %v", summary.From, summary.To)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/qoe/summary", nil)
	w = httptest.NewRecorder()
	h.handleQoESummary(w, req)
	if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &summary); err != nil {
		t.Fatal(err)
	}
	if len(summary.Streams) != 2 {
		t.Fatalf("unfiltered summary streams = %d, want 2", len(summary.Streams))
	}
}

func getQoESummary(t *testing.T, h *Handlers, query string) (*httptest.ResponseRecorder, core.QoESummary) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/qoe/summary?"+query, nil)
	w := httptest.NewRecorder()
	h.handleQoESummary(w, req)
	var summary core.QoESummary
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(decodeAPIData(t, w.Body.Bytes()), &summary); err != nil {
			t.Fatal(err)
		}
	}
	return w, summary
}

func TestHandleQoESummaryTimeRange(t *testing.T) {
	h, s := newTestHandlers(t)
	t0 := time.Unix(1700000040, 0).UTC()
	record := func(beacon core.QoEBeacon, at time.Time) {
		t.Helper()
		if err := s.QoE().Record(beacon, at); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	record(core.QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "start"}, t0)
	record(core.QoEBeacon{StreamKey: "live/a", SessionID: "s1", Protocol: "hls", Event: "first_frame", StartupMs: 300}, t0.Add(10*time.Second))
	record(core.QoEBeacon{StreamKey: "live/a", SessionID: "s2", Protocol: "webrtc", Event: "start"}, t0.Add(2*time.Minute))

	q := url.Values{}
	q.Set("from", t0.Format(time.RFC3339))
	q.Set("to", t0.Add(time.Minute).Format(time.RFC3339))
	w, summary := getQoESummary(t, h, q.Encode())
	if w.Code != http.StatusOK {
		t.Fatalf("range status = %d: %s", w.Code, w.Body.String())
	}
	if summary.From == nil || !summary.From.Equal(t0) || summary.To == nil || !summary.To.Equal(t0.Add(time.Minute)) {
		t.Fatalf("range bounds = %v %v", summary.From, summary.To)
	}
	if summary.TotalReports != 2 || len(summary.Streams) != 1 || summary.Streams[0].Sessions != 1 {
		t.Fatalf("range summary = %+v", summary)
	}
	if summary.Streams[0].StartupMsAvg != 300 {
		t.Fatalf("startup = %v, want 300", summary.Streams[0].StartupMsAvg)
	}

	// A window ending now includes reports just recorded through the API.
	now := time.Now()
	record(core.QoEBeacon{StreamKey: "live/c", SessionID: "s3", Protocol: "hls", Event: "start"}, now)
	w, summary = getQoESummary(t, h, "window=5m")
	if w.Code != http.StatusOK {
		t.Fatalf("window status = %d: %s", w.Code, w.Body.String())
	}
	if summary.From == nil || summary.To == nil {
		t.Fatal("window summary must report its bounds")
	}
	if got := summary.To.Sub(*summary.From); got != 5*time.Minute {
		t.Fatalf("window span = %v, want 5m", got)
	}
	if len(summary.Streams) != 1 || summary.Streams[0].StreamKey != "live/c" {
		t.Fatalf("window streams = %+v", summary.Streams)
	}

	// from without to defaults to now.
	w, summary = getQoESummary(t, h, "from="+url.QueryEscape(now.Add(-time.Minute).Format(time.RFC3339)))
	if w.Code != http.StatusOK {
		t.Fatalf("from-only status = %d: %s", w.Code, w.Body.String())
	}
	if summary.To == nil || time.Since(*summary.To) > time.Minute {
		t.Fatalf("from-only to = %v, want ~now", summary.To)
	}
	if len(summary.Streams) != 1 || summary.Streams[0].StreamKey != "live/c" {
		t.Fatalf("from-only streams = %+v", summary.Streams)
	}

	// The maximum window is accepted.
	if w, _ := getQoESummary(t, h, "window=6h"); w.Code != http.StatusOK {
		t.Fatalf("window=6h status = %d", w.Code)
	}
}

func TestHandleQoESummaryRejectsBadTimeParams(t *testing.T) {
	h, _ := newTestHandlers(t)
	t0 := time.Unix(1700000040, 0).UTC()
	from := url.QueryEscape(t0.Format(time.RFC3339))
	to := url.QueryEscape(t0.Add(time.Minute).Format(time.RFC3339))
	cases := []struct {
		query string
		want  string
	}{
		{"window=abc", "window must be a positive duration"},
		{"window=0s", "window must be a positive duration"},
		{"window=-5m", "window must be a positive duration"},
		{"window=6h1m", "window must not exceed"},
		{"window=5m&from=" + from, "window cannot be combined"},
		{"window=5m&to=" + to, "window cannot be combined"},
		{"to=" + to, "to requires from"},
		{"from=yesterday", "from must be an RFC3339 timestamp"},
		{"from=" + from + "&to=yesterday", "to must be an RFC3339 timestamp"},
		{"from=" + to + "&to=" + from, "to must not be before from"},
		{"from=" + from + "&to=" + url.QueryEscape(t0.Add(7*time.Hour).Format(time.RFC3339)), "time range must not exceed"},
	}
	for _, tc := range cases {
		w, _ := getQoESummary(t, h, tc.query)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%q status = %d, want 400", tc.query, w.Code)
			continue
		}
		if !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%q body = %s, want %q", tc.query, w.Body.String(), tc.want)
		}
	}
}

type quotaTenantStub struct{ tenant string }

func (q *quotaTenantStub) Name() string                   { return "quota" }
func (q *quotaTenantStub) Init(*core.Server) error        { return nil }
func (q *quotaTenantStub) Hooks() []core.HookRegistration { return nil }
func (q *quotaTenantStub) Close() error                   { return nil }
func (q *quotaTenantStub) TenantForStream(key string) string {
	if strings.HasPrefix(key, "live/acme/") {
		return q.tenant
	}
	return ""
}

func TestHandleQoESummaryTenantFilter(t *testing.T) {
	h, s := newTestHandlers(t)
	s.RegisterModule(&quotaTenantStub{tenant: "acme"})
	for _, key := range []string{"live/acme/a", "live/b"} {
		if err := s.QoE().Record(core.QoEBeacon{StreamKey: key, SessionID: "s-" + key, Protocol: "hls", Event: "start"}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	w, summary := getQoESummary(t, h, "")
	if w.Code != http.StatusOK || len(summary.Streams) != 2 {
		t.Fatalf("summary = %d %+v", w.Code, summary)
	}
	tenants := map[string]string{}
	for _, item := range summary.Streams {
		tenants[item.StreamKey] = item.Tenant
	}
	if tenants["live/acme/a"] != "acme" || tenants["live/b"] != core.DefaultTenantName {
		t.Fatalf("tenants = %+v", tenants)
	}

	_, summary = getQoESummary(t, h, "tenant=acme")
	if len(summary.Streams) != 1 || summary.Streams[0].StreamKey != "live/acme/a" {
		t.Fatalf("tenant=acme streams = %+v", summary.Streams)
	}
	_, summary = getQoESummary(t, h, "tenant="+core.DefaultTenantName)
	if len(summary.Streams) != 1 || summary.Streams[0].StreamKey != "live/b" {
		t.Fatalf("tenant=default streams = %+v", summary.Streams)
	}
	w, summary = getQoESummary(t, h, "tenant=missing")
	if w.Code != http.StatusOK || len(summary.Streams) != 0 {
		t.Fatalf("tenant=missing = %d %+v", w.Code, summary)
	}
	if !strings.Contains(w.Body.String(), `"streams":[]`) {
		t.Fatalf("empty filtered streams must serialize as []: %s", w.Body.String())
	}
}

func TestQoEPublicBeaconPassesSecurityHandler(t *testing.T) {
	cfg := config.Defaults()
	cfg.API.Auth.Tokens = []config.APIAuthToken{{Name: "viewer", Token: "view-token", Role: "viewer"}}
	server := core.NewServer(cfg)
	audit := NewAuditStore(16)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	handler := buildSecurityHandler(next, server, audit)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/qoe", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("public qoe beacon status = %d, want 204", w.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/qoe/summary", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("qoe summary without auth status = %d, want 401", w.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/qoe/summary", nil)
	req.Header.Set("Authorization", "Bearer view-token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("qoe summary with viewer status = %d, want 204", w.Code)
	}
}
