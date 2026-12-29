package restream

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
	"github.com/im-pingo/liveforge/module/cluster"
)

const (
	pushStateConnecting   = "connecting"
	pushStateConnected    = "connected"
	pushStateReconnecting = "reconnecting"
)

// destinationHealth aggregates connection health for one destination across
// every stream it carries.
type destinationHealth struct {
	consecutiveFailures int
	lastError           string
	lastSuccessAt       time.Time
	lastFailureAt       time.Time
	reconnects          uint64
}

// streamGroup holds every destination push for one publishing stream.
type streamGroup struct {
	streamKey   string
	publisherID string
	generation  uint64
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	pushes      []*destinationPush
}

func (g *streamGroup) stop() {
	if g != nil && g.cancel != nil {
		g.cancel()
	}
}

// Manager owns active restream pushes and per-destination health.
type Manager struct {
	hub              *core.StreamHub
	metrics          *restreamMetrics
	rtmp             *cluster.RTMPTransport
	srt              *cluster.SRTTransport
	retryInterval    time.Duration
	retryMaxInterval time.Duration
	maxPerStream     int
	suffix           string
	destinations     []*destination
	byName           map[string]*destination

	mu       sync.Mutex
	active   map[string]*streamGroup
	health   map[string]*destinationHealth
	rejected uint64
	closed   bool
	now      func() time.Time
}

func newManager(s *core.Server, cfg *config.RestreamConfig, metrics *restreamMetrics) *Manager {
	retryInterval := cfg.RetryInterval
	if retryInterval <= 0 {
		retryInterval = 2 * time.Second
	}
	retryMax := cfg.RetryMaxInterval
	if retryMax <= 0 {
		retryMax = 30 * time.Second
	}
	if retryMax < retryInterval {
		retryMax = retryInterval
	}
	maxPerStream := cfg.MaxDestinationsPerStream
	if maxPerStream <= 0 {
		maxPerStream = 8
	}
	suffix := s.Config().HTTP.Dubs.Suffix
	if suffix == "" {
		suffix = defaultDubSuffix
	}
	dests := compileDestinations(cfg)
	byName := make(map[string]*destination, len(dests))
	for _, d := range dests {
		byName[d.name] = d
	}
	return &Manager{
		hub:              s.StreamHub(),
		metrics:          metrics,
		rtmp:             cluster.NewRTMPTransport(),
		srt:              cluster.NewSRTTransport(cfg.SRT),
		retryInterval:    retryInterval,
		retryMaxInterval: retryMax,
		maxPerStream:     maxPerStream,
		suffix:           suffix,
		destinations:     dests,
		byName:           byName,
		active:           make(map[string]*streamGroup),
		health:           make(map[string]*destinationHealth),
		now:              time.Now,
	}
}

// resolveDestinations returns the enabled destinations that receive streamKey,
// bounded by max_destinations_per_stream and configuration order.
func (m *Manager) resolveDestinations(streamKey string) []*destination {
	info := newStreamInfo(streamKey, m.suffix)
	var matched []*destination
	for _, d := range m.destinations {
		if d.matches(info) {
			matched = append(matched, d)
		}
	}
	if len(matched) > m.maxPerStream {
		slog.Warn("restream destination limit reached; extra destinations skipped",
			"module", "restream", "stream", streamKey,
			"matched", len(matched), "limit", m.maxPerStream)
		matched = matched[:m.maxPerStream]
	}
	return matched
}

// startOrReplace starts pushes for streamKey. It returns false when an
// identical publisher is already active (duplicate publish event).
func (m *Manager) startOrReplace(streamKey, publisherID string, stream *core.Stream, generation uint64, dests []*destination) bool {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false
	}
	if existing, ok := m.active[streamKey]; ok {
		if existing.publisherID == publisherID {
			m.mu.Unlock()
			return false
		}
		delete(m.active, streamKey)
		m.mu.Unlock()
		existing.stop()
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return false
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	group := &streamGroup{
		streamKey:   streamKey,
		publisherID: publisherID,
		generation:  generation,
		cancel:      cancel,
	}
	info := newStreamInfo(streamKey, m.suffix)
	for _, d := range dests {
		targets := d.targetURLs(info)
		if len(targets) == 0 {
			continue
		}
		protocol := protocolOf(targets[0])
		transport := m.transportFor(protocol)
		if transport == nil {
			slog.Warn("restream unsupported destination protocol", "module", "restream",
				"destination", d.name, "protocol", protocol)
			continue
		}
		now := m.now()
		group.pushes = append(group.pushes, &destinationPush{
			manager:       m,
			dest:          d,
			stream:        stream,
			streamKey:     streamKey,
			generation:    generation,
			info:          info,
			targets:       targets,
			transport:     transport,
			protocol:      protocol,
			state:         pushStateConnecting,
			startedAt:     now,
			failoverAfter: d.failoverAfter,
			now:           m.now,
		})
	}
	if len(group.pushes) == 0 {
		m.mu.Unlock()
		cancel()
		return false
	}
	m.active[streamKey] = group
	m.mu.Unlock()

	for _, p := range group.pushes {
		group.wg.Add(1)
		m.metrics.pushStarted(p.dest.name)
		go func(p *destinationPush) {
			defer group.wg.Done()
			defer m.metrics.pushStopped(p.dest.name)
			p.run(ctx)
		}(p)
	}
	go func() {
		group.wg.Wait()
		m.finishGroup(streamKey, group)
	}()
	return true
}

func (m *Manager) finishGroup(streamKey string, group *streamGroup) {
	group.stop()
	m.mu.Lock()
	if current, ok := m.active[streamKey]; ok && current == group {
		delete(m.active, streamKey)
	}
	m.mu.Unlock()
}

// stopStream stops the active group for streamKey when it belongs to
// publisherID. An empty publisherID matches any active group.
func (m *Manager) stopStream(streamKey, publisherID string) bool {
	m.mu.Lock()
	group, ok := m.active[streamKey]
	if !ok || (publisherID != "" && group.publisherID != publisherID) {
		m.mu.Unlock()
		return false
	}
	delete(m.active, streamKey)
	m.mu.Unlock()
	group.stop()
	return true
}

// close stops every active push.
func (m *Manager) close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	groups := make([]*streamGroup, 0, len(m.active))
	for key, group := range m.active {
		groups = append(groups, group)
		delete(m.active, key)
	}
	m.mu.Unlock()
	for _, group := range groups {
		group.stop()
	}
}

func (m *Manager) noteRejected() {
	m.mu.Lock()
	m.rejected++
	m.mu.Unlock()
}

func (m *Manager) recordSuccess(name string) {
	m.mu.Lock()
	h := m.healthLocked(name)
	h.consecutiveFailures = 0
	h.lastSuccessAt = m.now()
	m.mu.Unlock()
}

func (m *Manager) recordFailure(name, message string) {
	m.mu.Lock()
	h := m.healthLocked(name)
	h.consecutiveFailures++
	h.lastError = message
	h.lastFailureAt = m.now()
	m.mu.Unlock()
}

func (m *Manager) recordReconnect(name string) {
	m.mu.Lock()
	h := m.healthLocked(name)
	h.reconnects++
	m.mu.Unlock()
}

func (m *Manager) healthLocked(name string) *destinationHealth {
	h, ok := m.health[name]
	if !ok {
		h = &destinationHealth{}
		m.health[name] = h
	}
	return h
}

func (m *Manager) transportFor(protocol string) cluster.RelayTransport {
	switch protocol {
	case "rtmp", "rtmps":
		return m.rtmp
	case "srt":
		return m.srt
	default:
		return nil
	}
}

func protocolOf(targetURL string) string {
	switch {
	case strings.HasPrefix(targetURL, "rtmps://"):
		return "rtmps"
	case strings.HasPrefix(targetURL, "srt://"):
		return "srt"
	case strings.HasPrefix(targetURL, "rtmp://"):
		return "rtmp"
	default:
		return ""
	}
}

// destinationPush pushes one stream to one destination with reconnect and
// backup-target failover. It never gives up while the stream keeps publishing.
type destinationPush struct {
	manager       *Manager
	dest          *destination
	stream        *core.Stream
	streamKey     string
	generation    uint64
	info          streamInfo
	targets       []string
	transport     cluster.RelayTransport
	protocol      string
	failoverAfter int
	now           func() time.Time

	mu               sync.Mutex
	state            string
	targetIndex      int
	startedAt        time.Time
	connectedAt      time.Time
	reconnects       uint64
	lastError        string
	attempts         uint64
	everConnected    bool
	failuresOnTarget int
}

func (p *destinationPush) run(ctx context.Context) {
	backoff := p.manager.retryInterval
	for {
		if ctx.Err() != nil {
			return
		}
		if !p.stream.IsPublisherGeneration(p.generation) {
			return
		}
		p.beginAttempt()
		connected := &atomic.Bool{}
		attemptCtx := cluster.WithRelayConnectedCallback(ctx, func() {
			connected.Store(true)
			p.markConnected()
		})
		attemptCtx = cluster.WithRedactedRelayEndpointLogs(attemptCtx)
		err := p.transport.Push(attemptCtx, p.currentTarget(), p.stream)
		if ctx.Err() != nil {
			return
		}
		if !p.stream.IsPublisherGeneration(p.generation) || p.stream.State() != core.StreamStatePublishing {
			return
		}
		if connected.Load() {
			backoff = p.manager.retryInterval
		} else if err == nil {
			err = errors.New("push ended before publish started")
		}
		if err != nil {
			p.recordFailure(err)
			if p.maybeFailover() {
				backoff = p.manager.retryInterval
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > p.manager.retryMaxInterval {
			backoff = p.manager.retryMaxInterval
		}
	}
}

func (p *destinationPush) beginAttempt() {
	p.mu.Lock()
	p.attempts++
	reconnect := p.attempts > 1
	if reconnect {
		p.reconnects++
	}
	if p.everConnected || reconnect {
		p.state = pushStateReconnecting
	} else {
		p.state = pushStateConnecting
	}
	p.mu.Unlock()
	if reconnect {
		p.manager.recordReconnect(p.dest.name)
		p.manager.metrics.reconnect(p.dest.name)
	}
}

func (p *destinationPush) markConnected() {
	p.mu.Lock()
	p.state = pushStateConnected
	p.connectedAt = p.now()
	p.lastError = ""
	p.failuresOnTarget = 0
	p.everConnected = true
	p.mu.Unlock()
	p.manager.recordSuccess(p.dest.name)
	p.manager.metrics.connect(p.dest.name, "ok")
}

func (p *destinationPush) recordFailure(err error) {
	message := p.sanitizeError(err)
	p.mu.Lock()
	p.state = pushStateReconnecting
	p.lastError = message
	p.failuresOnTarget++
	p.mu.Unlock()
	p.manager.recordFailure(p.dest.name, message)
	p.manager.metrics.connect(p.dest.name, "error")
}

func (p *destinationPush) maybeFailover() bool {
	if len(p.targets) <= 1 || p.failoverAfter <= 0 {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failuresOnTarget < p.failoverAfter {
		return false
	}
	p.targetIndex = (p.targetIndex + 1) % len(p.targets)
	p.failuresOnTarget = 0
	p.state = pushStateReconnecting
	return true
}

func (p *destinationPush) currentTarget() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.targetIndex < 0 || p.targetIndex >= len(p.targets) {
		return p.targets[0]
	}
	return p.targets[p.targetIndex]
}

func (p *destinationPush) sanitizeError(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	for _, target := range p.targets {
		text = strings.ReplaceAll(text, target, redactEndpoint(target))
	}
	if p.dest.streamKey != "" {
		text = strings.ReplaceAll(text, p.dest.streamKey, "***")
	}
	if p.streamKey != "" {
		text = strings.ReplaceAll(text, p.streamKey, "***")
	}
	if len(text) > 512 {
		text = text[:512]
	}
	return text
}

func (p *destinationPush) snapshot() PushStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	target := p.targets[0]
	if p.targetIndex >= 0 && p.targetIndex < len(p.targets) {
		target = p.targets[p.targetIndex]
	}
	status := PushStatus{
		Destination: p.dest.name,
		StreamKey:   p.streamKey,
		Protocol:    p.protocol,
		Endpoint:    redactEndpoint(target),
		State:       p.state,
		TargetIndex: p.targetIndex,
		StartedAt:   p.startedAt,
		Reconnects:  p.reconnects,
		LastError:   p.lastError,
	}
	if !p.connectedAt.IsZero() {
		connected := p.connectedAt
		status.ConnectedAt = &connected
	}
	return status
}

// Status is the bounded operator view of configured destinations and active
// pushes. Endpoints are redacted to scheme://host/*** so stream keys and
// query credentials never leave the process.
type Status struct {
	Enabled                  bool                `json:"enabled"`
	StreamPattern            string              `json:"stream_pattern"`
	MaxDestinationsPerStream int                 `json:"max_destinations_per_stream"`
	RejectedStreams          uint64              `json:"rejected_streams"`
	Destinations             []DestinationStatus `json:"destinations"`
	Pushes                   []PushStatus        `json:"pushes"`
	Truncated                bool                `json:"truncated"`
}

// DestinationStatus is one configured destination's health and activity.
type DestinationStatus struct {
	Name                string     `json:"name"`
	Preset              string     `json:"preset"`
	Protocol            string     `json:"protocol"`
	Endpoint            string     `json:"endpoint"`
	StreamPattern       string     `json:"stream_pattern"`
	Dub                 string     `json:"dub,omitempty"`
	Enabled             bool       `json:"enabled"`
	BackupCount         int        `json:"backup_count"`
	FailoverAfter       int        `json:"failover_after"`
	ActivePushes        int        `json:"active_pushes"`
	ConnectedPushes     int        `json:"connected_pushes"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	Reconnects          uint64     `json:"reconnects"`
	LastError           string     `json:"last_error,omitempty"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty"`
	LastFailureAt       *time.Time `json:"last_failure_at,omitempty"`
}

// PushStatus describes one active destination push.
type PushStatus struct {
	Destination string     `json:"destination"`
	StreamKey   string     `json:"stream_key"`
	Protocol    string     `json:"protocol"`
	Endpoint    string     `json:"endpoint"`
	State       string     `json:"state"`
	TargetIndex int        `json:"target_index"`
	StartedAt   time.Time  `json:"started_at"`
	ConnectedAt *time.Time `json:"connected_at,omitempty"`
	Reconnects  uint64     `json:"reconnects"`
	LastError   string     `json:"last_error,omitempty"`
}

func (m *Manager) status(cfg *config.RestreamConfig, maxPushes int) Status {
	status := Status{
		Enabled:      cfg.Enabled,
		Destinations: make([]DestinationStatus, 0, len(m.destinations)),
		Pushes:       make([]PushStatus, 0),
	}
	if cfg.StreamPattern != "" {
		status.StreamPattern = cfg.StreamPattern
	} else {
		status.StreamPattern = "*"
	}
	status.MaxDestinationsPerStream = m.maxPerStream

	m.mu.Lock()
	status.RejectedStreams = m.rejected
	groups := make([]*streamGroup, 0, len(m.active))
	for _, group := range m.active {
		groups = append(groups, group)
	}
	health := make(map[string]destinationHealth, len(m.health))
	for name, h := range m.health {
		health[name] = *h
	}
	m.mu.Unlock()

	activeByDest := make(map[string]int)
	connectedByDest := make(map[string]int)
	for _, group := range groups {
		for _, p := range group.pushes {
			snapshot := p.snapshot()
			activeByDest[snapshot.Destination]++
			if snapshot.State == pushStateConnected {
				connectedByDest[snapshot.Destination]++
			}
			if len(status.Pushes) < maxPushes {
				status.Pushes = append(status.Pushes, snapshot)
			} else {
				status.Truncated = true
			}
		}
	}
	sort.Slice(status.Pushes, func(i, j int) bool {
		if status.Pushes[i].StreamKey != status.Pushes[j].StreamKey {
			return status.Pushes[i].StreamKey < status.Pushes[j].StreamKey
		}
		return status.Pushes[i].Destination < status.Pushes[j].Destination
	})

	for _, d := range m.destinations {
		h := health[d.name]
		entry := DestinationStatus{
			Name:                d.name,
			Preset:              d.preset,
			Protocol:            d.protocol(),
			Endpoint:            d.redactedEndpoint(),
			StreamPattern:       d.pattern,
			Dub:                 d.dub,
			Enabled:             d.enabled,
			BackupCount:         len(d.backupURLs),
			FailoverAfter:       d.failoverAfter,
			ActivePushes:        activeByDest[d.name],
			ConnectedPushes:     connectedByDest[d.name],
			ConsecutiveFailures: h.consecutiveFailures,
			Reconnects:          h.reconnects,
			LastError:           h.lastError,
		}
		if !h.lastSuccessAt.IsZero() {
			at := h.lastSuccessAt
			entry.LastSuccessAt = &at
		}
		if !h.lastFailureAt.IsZero() {
			at := h.lastFailureAt
			entry.LastFailureAt = &at
		}
		status.Destinations = append(status.Destinations, entry)
	}
	return status
}
