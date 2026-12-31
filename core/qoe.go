package core

import (
	"errors"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/pkg/cmcd"
)

const (
	qoeMaxSessions       = 2048
	qoeMaxStreams        = 512
	qoeMaxErrorBytes     = 256
	qoeMaxFieldBytes     = 128
	qoeMaxMetricValue    = 86400000 // 24 hours in milliseconds
	qoeMaxStreamKeyBytes = 256
	qoeDefaultProto      = "unknown"

	// QoERetention is how far back minute-level QoE buckets are kept for
	// time-range summary queries.
	QoERetention = 6 * time.Hour
	// qoeBucketDuration is the coarse aggregation granularity of range
	// queries. Reports are folded into the bucket of their arrival minute.
	qoeBucketDuration = time.Minute
	// qoeActiveWindow is how recently a session must have reported to count
	// as active in a summary whose range ends at the reference time.
	qoeActiveWindow = 60 * time.Second
)

// ErrQoEFull is returned when the store has reached its stream capacity.
var ErrQoEFull = errors.New("qoe capacity exhausted")

var qoeEventNames = map[string]bool{
	"start":       true,
	"first_frame": true,
	"rebuffer":    true,
	"error":       true,
	"ended":       true,
	"sample":      true,
}

// QoEBeacon is a viewer quality report sent by liveforge-player.js or a
// custom player.
type QoEBeacon struct {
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
	streamKey      string
	protocol       string
	resolution     string
	started        time.Time
	lastSeen       time.Time
	ended          bool
	firstFrame     bool
	startupMs      int64
	rebufferMs     int64
	stallCount     int64
	latencyMs      int64
	watchedMs      int64
	hasBuffer      bool
	bufferMs       int64
	hasThroughput  bool
	throughputKbps int64
	errors         int
}

// qoeBucket holds the reports folded into one minute of wall-clock time.
// Samples are raw report values so range averages describe the reports that
// arrived inside the range, while lifetime averages keep latest-per-session
// semantics.
type qoeBucket struct {
	reports             int
	cmcdReports         int
	sessions            int
	firstFrames         int
	startupSamples      int
	startupMsTotal      int64
	rebufferMsTotal     int64
	stallCount          int64
	errors              int
	latencySamples      int
	latencyMsTotal      int64
	watchMsTotal        int64
	bufferSamples       int
	bufferMsTotal       int64
	throughputSamples   int
	throughputKbpsTotal int64
	lastUpdate          time.Time
}

type qoeStreamAggregate struct {
	streamKey           string
	reports             int
	cmcdReports         int
	sessions            int
	firstFrames         int
	startupSamples      int
	startupMsTotal      int64
	rebufferMsTotal     int64
	stallCount          int64
	errors              int
	latencySamples      int
	latencyMsTotal      int64
	watchMsTotal        int64
	bufferSamples       int
	bufferMsTotal       int64
	throughputSamples   int
	throughputKbpsTotal int64
	protocols           map[string]int
	buckets             map[int64]*qoeBucket
	lastUpdate          time.Time
}

func newQoEStreamAggregate(streamKey string) *qoeStreamAggregate {
	return &qoeStreamAggregate{
		streamKey: streamKey,
		protocols: make(map[string]int),
		buckets:   make(map[int64]*qoeBucket),
	}
}

// QoEStore keeps bounded in-memory viewing quality aggregates. Each viewer
// session is tracked by session_id and folded into per-stream lifetime totals
// as reports arrive, so eviction of old sessions never loses accumulated
// totals. Reports are also folded into minute buckets kept for QoERetention
// so callers can query a time range.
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

// QoEStreamSummary is the aggregated viewing quality of one stream. Lifetime
// summaries report totals since start; range summaries report values from the
// requested window (minute granularity).
type QoEStreamSummary struct {
	StreamKey         string         `json:"stream_key"`
	Tenant            string         `json:"tenant,omitempty"`
	Reports           int            `json:"reports"`
	CMCDReports       int            `json:"cmcd_reports"`
	Sessions          int            `json:"sessions"`
	UniqueViewers     int            `json:"unique_viewers"`
	ActiveSessions    int            `json:"active_sessions"`
	FirstFrames       int            `json:"first_frames"`
	FirstFrameRate    float64        `json:"first_frame_rate"`
	StartupSamples    int            `json:"startup_samples"`
	StartupMsTotal    int64          `json:"startup_ms_total"`
	StartupMsAvg      float64        `json:"startup_ms_avg"`
	RebufferMsTotal   int64          `json:"rebuffer_ms_total"`
	StallCount        int64          `json:"stall_count"`
	RebufferRatio     float64        `json:"rebuffer_ratio"`
	Errors            int            `json:"errors"`
	LatencySamples    int            `json:"latency_samples"`
	LatencyMsTotal    int64          `json:"latency_ms_total"`
	LatencyMsAvg      float64        `json:"latency_ms_avg"`
	BufferMsAvg       float64        `json:"buffer_ms_avg"`
	ThroughputKbpsAvg float64        `json:"throughput_kbps_avg"`
	WatchMsTotal      int64          `json:"watch_ms_total"`
	Protocols         map[string]int `json:"protocols,omitempty"`
	LastUpdate        time.Time      `json:"last_update"`
}

// QoESummary is returned by GET /api/v1/qoe/summary. From and To are set only
// for time-range queries.
type QoESummary struct {
	TotalReports uint64             `json:"total_reports"`
	From         *time.Time         `json:"from,omitempty"`
	To           *time.Time         `json:"to,omitempty"`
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

// validQoEStreamKey reports whether key is a safe, non-empty stream key.
func validQoEStreamKey(key string) bool {
	if key == "" || len(key) > qoeMaxStreamKeyBytes {
		return false
	}
	if strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") {
		return false
	}
	for _, r := range key {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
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

func normalizeQoEBeacon(report *QoEBeacon) error {
	if !validQoEStreamKey(report.StreamKey) {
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

func qoeMinuteStart(t time.Time) int64 {
	return t.Unix() - t.Unix()%60
}

// bucketForLocked returns the minute bucket for now, pruning buckets that
// fell out of QoERetention.
func (s *QoEStore) bucketForLocked(agg *qoeStreamAggregate, now time.Time) *qoeBucket {
	cutoff := now.Add(-QoERetention).Unix()
	for minute := range agg.buckets {
		if minute < cutoff {
			delete(agg.buckets, minute)
		}
	}
	key := qoeMinuteStart(now)
	bucket, ok := agg.buckets[key]
	if !ok {
		bucket = &qoeBucket{}
		agg.buckets[key] = bucket
	}
	return bucket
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

// streamForLocked returns the aggregate for streamKey, creating it when
// capacity allows.
func (s *QoEStore) streamForLocked(streamKey string) (*qoeStreamAggregate, error) {
	agg, ok := s.streams[streamKey]
	if ok {
		return agg, nil
	}
	if len(s.streams) >= s.maxStreams {
		return nil, ErrQoEFull
	}
	agg = newQoEStreamAggregate(streamKey)
	s.streams[streamKey] = agg
	return agg, nil
}

// Record validates and folds one QoE report into the aggregates.
func (s *QoEStore) Record(report QoEBeacon, now time.Time) error {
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
	agg, err := s.streamForLocked(report.StreamKey)
	if err != nil {
		return err
	}
	bucket := s.bucketForLocked(agg, now)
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
		bucket.sessions++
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
	addWatch := func(delta int64) {
		if delta <= 0 {
			return
		}
		agg.watchMsTotal += delta
		bucket.watchMsTotal += delta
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
			bucket.startupSamples++
			bucket.startupMsTotal += startup
			bucket.firstFrames++
		}
	case "rebuffer":
		stalls := report.StallCount
		if stalls <= 0 {
			stalls = 1
		}
		session.stallCount += stalls
		agg.stallCount += stalls
		bucket.stallCount += stalls
		session.rebufferMs += report.RebufferMs
		agg.rebufferMsTotal += report.RebufferMs
		bucket.rebufferMsTotal += report.RebufferMs
	case "error":
		session.errors++
		agg.errors++
		bucket.errors++
	case "ended":
		session.ended = true
		if report.WatchedMs > session.watchedMs {
			addWatch(report.WatchedMs - session.watchedMs)
			session.watchedMs = report.WatchedMs
		} else if session.watchedMs == 0 {
			if watched := now.Sub(session.started).Milliseconds(); watched > 0 {
				session.watchedMs = watched
				addWatch(watched)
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
			bucket.latencySamples++
			bucket.latencyMsTotal += report.LatencyMs
		}
		if report.WatchedMs > session.watchedMs {
			addWatch(report.WatchedMs - session.watchedMs)
			session.watchedMs = report.WatchedMs
		}
	}
	agg.reports++
	bucket.reports++
	agg.lastUpdate = now
	bucket.lastUpdate = now
	s.total++
	return nil
}

func cmcdProtocol(streamingFormat string) string {
	switch strings.ToLower(strings.TrimSpace(streamingFormat)) {
	case "h":
		return "hls"
	case "d":
		return "dash"
	case "s":
		return "smooth"
	default:
		return "cmcd"
	}
}

// RecordCMCD folds a parsed CMCD request (CTA-5004) into the aggregates of the
// stream it addressed. The CMCD sid identifies the viewer session; buffer
// length (bl) and measured throughput (mtp) contribute samples, and buffer
// starvation (bs) counts as a stall. Other keys are accepted and ignored.
func (s *QoEStore) RecordCMCD(streamKey string, data cmcd.Data, now time.Time) error {
	if !validQoEStreamKey(streamKey) {
		return errors.New("stream_key is invalid")
	}
	if !validQoESessionID(data.SessionID) {
		return errors.New("CMCD sid is required and must not contain whitespace")
	}
	protocol := cmcdProtocol(data.StreamingFormat)
	s.mu.Lock()
	defer s.mu.Unlock()

	session, sessionExists := s.sessions[data.SessionID]
	if sessionExists && session.streamKey != streamKey {
		return errors.New("session_id already belongs to another stream")
	}
	agg, err := s.streamForLocked(streamKey)
	if err != nil {
		return err
	}
	bucket := s.bucketForLocked(agg, now)
	if !sessionExists {
		if len(s.sessions) >= s.maxSessions {
			s.evictSessionLocked()
		}
		session = &qoeSession{streamKey: streamKey, protocol: protocol, started: now}
		s.sessions[data.SessionID] = session
		agg.sessions++
		agg.protocols[protocol]++
		bucket.sessions++
	}
	session.lastSeen = now
	if data.Starvation {
		session.stallCount++
		agg.stallCount++
		bucket.stallCount++
	}
	if data.HasBuffer {
		if !session.hasBuffer {
			agg.bufferSamples++
			session.hasBuffer = true
		}
		agg.bufferMsTotal += data.BufferMs - session.bufferMs
		session.bufferMs = data.BufferMs
		bucket.bufferSamples++
		bucket.bufferMsTotal += data.BufferMs
	}
	if data.HasThroughput {
		if !session.hasThroughput {
			agg.throughputSamples++
			session.hasThroughput = true
		}
		agg.throughputKbpsTotal += data.MeasuredThroughputKbps - session.throughputKbps
		session.throughputKbps = data.MeasuredThroughputKbps
		bucket.throughputSamples++
		bucket.throughputKbpsTotal += data.MeasuredThroughputKbps
	}
	agg.cmcdReports++
	agg.reports++
	bucket.cmcdReports++
	bucket.reports++
	agg.lastUpdate = now
	bucket.lastUpdate = now
	s.total++
	return nil
}

// Summary returns a deterministic lifetime snapshot sorted by stream key.
func (s *QoEStore) Summary() QoESummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	summary := QoESummary{TotalReports: s.total, Streams: make([]QoEStreamSummary, 0, len(s.streams))}
	for key, agg := range s.streams {
		item := QoEStreamSummary{
			StreamKey:       key,
			Reports:         agg.reports,
			CMCDReports:     agg.cmcdReports,
			Sessions:        agg.sessions,
			UniqueViewers:   agg.sessions,
			FirstFrames:     agg.firstFrames,
			StartupSamples:  agg.startupSamples,
			StartupMsTotal:  agg.startupMsTotal,
			RebufferMsTotal: agg.rebufferMsTotal,
			StallCount:      agg.stallCount,
			Errors:          agg.errors,
			LatencySamples:  agg.latencySamples,
			LatencyMsTotal:  agg.latencyMsTotal,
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
		if agg.bufferSamples > 0 {
			item.BufferMsAvg = round1(float64(agg.bufferMsTotal) / float64(agg.bufferSamples))
		}
		if agg.throughputSamples > 0 {
			item.ThroughputKbpsAvg = round1(float64(agg.throughputKbpsTotal) / float64(agg.throughputSamples))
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

// SummaryRange returns the totals recorded inside [from, to), aggregated from
// minute buckets. Sessions that started before the range but were still seen
// inside it count toward unique_viewers, active_sessions, and protocols.
// Ranges wider than QoERetention only see the retained buckets.
func (s *QoEStore) SummaryRange(from, to time.Time) QoESummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	fromCopy, toCopy := from, to
	summary := QoESummary{From: &fromCopy, To: &toCopy, Streams: make([]QoEStreamSummary, 0)}
	if !to.After(from) {
		return summary
	}
	firstMinute := qoeMinuteStart(from)
	cutoffMinute := to.Add(-QoERetention).Unix()
	activeCutoff := to.Add(-qoeActiveWindow)
	viewers := make(map[string]int)
	active := make(map[string]int)
	protocols := make(map[string]map[string]int)
	for _, session := range s.sessions {
		if session.lastSeen.Before(from) || session.started.After(to) {
			continue
		}
		key := session.streamKey
		viewers[key]++
		if protocols[key] == nil {
			protocols[key] = make(map[string]int)
		}
		protocols[key][session.protocol]++
		if !session.ended && !session.lastSeen.Before(activeCutoff) {
			active[key]++
		}
	}
	for key, agg := range s.streams {
		if viewers[key] == 0 {
			if _, ok := s.streamHasBucketLocked(agg, firstMinute, cutoffMinute, to); !ok {
				continue
			}
		}
		var startupTotal, latencyTotal, bufferTotal, throughputTotal int64
		var latencySamples, bufferSamples, throughputSamples int
		item := QoEStreamSummary{
			StreamKey:      key,
			UniqueViewers:  viewers[key],
			ActiveSessions: active[key],
		}
		hasBucket := false
		for minute, bucket := range agg.buckets {
			if minute < firstMinute || minute < cutoffMinute || minute >= to.Unix() {
				continue
			}
			hasBucket = true
			item.Reports += bucket.reports
			item.CMCDReports += bucket.cmcdReports
			item.Sessions += bucket.sessions
			item.FirstFrames += bucket.firstFrames
			item.StartupSamples += bucket.startupSamples
			startupTotal += bucket.startupMsTotal
			item.RebufferMsTotal += bucket.rebufferMsTotal
			item.StallCount += bucket.stallCount
			item.Errors += bucket.errors
			item.WatchMsTotal += bucket.watchMsTotal
			summary.TotalReports += uint64(bucket.reports) // #nosec G115 -- bucket reports are non-negative counters.
			latencySamples += bucket.latencySamples
			latencyTotal += bucket.latencyMsTotal
			bufferSamples += bucket.bufferSamples
			bufferTotal += bucket.bufferMsTotal
			throughputSamples += bucket.throughputSamples
			throughputTotal += bucket.throughputKbpsTotal
			if bucket.lastUpdate.After(item.LastUpdate) {
				item.LastUpdate = bucket.lastUpdate
			}
		}
		if !hasBucket && viewers[key] == 0 {
			continue
		}
		item.StartupMsTotal = startupTotal
		item.LatencySamples = latencySamples
		item.LatencyMsTotal = latencyTotal
		if item.StartupSamples > 0 {
			item.StartupMsAvg = round1(float64(startupTotal) / float64(item.StartupSamples))
		}
		if item.Sessions > 0 {
			item.FirstFrameRate = round1(float64(item.FirstFrames) / float64(item.Sessions))
		}
		if latencySamples > 0 {
			item.LatencyMsAvg = round1(float64(latencyTotal) / float64(latencySamples))
		}
		if bufferSamples > 0 {
			item.BufferMsAvg = round1(float64(bufferTotal) / float64(bufferSamples))
		}
		if throughputSamples > 0 {
			item.ThroughputKbpsAvg = round1(float64(throughputTotal) / float64(throughputSamples))
		}
		if total := item.WatchMsTotal + item.RebufferMsTotal; total > 0 {
			item.RebufferRatio = round1(float64(item.RebufferMsTotal) / float64(total))
		}
		if p := protocols[key]; len(p) > 0 {
			item.Protocols = p
		}
		summary.Streams = append(summary.Streams, item)
	}
	sort.Slice(summary.Streams, func(i, j int) bool {
		return summary.Streams[i].StreamKey < summary.Streams[j].StreamKey
	})
	return summary
}

func (s *QoEStore) streamHasBucketLocked(agg *qoeStreamAggregate, firstMinute, cutoffMinute int64, to time.Time) (int64, bool) {
	for minute := range agg.buckets {
		if minute >= firstMinute && minute >= cutoffMinute && minute < to.Unix() {
			return minute, true
		}
	}
	return 0, false
}
