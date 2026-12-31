package api

import (
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/module/record"
)

const (
	replayShareBodyLimit   = 4 << 10
	replayPageTemplateName = "replay"
)

//go:embed replay.html
var replayPageHTML string

var replayPageTemplates = template.Must(template.New(replayPageTemplateName).Parse(replayPageHTML))

type replaySharePolicyResponse struct {
	Enabled           bool  `json:"enabled"`
	DefaultTTLSeconds int64 `json:"default_ttl_seconds"`
	MaxTTLSeconds     int64 `json:"max_ttl_seconds"`
}

func replaySharePolicyView(policy record.ReplaySharePolicy) replaySharePolicyResponse {
	return replaySharePolicyResponse{
		Enabled:           policy.Enabled,
		DefaultTTLSeconds: int64(policy.DefaultTTL / time.Second),
		MaxTTLSeconds:     int64(policy.MaxTTL / time.Second),
	}
}

type replayLibraryItem struct {
	record.RecordingInfo
	ActiveShares int `json:"active_shares"`
}

type replayLibraryResponse struct {
	Items []replayLibraryItem       `json:"items"`
	Share replaySharePolicyResponse `json:"share"`
}

type replayShareResponse struct {
	record.ReplayShare
	PageURL  string `json:"page_url,omitempty"`
	MediaURL string `json:"media_url,omitempty"`
}

type replayShareListResponse struct {
	Shares []replayShareResponse     `json:"shares"`
	Share  replaySharePolicyResponse `json:"share"`
}

type replayShareRequest struct {
	RecordingID string `json:"recording_id"`
	TTLSeconds  int64  `json:"ttl_seconds"`
}

func (h *Handlers) replayShareProvider() (record.ReplayShareProvider, bool) {
	if h.server == nil {
		return nil, false
	}
	provider, ok := h.server.ModuleByName("record").(record.ReplayShareProvider)
	return provider, ok
}

func replayShareView(share record.ReplayShare) replayShareResponse {
	response := replayShareResponse{ReplayShare: share}
	if share.Token != "" {
		pageURL := "/replay/" + share.Token
		response.PageURL = pageURL
		response.MediaURL = pageURL + "/media"
	}
	return response
}

func (h *Handlers) handleReplays(w http.ResponseWriter, r *http.Request) {
	page, err := readPagination(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	response := replayLibraryResponse{Items: []replayLibraryItem{}, Share: replaySharePolicyView(record.ReplaySharePolicy{})}
	shareProvider, hasShares := h.replayShareProvider()
	if hasShares {
		response.Share = replaySharePolicyView(shareProvider.ReplaySharePolicy())
	}
	provider, ok := h.recordingProvider()
	if !ok {
		writePageJSON(w, response, page)
		return
	}
	items, err := provider.ListRecordings(r.Context())
	if err != nil {
		writeRecordingError(w, err)
		return
	}
	activeShares := make(map[string]int)
	if hasShares {
		shares, listErr := shareProvider.ListReplayShares(r.Context())
		if listErr != nil {
			writeReplayShareError(w, listErr)
			return
		}
		for _, share := range shares {
			if share.State == record.ShareActive {
				activeShares[share.RecordingID]++
			}
		}
	}
	query := r.URL.Query().Get("q")
	library := make([]replayLibraryItem, 0, len(items))
	for _, item := range items {
		if item.State != record.RecordingCompleted {
			continue
		}
		if query != "" && !strings.Contains(item.ID, query) && !strings.Contains(item.StreamKey, query) {
			continue
		}
		library = append(library, replayLibraryItem{RecordingInfo: item, ActiveShares: activeShares[item.ID]})
	}
	response.Items = pageItems(library, page)
	writePageJSON(w, response, page)
}

func (h *Handlers) handleReplayShares(w http.ResponseWriter, r *http.Request) {
	page, err := readPagination(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	response := replayShareListResponse{Shares: []replayShareResponse{}, Share: replaySharePolicyView(record.ReplaySharePolicy{})}
	provider, ok := h.replayShareProvider()
	if !ok {
		writePageJSON(w, response, page)
		return
	}
	response.Share = replaySharePolicyView(provider.ReplaySharePolicy())
	shares, err := provider.ListReplayShares(r.Context())
	if err != nil {
		writeReplayShareError(w, err)
		return
	}
	recordingID := strings.TrimSpace(r.URL.Query().Get("recording_id"))
	views := make([]replayShareResponse, 0, len(shares))
	for _, share := range shares {
		if recordingID != "" && share.RecordingID != recordingID {
			continue
		}
		views = append(views, replayShareView(share))
	}
	response.Shares = pageItems(views, page)
	writePageJSON(w, response, page)
}

func decodeReplayShareRequest(body io.Reader) (replayShareRequest, error) {
	var req replayShareRequest
	dec := json.NewDecoder(body)
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return req, err
		}
		return req, errors.New("invalid JSON body")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return req, errors.New("invalid JSON body")
	}
	return req, nil
}

func (h *Handlers) handleReplayShareCreate(w http.ResponseWriter, r *http.Request) {
	provider, ok := h.replayShareProvider()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "recording module unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, replayShareBodyLimit)
	req, err := decodeReplayShareRequest(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	recordingID := strings.TrimSpace(req.RecordingID)
	if recordingID == "" {
		writeError(w, http.StatusBadRequest, "missing recording_id")
		return
	}
	if req.TTLSeconds < 0 || req.TTLSeconds > int64(config.MaxRecordShareTTL/time.Second) {
		writeError(w, http.StatusBadRequest, record.ErrInvalidShareTTL.Error())
		return
	}
	createdBy := ""
	if principal, ok := core.PrincipalFrom(r.Context()); ok {
		createdBy = principal.Name
	}
	share, err := provider.ShareReplay(r.Context(), recordingID, time.Duration(req.TTLSeconds)*time.Second, createdBy)
	if err != nil {
		writeReplayShareError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, replayShareView(share))
}

func (h *Handlers) handleReplayShareRevoke(w http.ResponseWriter, r *http.Request) {
	provider, ok := h.replayShareProvider()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "recording module unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing share id")
		return
	}
	share, err := provider.RevokeReplayShare(r.Context(), id)
	if err != nil {
		writeReplayShareError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, replayShareView(share))
}

func replayShareHTTPStatus(err error) int {
	switch {
	case errors.Is(err, record.ErrInvalidRecordingID), errors.Is(err, record.ErrInvalidShareTTL):
		return http.StatusBadRequest
	case errors.Is(err, record.ErrShareDisabled), errors.Is(err, record.ErrRecordingNotReady):
		return http.StatusConflict
	case errors.Is(err, record.ErrShareNotFound), errors.Is(err, record.ErrRecordingNotFound):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}

func writeReplayShareError(w http.ResponseWriter, err error) {
	writeError(w, replayShareHTTPStatus(err), err.Error())
}

type replayPageData struct {
	Title       string
	RecordingID string
	Format      string
	ExpiresAt   string
	MediaURL    string
	DownloadURL string
	PlayerType  string
}

func replayPageTitle(info record.RecordingInfo) string {
	if streamKey := strings.TrimSpace(info.StreamKey); streamKey != "" {
		return streamKey
	}
	return path.Base(info.ID)
}

func replayFormatLabel(info record.RecordingInfo) string {
	if format := strings.TrimSpace(info.Format); format != "" {
		return strings.ToUpper(format)
	}
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(info.ID)), ".")
	if ext == "" {
		return "VIDEO"
	}
	return strings.ToUpper(ext)
}

func replayPlayerType(info record.RecordingInfo) string {
	switch recordingMediaType(info) {
	case "video/x-flv":
		return "flv"
	case "video/mp2t", "application/vnd.apple.mpegurl":
		return "mpegts"
	default:
		return ""
	}
}

func replayPublicHTTPStatus(err error) int {
	switch {
	case errors.Is(err, record.ErrShareExpired), errors.Is(err, record.ErrShareRevoked):
		return http.StatusGone
	case errors.Is(err, record.ErrRecordingNotReady):
		return http.StatusConflict
	case errors.Is(err, record.ErrShareDisabled), errors.Is(err, record.ErrShareTokenInvalid),
		errors.Is(err, record.ErrShareNotFound), errors.Is(err, record.ErrRecordingNotFound),
		errors.Is(err, record.ErrInvalidRecordingID):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}

func replayPublicErrorMessage(err error) string {
	switch {
	case errors.Is(err, record.ErrShareExpired):
		return "replay link has expired"
	case errors.Is(err, record.ErrShareRevoked):
		return "replay link has been revoked"
	case errors.Is(err, record.ErrRecordingNotReady):
		return "replay is not ready"
	case errors.Is(err, record.ErrShareDisabled), errors.Is(err, record.ErrShareTokenInvalid),
		errors.Is(err, record.ErrShareNotFound), errors.Is(err, record.ErrRecordingNotFound),
		errors.Is(err, record.ErrInvalidRecordingID):
		return "replay link not found"
	default:
		return "failed to open replay"
	}
}

// resolvePublicReplayShare validates the public token and writes the error
// response itself when the link cannot be used.
func (h *Handlers) resolvePublicReplayShare(w http.ResponseWriter, token string) (record.ReplayShare, bool) {
	provider, ok := h.replayShareProvider()
	if !ok {
		http.Error(w, "replay link not found", http.StatusNotFound)
		return record.ReplayShare{}, false
	}
	share, err := provider.ResolveReplayShare(token)
	if err != nil {
		http.Error(w, replayPublicErrorMessage(err), replayPublicHTTPStatus(err))
		return record.ReplayShare{}, false
	}
	return share, true
}

func (h *Handlers) handleReplayPage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	share, ok := h.resolvePublicReplayShare(w, token)
	if !ok {
		return
	}
	provider, ok := h.recordingProvider()
	if !ok {
		http.Error(w, "replay link not found", http.StatusNotFound)
		return
	}
	info, err := provider.Recording(r.Context(), share.RecordingID)
	if err != nil {
		http.Error(w, replayPublicErrorMessage(err), replayPublicHTTPStatus(err))
		return
	}
	if info.State != record.RecordingCompleted {
		http.Error(w, replayPublicErrorMessage(record.ErrRecordingNotReady), http.StatusConflict)
		return
	}
	mediaURL := "/replay/" + token + "/media"
	data := replayPageData{
		Title:       replayPageTitle(info),
		RecordingID: info.ID,
		Format:      replayFormatLabel(info),
		ExpiresAt:   share.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC"),
		MediaURL:    mediaURL,
		DownloadURL: mediaURL + "?download=1",
		PlayerType:  replayPlayerType(info),
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	if err := replayPageTemplates.Execute(w, data); err != nil {
		http.Error(w, "failed to render replay page", http.StatusInternalServerError)
	}
}

func (h *Handlers) handleReplayMedia(w http.ResponseWriter, r *http.Request) {
	release, ok := h.acquireRecordingMediaConnection(w)
	if !ok {
		return
	}
	defer release()

	token := r.PathValue("token")
	share, ok := h.resolvePublicReplayShare(w, token)
	if !ok {
		return
	}
	provider, ok := h.recordingProvider()
	if !ok {
		http.Error(w, "replay link not found", http.StatusNotFound)
		return
	}
	reader, info, err := provider.OpenRecording(r.Context(), share.RecordingID)
	if err != nil {
		http.Error(w, replayPublicErrorMessage(err), replayPublicHTTPStatus(err))
		return
	}
	defer reader.Close()
	if info.State != record.RecordingCompleted {
		http.Error(w, replayPublicErrorMessage(record.ErrRecordingNotReady), http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", recordingMediaType(info))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	dispositionType := "inline"
	if value := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("download"))); value == "1" || value == "true" {
		dispositionType = "attachment"
	}
	if disposition := mime.FormatMediaType(dispositionType, map[string]string{"filename": path.Base(info.ID)}); disposition != "" {
		w.Header().Set("Content-Disposition", disposition)
	}
	modified := info.CompletedAt
	if modified.IsZero() {
		modified = info.StartedAt
	}
	setRecordingMediaWriteDeadline(w)
	http.ServeContent(withRecordingMediaDeadline(w), r, path.Base(info.ID), modified, reader)
}
