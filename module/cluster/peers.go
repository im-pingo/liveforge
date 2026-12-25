package cluster

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

const (
	peerStatePath  = "/api/v1/cluster/peer/state"
	peerEventsPath = "/api/v1/cluster/peer/ai-events"
	aiEventsPath   = "/api/v1/cluster/ai-events"

	maxPeerResponseBytes = 4 << 20
	// peerEventsBudget leaves room for the response envelope within the cap
	// that requesters enforce.
	peerEventsBudget    = maxPeerResponseBytes - 1024
	maxPeerStateTenants = 256
	maxPeerErrorBytes   = 160

	// Clamps for peer-reported usage, so a buggy or hostile peer cannot
	// overflow admission arithmetic or skew tenant limits arbitrarily.
	maxPeerUsageCount       = 1_000_000
	maxPeerUsageMetric      = 1 << 50
	maxPeerUsageTotalCount  = 1 << 30
	maxPeerUsageTotalMetric = 1 << 60

	defaultAIEventLimit = 100
	maxAIEventLimit     = 500
	maxQueryValueBytes  = 512
)

// PeerState is the body of GET /api/v1/cluster/peer/state: this node's local
// tenant usage, never including usage learned from other peers.
type PeerState struct {
	Node    string                  `json:"node"`
	Time    time.Time               `json:"time"`
	Tenants []core.QuotaTenantUsage `json:"tenants"`
}

// peerAIEvents is the body of GET /api/v1/cluster/peer/ai-events.
// Truncated reports that the response was bounded by the byte budget.
type peerAIEvents struct {
	Node      string         `json:"node"`
	Events    []core.AIEvent `json:"events"`
	Truncated bool           `json:"truncated,omitempty"`
}

type peerTarget struct {
	member string
	scheme string
	host   string
}

type peerRecord struct {
	node        string
	tenants     map[string]core.QuotaUsage
	lastSuccess time.Time
	lastError   string
}

// peerExchange shares quota usage and recent AI events between cluster nodes.
// All peer requests carry cluster.relay_token, and peer endpoints accept only
// that token, so management credentials never travel between nodes.
type peerExchange struct {
	server *core.Server
	client *http.Client
	events *aiEventRing
	now    func() time.Time

	mu          sync.Mutex
	targets     []peerTarget
	targetHosts map[string]struct{}
	records     map[string]*peerRecord

	redactorOnce sync.Once
	redactor     core.TextRedactor

	cancel  context.CancelFunc
	done    chan struct{}
	started atomic.Bool
}

func newPeerExchange(server *core.Server, cfg config.ClusterPeersConfig) *peerExchange {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 2
	p := &peerExchange{
		server: server,
		// Each request is bounded by the current cluster.peers.timeout, so the
		// client itself carries no fixed timeout and the setting stays hot.
		client:  &http.Client{Transport: transport},
		events:  newAIEventRing(cfg.EventBuffer, cfg.MaxEventBytes),
		now:     time.Now,
		records: make(map[string]*peerRecord),
	}
	p.setMembers(cfg.Members)
	return p
}

// setMembers replaces the peer list. Records of removed peers are dropped so
// their usage stops counting immediately.
func (p *peerExchange) setMembers(members []string) {
	targets := make([]peerTarget, 0, len(members))
	keep := make(map[string]struct{}, len(members))
	for _, member := range members {
		target, err := config.ParseClusterPeerMember(member)
		if err != nil {
			continue
		}
		targets = append(targets, peerTarget{member: strings.TrimSpace(member), scheme: target.Scheme, host: target.Host})
		keep[target.Host] = struct{}{}
	}
	p.mu.Lock()
	p.targets = targets
	p.targetHosts = keep
	for host := range p.records {
		if _, ok := keep[host]; !ok {
			delete(p.records, host)
		}
	}
	p.mu.Unlock()
}

func (p *peerExchange) config() config.ClusterPeersConfig {
	return p.server.Config().Cluster.Peers
}

// nodeID labels this node in reports and aggregated events.
func (p *peerExchange) nodeID() string {
	if id := p.config().NodeID; id != "" {
		return id
	}
	if name := p.server.Config().Server.Name; name != "" {
		return name
	}
	return "liveforge"
}

func (p *peerExchange) start() {
	if !p.started.CompareAndSwap(false, true) {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan struct{})
	go p.run(ctx)
}

func (p *peerExchange) stop() {
	if !p.started.Load() || p.cancel == nil {
		return
	}
	p.cancel()
	<-p.done
}

func (p *peerExchange) run(ctx context.Context) {
	defer close(p.done)
	p.syncAll(ctx)
	for {
		interval := p.config().SyncInterval
		if interval <= 0 {
			interval = 5 * time.Second
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		p.syncAll(ctx)
	}
}

// syncAll refreshes every peer's usage concurrently.
func (p *peerExchange) syncAll(ctx context.Context) {
	p.mu.Lock()
	targets := append([]peerTarget(nil), p.targets...)
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, target := range targets {
		wg.Add(1)
		go func(target peerTarget) {
			defer wg.Done()
			p.syncPeer(ctx, target)
		}(target)
	}
	wg.Wait()
}

func (p *peerExchange) syncPeer(ctx context.Context, target peerTarget) {
	var state PeerState
	err := p.getJSON(ctx, target, peerStatePath, nil, &state)
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.targetHosts[target.host]; !ok {
		// The member was removed while the request was in flight.
		return
	}
	record := p.records[target.host]
	if record == nil {
		record = &peerRecord{}
		p.records[target.host] = record
	}
	if err != nil {
		record.lastError = boundPeerError(err)
		return
	}
	tenants := make(map[string]core.QuotaUsage, len(state.Tenants))
	for i, tenant := range state.Tenants {
		if i >= maxPeerStateTenants {
			break
		}
		if tenant.Name == "" || len(tenant.Name) > 64 {
			continue
		}
		tenants[tenant.Name] = sanitizePeerUsage(tenant.Usage)
	}
	record.node = boundString(state.Node, 64)
	record.tenants = tenants
	record.lastSuccess = now
	record.lastError = ""
}

// sanitizePeerUsage bounds values a misbehaving peer might report: negative
// values become zero and absurd values are capped so they cannot overflow
// local admission arithmetic.
func sanitizePeerUsage(usage core.QuotaUsage) core.QuotaUsage {
	usage.Publishers = clampPeerCount(usage.Publishers)
	usage.Subscribers = clampPeerCount(usage.Subscribers)
	usage.AnalyzeSessions = clampPeerCount(usage.AnalyzeSessions)
	usage.VoiceCalls = clampPeerCount(usage.VoiceCalls)
	usage.CaptureBytes = clampPeerMetric(usage.CaptureBytes)
	usage.AnalyzeBytes = clampPeerMetric(usage.AnalyzeBytes)
	usage.VoiceSeconds = clampPeerMetric(usage.VoiceSeconds)
	return usage
}

func clampPeerCount(value int) int {
	return min(max(value, 0), maxPeerUsageCount)
}

func clampPeerMetric(value int64) int64 {
	return min(max(value, 0), maxPeerUsageMetric)
}

// fresh reports whether a record's last success is within stale_after.
func (p *peerExchange) freshLocked(record *peerRecord, now time.Time) bool {
	if record == nil || record.lastSuccess.IsZero() {
		return false
	}
	staleAfter := p.config().StaleAfter
	if staleAfter <= 0 {
		staleAfter = 15 * time.Second
	}
	return now.Sub(record.lastSuccess) <= staleAfter
}

// tenantUsage sums the usage fresh peers reported for a tenant.
func (p *peerExchange) tenantUsage(tenant string) core.QuotaUsage {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	var total core.QuotaUsage
	for _, record := range p.records {
		if !p.freshLocked(record, now) {
			continue
		}
		usage := record.tenants[tenant]
		total.Publishers += usage.Publishers
		total.Subscribers += usage.Subscribers
		total.AnalyzeSessions += usage.AnalyzeSessions
		total.VoiceCalls += usage.VoiceCalls
		total.CaptureBytes += usage.CaptureBytes
		total.AnalyzeBytes += usage.AnalyzeBytes
		total.VoiceSeconds += usage.VoiceSeconds
	}
	total.Publishers = min(total.Publishers, maxPeerUsageTotalCount)
	total.Subscribers = min(total.Subscribers, maxPeerUsageTotalCount)
	total.AnalyzeSessions = min(total.AnalyzeSessions, maxPeerUsageTotalCount)
	total.VoiceCalls = min(total.VoiceCalls, maxPeerUsageTotalCount)
	total.CaptureBytes = min(total.CaptureBytes, maxPeerUsageTotalMetric)
	total.AnalyzeBytes = min(total.AnalyzeBytes, maxPeerUsageTotalMetric)
	total.VoiceSeconds = min(total.VoiceSeconds, maxPeerUsageTotalMetric)
	return total
}

// syncStatus reports each configured peer's freshness in member order.
func (p *peerExchange) syncStatus() []core.ClusterPeerStatus {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]core.ClusterPeerStatus, 0, len(p.targets))
	for _, target := range p.targets {
		status := core.ClusterPeerStatus{Peer: target.host}
		if record := p.records[target.host]; record != nil {
			status.Node = record.node
			status.Fresh = p.freshLocked(record, now)
			status.Error = record.lastError
			if !record.lastSuccess.IsZero() {
				success := record.lastSuccess.UTC()
				status.LastSuccess = &success
			}
		}
		out = append(out, status)
	}
	return out
}

// peerURL builds a peer endpoint URL. Bare host:port members follow the API
// listener's TLS mode, like relay signaling.
func (p *peerExchange) peerURL(target peerTarget, path string, query url.Values) string {
	scheme := target.scheme
	if scheme == "" {
		scheme = peerSignalingScheme(p.server)
	}
	u := url.URL{Scheme: scheme, Host: target.host, Path: path}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return u.String()
}

// requestTimeout returns the current per-request peer timeout.
func (p *peerExchange) requestTimeout() time.Duration {
	if timeout := p.config().Timeout; timeout > 0 {
		return timeout
	}
	return 2 * time.Second
}

func (p *peerExchange) getJSON(ctx context.Context, target peerTarget, path string, query url.Values, out any) error {
	token := p.server.Config().Cluster.RelayToken
	if token == "" {
		return errors.New("cluster.relay_token is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, p.requestTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.peerURL(target, path, query), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("peer request failed: %w", unwrapURLError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxPeerResponseBytes))
		return peerSignalingStatusError(resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPeerResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read peer response: %w", err)
	}
	if len(data) > maxPeerResponseBytes {
		return errors.New("peer response too large")
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errors.New("peer response is not valid JSON")
	}
	return nil
}

// unwrapURLError drops the request URL from transport errors so logs and
// status never repeat peer addresses with query strings.
func unwrapURLError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

func boundPeerError(err error) string {
	return boundString(err.Error(), maxPeerErrorBytes)
}

func boundString(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// authorizedPeer reports whether a request carries the cluster relay token.
// Peer endpoints accept no other credential.
func (p *peerExchange) authorizedPeer(r *http.Request) bool {
	token := p.server.Config().Cluster.RelayToken
	if token == "" {
		return false
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		return false
	}
	got := strings.TrimPrefix(auth, "Bearer ")
	return len(got) == len(token) && subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
}

func (p *peerExchange) rejectPeer(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="liveforge-cluster"`)
	writePeerJSON(w, http.StatusUnauthorized, map[string]string{"error": "cluster relay token required"})
}

// handlePeerState serves this node's local tenant usage to peers.
func (p *peerExchange) handlePeerState(w http.ResponseWriter, r *http.Request) {
	if !p.authorizedPeer(r) {
		p.rejectPeer(w)
		return
	}
	state := PeerState{Node: p.nodeID(), Time: p.now().UTC(), Tenants: []core.QuotaTenantUsage{}}
	if reporter, ok := p.server.ModuleByName("quota").(core.QuotaUsageReporter); ok {
		if usage := reporter.LocalQuotaUsage(); usage != nil {
			state.Tenants = usage
		}
	}
	writePeerJSON(w, http.StatusOK, state)
}

// handlePeerEvents serves this node's recent AI events to peers.
func (p *peerExchange) handlePeerEvents(w http.ResponseWriter, r *http.Request) {
	if !p.authorizedPeer(r) {
		p.rejectPeer(w)
		return
	}
	query, err := parseAIEventQuery(r.URL.Query())
	if err != nil {
		writePeerJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	events, truncated := boundPeerEvents(p.events.recent(query))
	writePeerJSON(w, http.StatusOK, peerAIEvents{Node: p.nodeID(), Events: events, Truncated: truncated})
}

// boundPeerEvents keeps a peer event response within peerEventsBudget. Events
// that fit are kept whole. An event whose payload does not fit keeps its
// metadata with the payload dropped and Truncated set. When even the metadata
// does not fit, the list ends there and truncation is reported.
func boundPeerEvents(events []core.AIEvent) ([]core.AIEvent, bool) {
	out := make([]core.AIEvent, 0, len(events))
	used := 0
	truncated := false
	for _, event := range events {
		size, ok := encodedEventSize(event)
		if !ok || used+size > peerEventsBudget {
			if len(event.Extra) > 0 || !ok {
				event.Extra = nil
				event.Truncated = true
				size, ok = encodedEventSize(event)
			}
			if !ok || used+size > peerEventsBudget {
				truncated = true
				break
			}
			truncated = true
		}
		out = append(out, event)
		used += size
	}
	return out, truncated
}

// encodedEventSize returns the encoded size of one event in the response
// array, including its separator.
func encodedEventSize(event core.AIEvent) (int, bool) {
	data, err := json.Marshal(event)
	if err != nil {
		return 0, false
	}
	return len(data) + 1, true
}

// handleAIEvents serves the merged cluster view to operators.
func (p *peerExchange) handleAIEvents(w http.ResponseWriter, r *http.Request) {
	query, err := parseAIEventQuery(r.URL.Query())
	if err != nil {
		writePeerJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	list := p.aggregate(r.Context(), query)
	writePeerJSON(w, http.StatusOK, list)
}

// aggregate merges local events with every peer's recent events, newest
// first. Peer failures are reported per node and never fail the listing.
func (p *peerExchange) aggregate(ctx context.Context, query core.ClusterAIEventQuery) core.ClusterAIEventList {
	local := p.events.recent(query)
	list := core.ClusterAIEventList{
		Events: make([]core.AIEvent, 0, len(local)),
		Nodes:  []core.AIEventSource{{Node: p.nodeID(), Local: true, OK: true, Events: len(local)}},
	}
	list.Events = append(list.Events, local...)

	p.mu.Lock()
	targets := append([]peerTarget(nil), p.targets...)
	p.mu.Unlock()
	values := url.Values{"limit": {strconv.Itoa(query.Limit)}}
	if query.StreamKey != "" {
		values.Set("stream_key", query.StreamKey)
	}
	if query.Event != "" {
		values.Set("event", query.Event)
	}
	type result struct {
		source    core.AIEventSource
		events    []core.AIEvent
		truncated bool
	}
	results := make([]result, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func(i int, target peerTarget) {
			defer wg.Done()
			var body peerAIEvents
			source := core.AIEventSource{Peer: target.host}
			if err := p.getJSON(ctx, target, peerEventsPath, values, &body); err != nil {
				source.Error = boundPeerError(err)
				results[i] = result{source: source}
				return
			}
			node := boundString(body.Node, 64)
			events := make([]core.AIEvent, 0, min(len(body.Events), query.Limit))
			for _, event := range body.Events {
				if len(events) >= query.Limit {
					break
				}
				event.Node = node
				events = append(events, event)
			}
			source.Node, source.OK, source.Events = node, true, len(events)
			results[i] = result{source: source, events: events, truncated: body.Truncated}
		}(i, target)
	}
	wg.Wait()
	peerTruncated := false
	for _, r := range results {
		list.Nodes = append(list.Nodes, r.source)
		list.Events = append(list.Events, r.events...)
		peerTruncated = peerTruncated || r.truncated
	}
	sort.SliceStable(list.Events, func(i, j int) bool {
		if !list.Events[i].Time.Equal(list.Events[j].Time) {
			return list.Events[i].Time.After(list.Events[j].Time)
		}
		if list.Events[i].Node != list.Events[j].Node {
			return list.Events[i].Node < list.Events[j].Node
		}
		return list.Events[i].Seq > list.Events[j].Seq
	})
	if len(list.Events) > query.Limit {
		list.Events = list.Events[:query.Limit]
		list.Truncated = true
	}
	if peerTruncated {
		list.Truncated = true
	}
	return list
}

func parseAIEventQuery(values url.Values) (core.ClusterAIEventQuery, error) {
	query := core.ClusterAIEventQuery{Limit: defaultAIEventLimit}
	if raw := values.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > maxAIEventLimit {
			return query, fmt.Errorf("limit must be between 1 and %d", maxAIEventLimit)
		}
		query.Limit = limit
	}
	query.StreamKey = values.Get("stream_key")
	if len(query.StreamKey) > maxQueryValueBytes {
		return query, errors.New("stream_key is too long")
	}
	query.Event = values.Get("event")
	if query.Event != "" && !knownAIEventName(query.Event) {
		return query, errors.New("event must be on_analysis, on_moderation, on_alarm, on_alarm_enriched, or on_aigc")
	}
	return query, nil
}

func knownAIEventName(name string) bool {
	for _, known := range aiEventNames {
		if known == name {
			return true
		}
	}
	return false
}

// textRedactor resolves the privacy module lazily; it may register after the
// cluster module.
func (p *peerExchange) textRedactor() core.TextRedactor {
	p.redactorOnce.Do(func() {
		if redactor, ok := p.server.ModuleByName("privacy").(core.TextRedactor); ok {
			p.redactor = redactor
		}
	})
	return p.redactor
}

// recordHook returns the async hook that records one AI event type.
func (p *peerExchange) recordHook(event core.EventType, name string) core.HookRegistration {
	return core.HookRegistration{
		Event:    event,
		Mode:     core.HookAsync,
		Priority: 95,
		Consumer: "cluster-ai-events",
		Handler: func(ctx *core.EventContext) error {
			if ctx == nil {
				return nil
			}
			var extra map[string]any
			if len(ctx.Extra) > 0 {
				extra, _ = redactEventValue(p.textRedactor(), ctx.Extra).(map[string]any)
			}
			p.events.add(p.nodeID(), name, ctx.StreamKey, p.now(), extra)
			return nil
		},
	}
}

func (p *peerExchange) hooks() []core.HookRegistration {
	if p.events == nil {
		return nil
	}
	hooks := make([]core.HookRegistration, 0, len(aiEventNames))
	for event, name := range aiEventNames {
		hooks = append(hooks, p.recordHook(event, name))
	}
	return hooks
}

func writePeerJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Debug("peer response write failed", "module", "cluster", "error", err)
	}
}
