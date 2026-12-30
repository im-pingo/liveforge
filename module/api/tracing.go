package api

import (
	"net/http"
	"strings"
)

// skipTraceRequest reports whether a request bypasses server tracing. Static
// assets, SDK downloads, health probes, pprof handlers, and the QoE beacon are
// either high-volume or infrastructure traffic that adds noise without
// diagnostic value.
func skipTraceRequest(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return true
	}
	switch r.URL.Path {
	case "/api/v1/server/health", "/api/v1/qoe":
		return true
	}
	return strings.HasPrefix(r.URL.Path, "/console/static/") ||
		strings.HasPrefix(r.URL.Path, "/sdk/") ||
		strings.HasPrefix(r.URL.Path, "/debug/pprof/")
}
