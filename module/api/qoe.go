package api

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	qoeBodyLimit      = 4 << 10
	qoeMaxSessions    = 2048
	qoeMaxStreams     = 512
	qoeMaxErrorBytes  = 256
	qoeMaxFieldBytes  = 128
	qoeMaxMetricValue = 86400000 // 24 hours in milliseconds
	qoeDefaultProto   = "unknown"
)

var errQoEFull = errors.New("qoe capacity exhausted")

var qoeEventNames = map[string]bool{
	"start":       true,
	"first_frame": true,
	"rebuffer":    true,
	"error":       true,
	"ended":       true,
	"sample":      true,
}

// qoeBeacon is a QoE report sent by liveforge-player.js or a custom player.
type qoeBeacon struct {
	StreamKey  string `json:"stream_key"`
	SessionID  string `json:"session_id"`
	Protocol   string `json:"protocol"`
	Event      string `json:"event"`
	StartupMs  int64  `json:"startup_ms"`
	RebufferMs int64  `json:"rebuffer_ms"`
	StallCount int64  `json:"stall_count"`
	LatencyMs  int64  `json:"latency_ms"`
	WatchedMs  int64  `json:"watched_ms"`
	Resolution string `json:"resolution"`
	Error      string `json:"error"`
}

type qoeSession struct {
	streamKey  string
	protocol   string
	resolution string
	started    time.Time
	lastSeen   time.Time
	ended      bool
	firstFrame bool
	startupMs  int64
	rebufferMs int64
	stallCount int64
	latencyMs  int64
	watchedMs  int64
	errors     int
}

type qoeStreamAggregate struct {
	streamKey       string
	sessions        int
	firstFrames     int
	startupSamples  int
	startupMsTotal  int64
	rebufferMsTotal int64
	stallCount      int64
	errors          int
	latencySamples  int
	latencyMsTotal  int64
	watchMsTotal    int64
	protocols       map[string]int
	lastUpdate      time.Time
}

// QoEStore keeps bounded in-memory viewing quality aggregates. Each viewer
// session is tracked by session_id and folded into per-stream totals as
// reports arrive, so eviction of old sessions never loses accumulated totals.
type QoEStore struct {
	mu          sync.Mutex
	maxSessions int
	maxStreams  int
	sessions    map[string]*qoeSession
	streams     map[string]*qoeStreamAggregate
	total       uint64
}

// NewQoEStore creates a bounded in-memory QoE aggregate store.
func NewQoEStore() *QoEStore {
	return &QoEStore{
		maxSessions: qoeMaxSessions,
		maxStreams:  qoeMaxStreams,
		sessions:    make(map[string]*qoeSession),
		streams:     make(map[string]*qoeStreamAggregate),
	}
}

// QoEStreamSummary is the aggregated viewing quality of one stream.
type QoEStreamSummary struct {
	StreamKey       string         `json:"stream_key"`
	Sessions        int            `json:"sessions"`
	ActiveSessions  int            `json:"active_sessions"`
	FirstFrames     int            `json:"first_frames"`
	FirstFrameRate  float64        `json:"first_frame_rate"`
	StartupMsAvg    float64        `json:"startup_ms_avg"`
	RebufferMsTotal int64          `json:"rebuffer_ms_total"`
	StallCount      int64          `json:"stall_count"`
	RebufferRatio   float64        `json:"rebuffer_ratio"`
	Errors          int            `json:"errors"`
	LatencyMsAvg    float64        `json:"latency_ms_avg"`
	WatchMsTotal    int64          `json:"watch_ms_total"`
	Protocols       map[string]int `json:"protocols,omitempty"`
	LastUpdate      time.Time      `json:"last_update"`
}

// QoESummary is returned by GET /api/v1/qoe/summary.
type QoESummary struct {
	TotalReports uint64             `json:"total_reports"`
	Streams      []QoEStreamSummary `json:"streams"`
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func validQoEProtocol(protocol string) bool {
	if protocol == "" || len(protocol) > 32 {
		return false
	}
	for _, r := range protocol {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func validQoESessionID(id string) bool {
	if id == "" || len(id) > qoeMaxFieldBytes {
		return false
	}
	for _, r := range id {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validQoEResolution(resolution string) bool {
	if len(resolution) > 32 {
		return false
	}
	for _, r := range resolution {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func sanitizeQoEError(message string) string {
	var b strings.Builder
	for _, r := range message {
		if r < 0x20 || r == 0x7f {
			b.WriteRune(' ')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if len(out) > qoeMaxErrorBytes {
		out = out[:qoeMaxErrorBytes]
	}
	return out
}

func validQoEMetric(value int64) bool {
	return value >= 0 && value <= qoeMaxMetricValue
}

func normalizeQoEBeacon(report *qoeBeacon) error {
	if !validStreamKey(report.StreamKey) {
		return errors.New("stream_key is invalid")
	}
	if !validQoESessionID(report.SessionID) {
		return errors.New("session_id is required and must not contain whitespace")
	}
	report.Event = strings.ToLower(strings.TrimSpace(report.Event))
	if !qoeEventNames[report.Event] {
		return errors.New("event must be one of start, first_frame, rebuffer, error, ended, sample")
	}
	report.Protocol = strings.ToLower(strings.TrimSpace(report.Protocol))
	if report.Protocol != "" && !validQoEProtocol(report.Protocol) {
		return errors.New("protocol must be a short lowercase identifier")
	}
	if !validQoEResolution(report.Resolution) {
		return errors.New("resolution is invalid")
	}
	if !validQoEMetric(report.StartupMs) || !validQoEMetric(report.RebufferMs) ||
		!validQoEMetric(report.LatencyMs) || !validQoEMetric(report.WatchedMs) {
		return errors.New("quality metrics must be non-negative milliseconds")
	}
	if report.StallCount < 0 || report.StallCount > 100000 {
		return errors.New("stall_count is out of range")
	}
	report.Error = sanitizeQoEError(report.Error)
	return nil
}

func (s *QoEStore) evictSessionLocked() {
	var oldestID string
	var oldest time.Time
	for id, session := range s.sessions {
		if oldestID == "" || session.lastSeen.Before(oldest) {
			oldestID, oldest = id, session.lastSeen
		}
	}
	if oldestID != "" {
		delete(s.sessions, oldestID)
	}
}

// Record validates and folds one QoE report into the aggregates.
func (s *QoEStore) Record(report qoeBeacon, now time.Time) error {
	if err := normalizeQoEBeacon(&report); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	session, sessionExists := s.sessions[report.SessionID]
	if sessionExists && session.streamKey != report.StreamKey {
		// A session id belongs to the stream it first reported for; reject
		// cross-stream reuse instead of corrupting either stream's totals.
		return errors.New("session_id already belongs to another stream")
	}
	agg, ok := s.streams[report.StreamKey]
	if !ok {
		if len(s.streams) >= s.maxStreams {
			return errQoEFull
		}
		agg = &qoeStreamAggregate{streamKey: report.StreamKey, protocols: make(map[string]int)}
		s.streams[report.StreamKey] = agg
	}
	if !sessionExists {
		if len(s.sessions) >= s.maxSessions {
			s.evictSessionLocked()
		}
		protocol := report.Protocol
		if protocol == "" {
			protocol = qoeDefaultProto
		}
		session = &qoeSession{streamKey: report.StreamKey, protocol: protocol, started: now}
		s.sessions[report.SessionID] = session
		agg.sessions++
		agg.protocols[protocol]++
	}
	session.lastSeen = now
	if report.Protocol != "" && report.Protocol != session.protocol {
		agg.protocols[session.protocol]--
		if agg.protocols[session.protocol] <= 0 {
			delete(agg.protocols, session.protocol)
		}
		session.protocol = report.Protocol
		agg.protocols[report.Protocol]++
	}
	if report.Resolution != "" {
		session.resolution = report.Resolution
	}

	switch report.Event {
	case "first_frame":
		if !session.firstFrame {
			session.firstFrame = true
			startup := report.StartupMs
			if startup == 0 {
				startup = now.Sub(session.started).Milliseconds()
			}
			if startup < 0 {
				startup = 0
			}
			if startup > qoeMaxMetricValue {
				startup = qoeMaxMetricValue
			}
			session.startupMs = startup
			agg.startupSamples++
			agg.startupMsTotal += startup
			agg.firstFrames++
		}
	case "rebuffer":
		stalls := report.StallCount
		if stalls <= 0 {
			stalls = 1
		}
		session.stallCount += stalls
		agg.stallCount += stalls
		session.rebufferMs += report.RebufferMs
		agg.rebufferMsTotal += report.RebufferMs
	case "error":
		session.errors++
		agg.errors++
	case "ended":
		session.ended = true
		if report.WatchedMs > session.watchedMs {
			agg.watchMsTotal += report.WatchedMs - session.watchedMs
			session.watchedMs = report.WatchedMs
		} else if session.watchedMs == 0 {
			watched := now.Sub(session.started).Milliseconds()
			if watched > 0 {
				session.watchedMs = watched
				agg.watchMsTotal += watched
			}
		}
	}
	if report.Event == "sample" || report.Event == "ended" {
		if report.LatencyMs > 0 {
			if session.latencyMs == 0 {
				agg.latencySamples++
			}
			agg.latencyMsTotal += report.LatencyMs - session.latencyMs
			session.latencyMs = report.LatencyMs
		}
		if report.WatchedMs > session.watchedMs {
			agg.watchMsTotal += report.WatchedMs - session.watchedMs
			session.watchedMs = report.WatchedMs
		}
	}
	agg.lastUpdate = now
	s.total++
	return nil
}

// Summary returns a deterministic snapshot sorted by stream key.
func (s *QoEStore) Summary() QoESummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	summary := QoESummary{TotalReports: s.total, Streams: make([]QoEStreamSummary, 0, len(s.streams))}
	for key, agg := range s.streams {
		item := QoEStreamSummary{
			StreamKey:       key,
			Sessions:        agg.sessions,
			FirstFrames:     agg.firstFrames,
			RebufferMsTotal: agg.rebufferMsTotal,
			StallCount:      agg.stallCount,
			Errors:          agg.errors,
			WatchMsTotal:    agg.watchMsTotal,
			LastUpdate:      agg.lastUpdate,
		}
		if agg.startupSamples > 0 {
			item.StartupMsAvg = round1(float64(agg.startupMsTotal) / float64(agg.startupSamples))
		}
		if agg.sessions > 0 {
			item.FirstFrameRate = round1(float64(agg.firstFrames) / float64(agg.sessions))
		}
		if agg.latencySamples > 0 {
			item.LatencyMsAvg = round1(float64(agg.latencyMsTotal) / float64(agg.latencySamples))
		}
		if total := agg.watchMsTotal + agg.rebufferMsTotal; total > 0 {
			item.RebufferRatio = round1(float64(agg.rebufferMsTotal) / float64(total))
		}
		if len(agg.protocols) > 0 {
			item.Protocols = make(map[string]int, len(agg.protocols))
			for protocol, count := range agg.protocols {
				if count > 0 {
					item.Protocols[protocol] = count
				}
			}
		}
		summary.Streams = append(summary.Streams, item)
	}
	if len(s.sessions) > 0 {
		active := make(map[string]int)
		for _, session := range s.sessions {
			if !session.ended {
				active[session.streamKey]++
			}
		}
		for i := range summary.Streams {
			summary.Streams[i].ActiveSessions = active[summary.Streams[i].StreamKey]
		}
	}
	sort.Slice(summary.Streams, func(i, j int) bool {
		return summary.Streams[i].StreamKey < summary.Streams[j].StreamKey
	})
	return summary
}

func (h *Handlers) handleQoEReport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, qoeBodyLimit)
	var report qoeBeacon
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
	if err := h.qoe.Record(report, time.Now()); err != nil {
		if errors.Is(err, errQoEFull) {
			writeError(w, http.StatusTooManyRequests, "QoE store is full")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"accepted": true})
}

func (h *Handlers) handleQoESummary(w http.ResponseWriter, r *http.Request) {
	summary := h.qoe.Summary()
	if filter := r.URL.Query().Get("stream_key"); filter != "" {
		filtered := make([]QoEStreamSummary, 0, 1)
		for _, item := range summary.Streams {
			if item.StreamKey == filter {
				filtered = append(filtered, item)
			}
		}
		summary.Streams = filtered
	}
	writeJSON(w, http.StatusOK, summary)
}
