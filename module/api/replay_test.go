package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/module/record"
)

func newReplayTestServer(t *testing.T, share config.RecordShareConfig) (*core.Server, *record.Module, string) {
	t.Helper()
	root := t.TempDir()
	cfg := newTestConfig()
	cfg.Record = config.RecordConfig{
		Enabled: true,
		Format:  "mp4",
		Path:    filepath.Join(root, "{stream_key}", "{date}_{time}.mp4"),
		Share:   share,
	}
	server := core.NewServer(cfg)
	module := record.NewModule()
	if err := module.Init(server); err != nil {
		t.Fatal(err)
	}
	server.RegisterModule(module)
	t.Cleanup(func() { _ = module.Close() })
	return server, module, root
}

func writeReplayTestRecording(t *testing.T, root, rel, streamKey, format, content string, state record.RecordingState) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	completed := time.Date(2026, 12, 30, 10, 30, 0, 0, time.UTC)
	meta, err := json.Marshal(record.RecordingInfo{
		ID: rel, StreamKey: streamKey, Format: format, State: state,
		Size: int64(len(content)), StartedAt: completed.Add(-time.Minute), CompletedAt: completed,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full+".liveforge.json", meta, 0o644); err != nil {
		t.Fatal(err)
	}
}

func decodeReplayResponse[T any](t *testing.T, body []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(decodeAPIData(t, body), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHandleReplaysListsCompletedRecordingsWithShareCounts(t *testing.T) {
	server, module, root := newReplayTestServer(t, config.RecordShareConfig{Enabled: true, Secret: "replay-secret"})
	writeReplayTestRecording(t, root, "live/demo/2026-12-30_10-00.mp4", "live/demo", "mp4", "video-bytes", record.RecordingCompleted)
	writeReplayTestRecording(t, root, "live/demo/2026-12-30_11-00.mp4.failed", "live/demo", "mp4", "broken", record.RecordingFailed)
	if _, err := module.ShareReplay(context.Background(), "live/demo/2026-12-30_10-00.mp4", 0, "ops"); err != nil {
		t.Fatal(err)
	}
	h := NewHandlers(server)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/replays", nil)
	w := httptest.NewRecorder()
	h.handleReplays(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	resp := decodeReplayResponse[replayLibraryResponse](t, w.Body.Bytes())
	if len(resp.Items) != 1 {
		t.Fatalf("items=%+v", resp.Items)
	}
	item := resp.Items[0]
	if item.ID != "live/demo/2026-12-30_10-00.mp4" || item.StreamKey != "live/demo" || item.ActiveShares != 1 {
		t.Fatalf("item=%+v", item)
	}
	if !resp.Share.Enabled || resp.Share.DefaultTTLSeconds != 86400 || resp.Share.MaxTTLSeconds != 7*86400 {
		t.Fatalf("share policy=%+v", resp.Share)
	}

	filtered := httptest.NewRequest(http.MethodGet, "/api/v1/replays?q=missing", nil)
	fw := httptest.NewRecorder()
	h.handleReplays(fw, filtered)
	fresp := decodeReplayResponse[replayLibraryResponse](t, fw.Body.Bytes())
	if len(fresp.Items) != 0 {
		t.Fatalf("filtered items=%+v", fresp.Items)
	}

	pageReq := httptest.NewRequest(http.MethodGet, "/api/v1/replays?limit=1&offset=0", nil)
	pw := httptest.NewRecorder()
	h.handleReplays(pw, pageReq)
	var envelope struct {
		Data       replayLibraryResponse `json:"data"`
		Pagination *pagination           `json:"pagination"`
	}
	if err := json.Unmarshal(pw.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Pagination == nil || envelope.Pagination.Total != 1 || envelope.Pagination.HasMore {
		t.Fatalf("pagination=%+v", envelope.Pagination)
	}
}

func TestReplayShareAPIAndPublicRoutes(t *testing.T) {
	server, _, root := newReplayTestServer(t, config.RecordShareConfig{Enabled: true, Secret: "replay-secret", DefaultTTL: time.Hour, MaxTTL: 24 * time.Hour})
	writeReplayTestRecording(t, root, "live/demo/2026-12-30_10-00.mp4", "live/demo", "mp4", "0123456789", record.RecordingCompleted)
	mux := http.NewServeMux()
	RegisterRoutes(mux, server)

	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/replays/shares", strings.NewReader(`{"recording_id":"live/demo/2026-12-30_10-00.mp4"}`))
	createReq = createReq.WithContext(core.WithPrincipal(createReq.Context(), core.Principal{Name: "alice", Role: "operator"}))
	createW := httptest.NewRecorder()
	mux.ServeHTTP(createW, createReq)
	if createW.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", createW.Code, createW.Body.String())
	}
	created := decodeReplayResponse[replayShareResponse](t, createW.Body.Bytes())
	if created.ID == "" || created.Token == "" || created.State != record.ShareActive || created.CreatedBy != "alice" {
		t.Fatalf("created=%+v", created)
	}
	if created.PageURL != "/replay/"+created.Token || created.MediaURL != created.PageURL+"/media" {
		t.Fatalf("urls=%+v", created)
	}
	if got := created.ExpiresAt.Sub(created.CreatedAt); got != time.Hour {
		t.Fatalf("default ttl=%s", got)
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/replays/shares?recording_id=live/demo/2026-12-30_10-00.mp4", nil)
	listW := httptest.NewRecorder()
	mux.ServeHTTP(listW, listReq)
	if listW.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listW.Code, listW.Body.String())
	}
	listed := decodeReplayResponse[replayShareListResponse](t, listW.Body.Bytes())
	if len(listed.Shares) != 1 || listed.Shares[0].ID != created.ID || listed.Shares[0].Token != created.Token {
		t.Fatalf("listed=%+v", listed)
	}
	if !listed.Share.Enabled || listed.Share.MaxTTLSeconds != 86400 {
		t.Fatalf("policy=%+v", listed.Share)
	}

	pageReq := httptest.NewRequest(http.MethodGet, created.PageURL, nil)
	pageW := httptest.NewRecorder()
	mux.ServeHTTP(pageW, pageReq)
	if pageW.Code != http.StatusOK {
		t.Fatalf("page status=%d body=%s", pageW.Code, pageW.Body.String())
	}
	pageBody := pageW.Body.String()
	for _, want := range []string{"live/demo", created.MediaURL, "Download", "Link expires"} {
		if !strings.Contains(pageBody, want) {
			t.Fatalf("page missing %q: %s", want, pageBody)
		}
	}
	if pageW.Header().Get("Cache-Control") != "private, no-store" || pageW.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("page headers=%v", pageW.Header())
	}

	mediaReq := httptest.NewRequest(http.MethodGet, created.MediaURL, nil)
	mediaW := httptest.NewRecorder()
	mux.ServeHTTP(mediaW, mediaReq)
	if mediaW.Code != http.StatusOK || mediaW.Body.String() != "0123456789" {
		t.Fatalf("media status=%d body=%q", mediaW.Code, mediaW.Body.String())
	}
	if mediaW.Header().Get("Content-Type") != "video/mp4" || !strings.HasPrefix(mediaW.Header().Get("Content-Disposition"), "inline") {
		t.Fatalf("media headers=%v", mediaW.Header())
	}
	if mediaW.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("media cache-control=%q", mediaW.Header().Get("Cache-Control"))
	}

	rangeReq := httptest.NewRequest(http.MethodGet, created.MediaURL, nil)
	rangeReq.Header.Set("Range", "bytes=2-5")
	rangeW := httptest.NewRecorder()
	mux.ServeHTTP(rangeW, rangeReq)
	if rangeW.Code != http.StatusPartialContent || rangeW.Body.String() != "2345" {
		t.Fatalf("range status=%d body=%q", rangeW.Code, rangeW.Body.String())
	}

	downloadReq := httptest.NewRequest(http.MethodGet, created.MediaURL+"?download=1", nil)
	downloadW := httptest.NewRecorder()
	mux.ServeHTTP(downloadW, downloadReq)
	if downloadW.Code != http.StatusOK || !strings.HasPrefix(downloadW.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("download status=%d disposition=%q", downloadW.Code, downloadW.Header().Get("Content-Disposition"))
	}

	revokeReq := httptest.NewRequest(http.MethodDelete, "/api/v1/replays/shares/"+created.ID, nil)
	revokeW := httptest.NewRecorder()
	mux.ServeHTTP(revokeW, revokeReq)
	if revokeW.Code != http.StatusOK {
		t.Fatalf("revoke status=%d body=%s", revokeW.Code, revokeW.Body.String())
	}
	revoked := decodeReplayResponse[replayShareResponse](t, revokeW.Body.Bytes())
	if revoked.State != record.ShareRevoked || revoked.RevokedAt == nil {
		t.Fatalf("revoked=%+v", revoked)
	}

	goneReq := httptest.NewRequest(http.MethodGet, created.PageURL, nil)
	goneW := httptest.NewRecorder()
	mux.ServeHTTP(goneW, goneReq)
	if goneW.Code != http.StatusGone || !strings.Contains(goneW.Body.String(), "revoked") {
		t.Fatalf("revoked page status=%d body=%s", goneW.Code, goneW.Body.String())
	}
	goneMedia := httptest.NewRequest(http.MethodGet, created.MediaURL, nil)
	goneMediaW := httptest.NewRecorder()
	mux.ServeHTTP(goneMediaW, goneMedia)
	if goneMediaW.Code != http.StatusGone {
		t.Fatalf("revoked media status=%d", goneMediaW.Code)
	}
}

func TestReplayShareCreateValidation(t *testing.T) {
	server, _, root := newReplayTestServer(t, config.RecordShareConfig{Enabled: true, Secret: "replay-secret", MaxTTL: time.Hour})
	writeReplayTestRecording(t, root, "live/demo/a.mp4", "live/demo", "mp4", "video", record.RecordingCompleted)
	writeReplayTestRecording(t, root, "live/demo/b.mp4.failed", "live/demo", "mp4", "broken", record.RecordingFailed)
	h := NewHandlers(server)
	cases := []struct {
		name string
		body string
		want int
	}{
		{"missing recording", `{"ttl_seconds":60}`, http.StatusBadRequest},
		{"invalid json", `{`, http.StatusBadRequest},
		{"trailing json", `{"recording_id":"live/demo/a.mp4"}{}`, http.StatusBadRequest},
		{"negative ttl", `{"recording_id":"live/demo/a.mp4","ttl_seconds":-1}`, http.StatusBadRequest},
		{"ttl above configured max", `{"recording_id":"live/demo/a.mp4","ttl_seconds":7200}`, http.StatusBadRequest},
		{"ttl above global max", `{"recording_id":"live/demo/a.mp4","ttl_seconds":31536001}`, http.StatusBadRequest},
		{"unknown recording", `{"recording_id":"live/demo/missing.mp4","ttl_seconds":60}`, http.StatusNotFound},
		{"failed recording", `{"recording_id":"live/demo/b.mp4.failed","ttl_seconds":60}`, http.StatusConflict},
		{"internal registry path", `{"recording_id":".liveforge-shares.json","ttl_seconds":60}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/replays/shares", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			h.handleReplayShareCreate(w, req)
			if w.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.want, w.Body.String())
			}
		})
	}

	largeBody := `{"recording_id":"` + strings.Repeat("a", replayShareBodyLimit) + `"}`
	large := httptest.NewRequest(http.MethodPost, "/api/v1/replays/shares", strings.NewReader(largeBody))
	largeW := httptest.NewRecorder()
	h.handleReplayShareCreate(largeW, large)
	if largeW.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("large body status=%d body=%s", largeW.Code, largeW.Body.String())
	}

	disabledServer, _, disabledRoot := newReplayTestServer(t, config.RecordShareConfig{})
	writeReplayTestRecording(t, disabledRoot, "live/demo/a.mp4", "live/demo", "mp4", "video", record.RecordingCompleted)
	disabled := NewHandlers(disabledServer)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/replays/shares", strings.NewReader(`{"recording_id":"live/demo/a.mp4"}`))
	w := httptest.NewRecorder()
	disabled.handleReplayShareCreate(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("disabled status=%d body=%s", w.Code, w.Body.String())
	}
}

type replayShareProviderStub struct {
	recordingProviderStub
	policy  record.ReplaySharePolicy
	shares  []record.ReplayShare
	resolve func(token string) (record.ReplayShare, error)
}

func (m *replayShareProviderStub) ReplaySharePolicy() record.ReplaySharePolicy { return m.policy }
func (m *replayShareProviderStub) ShareReplay(context.Context, string, time.Duration, string) (record.ReplayShare, error) {
	return record.ReplayShare{}, errors.New("not implemented")
}
func (m *replayShareProviderStub) ListReplayShares(context.Context) ([]record.ReplayShare, error) {
	return m.shares, nil
}
func (m *replayShareProviderStub) RevokeReplayShare(_ context.Context, id string) (record.ReplayShare, error) {
	if id != "known" {
		return record.ReplayShare{}, record.ErrShareNotFound
	}
	now := time.Now().UTC()
	return record.ReplayShare{ID: id, RecordingID: "live/cam.mp4", State: record.ShareRevoked, RevokedAt: &now}, nil
}
func (m *replayShareProviderStub) ResolveReplayShare(token string) (record.ReplayShare, error) {
	if m.resolve != nil {
		return m.resolve(token)
	}
	return record.ReplayShare{}, record.ErrShareTokenInvalid
}

func TestReplayPublicErrorMapping(t *testing.T) {
	cases := []struct {
		name     string
		resolve  func(string) (record.ReplayShare, error)
		wantPage int
		wantBody string
	}{
		{"invalid token", func(string) (record.ReplayShare, error) { return record.ReplayShare{}, record.ErrShareTokenInvalid }, http.StatusNotFound, "not found"},
		{"disabled", func(string) (record.ReplayShare, error) { return record.ReplayShare{}, record.ErrShareDisabled }, http.StatusNotFound, "not found"},
		{"expired", func(string) (record.ReplayShare, error) { return record.ReplayShare{}, record.ErrShareExpired }, http.StatusGone, "expired"},
		{"revoked", func(string) (record.ReplayShare, error) { return record.ReplayShare{}, record.ErrShareRevoked }, http.StatusGone, "revoked"},
		{"internal error", func(string) (record.ReplayShare, error) { return record.ReplayShare{}, errors.New("boom") }, http.StatusInternalServerError, "failed to open replay"},
		{"recording missing", func(string) (record.ReplayShare, error) {
			return record.ReplayShare{ID: "s1", RecordingID: "live/missing.mp4", State: record.ShareActive, ExpiresAt: time.Now().Add(time.Hour)}, nil
		}, http.StatusNotFound, "not found"},
		{"recording not ready", func(string) (record.ReplayShare, error) {
			return record.ReplayShare{ID: "s1", RecordingID: "live/cam.mp4", State: record.ShareActive, ExpiresAt: time.Now().Add(time.Hour)}, nil
		}, http.StatusConflict, "not ready"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := core.NewServer(newTestConfig())
			server.RegisterModule(&replayShareProviderStub{
				recordingProviderStub: recordingProviderStub{
					items:   []record.RecordingInfo{{ID: "live/cam.mp4", Format: "mp4", State: record.RecordingActive}},
					content: []byte("media"),
				},
				resolve: tc.resolve,
			})
			h := NewHandlers(server)
			req := httptest.NewRequest(http.MethodGet, "/replay/token", nil)
			req.SetPathValue("token", "token")
			w := httptest.NewRecorder()
			h.handleReplayPage(w, req)
			if w.Code != tc.wantPage || !strings.Contains(w.Body.String(), tc.wantBody) {
				t.Fatalf("page status=%d body=%q", w.Code, w.Body.String())
			}
			mediaReq := httptest.NewRequest(http.MethodGet, "/replay/token/media", nil)
			mediaReq.SetPathValue("token", "token")
			mediaW := httptest.NewRecorder()
			h.handleReplayMedia(mediaW, mediaReq)
			if mediaW.Code != tc.wantPage || !strings.Contains(mediaW.Body.String(), tc.wantBody) {
				t.Fatalf("media status=%d body=%q", mediaW.Code, mediaW.Body.String())
			}
		})
	}
}

func TestReplayShareWithoutRecordModule(t *testing.T) {
	server := core.NewServer(newTestConfig())
	h := NewHandlers(server)
	w := httptest.NewRecorder()
	h.handleReplays(w, httptest.NewRequest(http.MethodGet, "/api/v1/replays", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("replays status=%d", w.Code)
	}
	resp := decodeReplayResponse[replayLibraryResponse](t, w.Body.Bytes())
	if len(resp.Items) != 0 || resp.Share.Enabled {
		t.Fatalf("resp=%+v", resp)
	}
	sw := httptest.NewRecorder()
	h.handleReplayShares(sw, httptest.NewRequest(http.MethodGet, "/api/v1/replays/shares", nil))
	if sw.Code != http.StatusOK {
		t.Fatalf("shares status=%d", sw.Code)
	}
	list := decodeReplayResponse[replayShareListResponse](t, sw.Body.Bytes())
	if len(list.Shares) != 0 {
		t.Fatalf("list=%+v", list)
	}
	createW := httptest.NewRecorder()
	h.handleReplayShareCreate(createW, httptest.NewRequest(http.MethodPost, "/api/v1/replays/shares", strings.NewReader(`{"recording_id":"x"}`)))
	if createW.Code != http.StatusServiceUnavailable {
		t.Fatalf("create status=%d", createW.Code)
	}
	revokeW := httptest.NewRecorder()
	revokeReq := httptest.NewRequest(http.MethodDelete, "/api/v1/replays/shares/abc", nil)
	revokeReq.SetPathValue("id", "abc")
	h.handleReplayShareRevoke(revokeW, revokeReq)
	if revokeW.Code != http.StatusServiceUnavailable {
		t.Fatalf("revoke status=%d", revokeW.Code)
	}
	pageW := httptest.NewRecorder()
	pageReq := httptest.NewRequest(http.MethodGet, "/replay/token", nil)
	pageReq.SetPathValue("token", "token")
	h.handleReplayPage(pageW, pageReq)
	if pageW.Code != http.StatusNotFound {
		t.Fatalf("page status=%d", pageW.Code)
	}
}

func TestReplaySharePermissions(t *testing.T) {
	cases := []struct {
		method, path, want string
	}{
		{http.MethodGet, "/api/v1/replays", "recordings:read"},
		{http.MethodGet, "/api/v1/replays/shares", "recordings:read"},
		{http.MethodPost, "/api/v1/replays/shares", "recordings:share"},
		{http.MethodDelete, "/api/v1/replays/shares/abc", "recordings:share"},
	}
	for _, tc := range cases {
		if got := permissionForRequest(httptest.NewRequest(tc.method, tc.path, nil)); got != tc.want {
			t.Errorf("permissionForRequest(%s %s) = %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
	if !roleAllows("operator", "recordings:share") {
		t.Fatal("operator must be allowed to manage replay shares")
	}
	if roleAllows("viewer", "recordings:share") {
		t.Fatal("viewer must not manage replay shares")
	}
	if !isAuditedOperation("recordings:share") {
		t.Fatal("recordings:share must be audited")
	}
}

func TestReplayPublicRouteSkipsManagementAuth(t *testing.T) {
	cfg := config.Defaults()
	cfg.API.Auth.BearerToken = "admin-token"
	server := core.NewServer(cfg)
	mux := http.NewServeMux()
	RegisterRoutes(mux, server)
	audit := NewAuditStore(8)
	handler := buildSecurityHandler(mux, server, audit)

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/replay/unknown-token", nil))
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "unauthorized") {
		t.Fatalf("public replay status=%d body=%s", w.Code, w.Body.String())
	}

	apiW := httptest.NewRecorder()
	handler.ServeHTTP(apiW, httptest.NewRequest(http.MethodGet, "/api/v1/replays/shares", nil))
	if apiW.Code != http.StatusUnauthorized {
		t.Fatalf("management replay status=%d body=%s", apiW.Code, apiW.Body.String())
	}
}
