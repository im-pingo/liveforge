package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/im-pingo/liveforge/core"
)

const qoeBodyLimit = 4 << 10

func (h *Handlers) handleQoEReport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, qoeBodyLimit)
	var report core.QoEBeacon
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&report); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "QoE report is too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := h.server.QoE().Record(report, time.Now()); err != nil {
		if errors.Is(err, core.ErrQoEFull) {
			writeError(w, http.StatusTooManyRequests, "QoE store is full")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"accepted": true})
}

// parseQoERange interprets the window, from, and to query parameters. It
// returns ranged=false when no time parameter was supplied (lifetime query)
// and a non-empty message when the parameters are invalid.
func parseQoERange(q url.Values, now time.Time) (from, to time.Time, ranged bool, errMsg string) {
	windowRaw := strings.TrimSpace(q.Get("window"))
	fromRaw := strings.TrimSpace(q.Get("from"))
	toRaw := strings.TrimSpace(q.Get("to"))
	maxSpan := core.QoERetention
	if windowRaw != "" && (fromRaw != "" || toRaw != "") {
		return time.Time{}, time.Time{}, false, "window cannot be combined with from or to"
	}
	if windowRaw != "" {
		window, err := time.ParseDuration(windowRaw)
		if err != nil || window <= 0 {
			return time.Time{}, time.Time{}, false, "window must be a positive duration such as 15m"
		}
		if window > maxSpan {
			return time.Time{}, time.Time{}, false, "window must not exceed " + maxSpan.String()
		}
		return now.Add(-window), now, true, ""
	}
	if fromRaw == "" {
		if toRaw != "" {
			return time.Time{}, time.Time{}, false, "to requires from"
		}
		return time.Time{}, time.Time{}, false, ""
	}
	from, err := time.Parse(time.RFC3339, fromRaw)
	if err != nil {
		return time.Time{}, time.Time{}, false, "from must be an RFC3339 timestamp"
	}
	to = now
	if toRaw != "" {
		to, err = time.Parse(time.RFC3339, toRaw)
		if err != nil {
			return time.Time{}, time.Time{}, false, "to must be an RFC3339 timestamp"
		}
	}
	if to.Before(from) {
		return time.Time{}, time.Time{}, false, "to must not be before from"
	}
	if to.Sub(from) > maxSpan {
		return time.Time{}, time.Time{}, false, "time range must not exceed " + maxSpan.String()
	}
	return from, to, true, ""
}

func (h *Handlers) handleQoESummary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, to, ranged, errMsg := parseQoERange(q, time.Now())
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, errMsg)
		return
	}
	var summary core.QoESummary
	if ranged {
		summary = h.server.QoE().SummaryRange(from, to)
	} else {
		summary = h.server.QoE().Summary()
	}
	streamFilter := q.Get("stream_key")
	tenantFilter := q.Get("tenant")
	if p, ok := principalFromContext(r.Context()); ok && p.Tenant != "" {
		tenantFilter = p.Tenant
	}
	streams := make([]core.QoEStreamSummary, 0, len(summary.Streams))
	for _, item := range summary.Streams {
		item.Tenant = h.server.StreamTenant(item.StreamKey)
		if streamFilter != "" && item.StreamKey != streamFilter {
			continue
		}
		if tenantFilter != "" && item.Tenant != tenantFilter {
			continue
		}
		streams = append(streams, item)
	}
	summary.Streams = streams
	writeJSON(w, http.StatusOK, summary)
}
