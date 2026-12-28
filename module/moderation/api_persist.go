package moderation

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// writeModerationError maps review and persistence errors to HTTP responses.
// A storage failure is reported as 503 so the operator knows the change was
// not durable.
func writeModerationError(w http.ResponseWriter, err error) {
	if errors.Is(err, errHitPersist) {
		http.Error(w, errHitPersist.Error(), http.StatusServiceUnavailable)
		return
	}
	http.Error(w, err.Error(), moderationHTTPStatus(err))
}

// handleExport returns every retained moderation hit as one bulk document.
// The bounded review endpoints remain the day-to-day view; export is intended
// for compliance export and backup.
func (m *Module) handleExport(w http.ResponseWriter, r *http.Request) {
	switch format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format"))); format {
	case "", "json":
		hits := m.hits.snapshot()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"count": len(hits), "hits": hits})
	case "ndjson":
		hits := m.hits.snapshot()
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		for _, hit := range hits {
			if err := enc.Encode(hit); err != nil {
				return
			}
		}
	default:
		http.Error(w, "format must be json or ndjson", http.StatusBadRequest)
	}
}

// handleHitDelete erases one retained hit from memory and durable storage.
func (m *Module) handleHitDelete(w http.ResponseWriter, r *http.Request) {
	hitID := strings.TrimSpace(r.PathValue("hit_id"))
	if hitID == "" {
		http.Error(w, errHitIDRequired.Error(), http.StatusBadRequest)
		return
	}
	erased, err := m.eraseHit(hitID)
	if err != nil {
		writeModerationError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"hit_id": hitID, "erased": erased})
}

// handleEraseAllHits erases every retained hit. The confirmation query
// parameter guards against accidental wholesale deletion.
func (m *Module) handleEraseAllHits(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(r.URL.Query().Get("confirm")) != "erase_all" {
		http.Error(w, "erasing every moderation hit requires confirm=erase_all", http.StatusBadRequest)
		return
	}
	erased, err := m.eraseAllHits()
	if err != nil {
		writeModerationError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"erased": erased})
}
