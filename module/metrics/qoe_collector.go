package metrics

import (
	"sort"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/prometheus/client_golang/prometheus"
)

// qoeWindow is the lookback used for the windowed QoE gauges. Alerts and the
// Grafana dashboard read these gauges against the lifetime *_total counters.
const qoeWindow = 15 * time.Minute

type qoeTenantTotals struct {
	reports         float64
	cmcdReports     float64
	sessions        float64
	firstFrames     float64
	stalls          float64
	errors          float64
	watchMs         float64
	rebufferMs      float64
	startupMs       float64
	startupSamples  float64
	active          float64
	uniqueViewers   float64
	windowFirst     float64
	windowSessions  float64
	windowStartupMs float64
	windowStartup   float64
	windowRebuffer  float64
	windowWatchMs   float64
	windowLatencyMs float64
	windowLatency   float64
}

// QoECollector exports viewer quality (QoE) aggregates from the server QoE
// store. Tenant-level counters and windowed gauges are always exported with a
// bounded tenant label; per-stream series require metrics.stream_detail and
// honor stream_detail_limit and stream_detail_allowlist.
type QoECollector struct {
	server                *core.Server
	streamDetail          bool
	streamDetailLimit     int
	streamDetailAllowlist map[string]struct{}

	reportsTotal         *prometheus.Desc
	cmcdReportsTotal     *prometheus.Desc
	sessionsTotal        *prometheus.Desc
	firstFramesTotal     *prometheus.Desc
	stallsTotal          *prometheus.Desc
	errorsTotal          *prometheus.Desc
	watchMsTotal         *prometheus.Desc
	rebufferMsTotal      *prometheus.Desc
	startupMsTotal       *prometheus.Desc
	startupSamplesTotal  *prometheus.Desc
	windowActiveSessions *prometheus.Desc
	windowUniqueViewers  *prometheus.Desc
	windowFirstFrameRate *prometheus.Desc
	windowStartupMsAvg   *prometheus.Desc
	windowRebufferRatio  *prometheus.Desc
	windowLatencyMsAvg   *prometheus.Desc

	streamActiveSessions *prometheus.Desc
	streamUniqueViewers  *prometheus.Desc
	streamRebufferRatio  *prometheus.Desc
	streamStartupMsAvg   *prometheus.Desc
	streamErrors         *prometheus.Desc
}

// NewQoECollector creates a Prometheus collector for the server QoE store.
func NewQoECollector(s *core.Server) *QoECollector {
	cfg := s.Config().Metrics
	allowlist := make(map[string]struct{}, len(cfg.StreamDetailAllowlist))
	for _, key := range cfg.StreamDetailAllowlist {
		if key != "" {
			allowlist[key] = struct{}{}
		}
	}
	tenantLabels := []string{"tenant"}
	streamLabels := []string{"stream_key", "tenant"}
	desc := func(sub, name, help string, labels []string) *prometheus.Desc {
		return prometheus.NewDesc(prometheus.BuildFQName("liveforge", sub, name), help, labels, nil)
	}
	return &QoECollector{
		server:                s,
		streamDetail:          cfg.StreamDetail,
		streamDetailLimit:     cfg.StreamDetailLimit,
		streamDetailAllowlist: allowlist,

		reportsTotal:         desc("qoe", "reports_total", "Total QoE reports (JSON beacons and CMCD requests) accepted.", tenantLabels),
		cmcdReportsTotal:     desc("qoe", "cmcd_reports_total", "Total CMCD requests folded into QoE aggregates.", tenantLabels),
		sessionsTotal:        desc("qoe", "sessions_total", "Total viewer sessions seen.", tenantLabels),
		firstFramesTotal:     desc("qoe", "first_frames_total", "Total viewer sessions that reached first frame.", tenantLabels),
		stallsTotal:          desc("qoe", "stalls_total", "Total rebuffer stalls reported by viewers.", tenantLabels),
		errorsTotal:          desc("qoe", "errors_total", "Total playback errors reported by viewers.", tenantLabels),
		watchMsTotal:         desc("qoe", "watch_ms_total", "Total watched milliseconds reported by viewers.", tenantLabels),
		rebufferMsTotal:      desc("qoe", "rebuffer_ms_total", "Total rebuffer milliseconds reported by viewers.", tenantLabels),
		startupMsTotal:       desc("qoe", "startup_ms_total", "Sum of viewer startup milliseconds samples.", tenantLabels),
		startupSamplesTotal:  desc("qoe", "startup_samples_total", "Number of viewer startup samples.", tenantLabels),
		windowActiveSessions: desc("qoe", "window_active_sessions", "Viewer sessions active during the recent QoE window.", tenantLabels),
		windowUniqueViewers:  desc("qoe", "window_unique_viewers", "Distinct viewer sessions seen in the recent QoE window.", tenantLabels),
		windowFirstFrameRate: desc("qoe", "window_first_frame_rate", "Fraction of viewer sessions that reached first frame in the recent QoE window.", tenantLabels),
		windowStartupMsAvg:   desc("qoe", "window_startup_ms_avg", "Average viewer startup milliseconds in the recent QoE window.", tenantLabels),
		windowRebufferRatio:  desc("qoe", "window_rebuffer_ratio", "Rebuffer milliseconds divided by watch plus rebuffer milliseconds in the recent QoE window.", tenantLabels),
		windowLatencyMsAvg:   desc("qoe", "window_latency_ms_avg", "Average viewer latency milliseconds in the recent QoE window.", tenantLabels),

		streamActiveSessions: desc("stream_qoe", "active_sessions", "Active viewer sessions for a stream in the recent QoE window.", streamLabels),
		streamUniqueViewers:  desc("stream_qoe", "unique_viewers", "Distinct viewer sessions for a stream in the recent QoE window.", streamLabels),
		streamRebufferRatio:  desc("stream_qoe", "rebuffer_ratio", "Rebuffer ratio for a stream in the recent QoE window.", streamLabels),
		streamStartupMsAvg:   desc("stream_qoe", "startup_ms_avg", "Average viewer startup milliseconds for a stream in the recent QoE window.", streamLabels),
		streamErrors:         desc("stream_qoe", "errors", "Playback errors for a stream in the recent QoE window.", streamLabels),
	}
}

// Describe sends metric descriptors to the channel.
func (c *QoECollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.reportsTotal
	ch <- c.cmcdReportsTotal
	ch <- c.sessionsTotal
	ch <- c.firstFramesTotal
	ch <- c.stallsTotal
	ch <- c.errorsTotal
	ch <- c.watchMsTotal
	ch <- c.rebufferMsTotal
	ch <- c.startupMsTotal
	ch <- c.startupSamplesTotal
	ch <- c.windowActiveSessions
	ch <- c.windowUniqueViewers
	ch <- c.windowFirstFrameRate
	ch <- c.windowStartupMsAvg
	ch <- c.windowRebufferRatio
	ch <- c.windowLatencyMsAvg
	ch <- c.streamActiveSessions
	ch <- c.streamUniqueViewers
	ch <- c.streamRebufferRatio
	ch <- c.streamStartupMsAvg
	ch <- c.streamErrors
}

// Collect gathers the current QoE aggregates.
func (c *QoECollector) Collect(ch chan<- prometheus.Metric) {
	store := c.server.QoE()
	if store == nil {
		return
	}
	now := time.Now()
	lifetime := store.Summary()
	window := store.SummaryRange(now.Add(-qoeWindow), now)

	tenants := make(map[string]*qoeTenantTotals)
	totalsFor := func(tenant string) *qoeTenantTotals {
		totals := tenants[tenant]
		if totals == nil {
			totals = &qoeTenantTotals{}
			tenants[tenant] = totals
		}
		return totals
	}
	for _, item := range lifetime.Streams {
		totals := totalsFor(c.server.StreamTenant(item.StreamKey))
		totals.reports += float64(item.Reports)
		totals.cmcdReports += float64(item.CMCDReports)
		totals.sessions += float64(item.Sessions)
		totals.firstFrames += float64(item.FirstFrames)
		totals.stalls += float64(item.StallCount)
		totals.errors += float64(item.Errors)
		totals.watchMs += float64(item.WatchMsTotal)
		totals.rebufferMs += float64(item.RebufferMsTotal)
		totals.startupMs += float64(item.StartupMsTotal)
		totals.startupSamples += float64(item.StartupSamples)
	}
	for _, item := range window.Streams {
		totals := totalsFor(c.server.StreamTenant(item.StreamKey))
		totals.active += float64(item.ActiveSessions)
		totals.uniqueViewers += float64(item.UniqueViewers)
		totals.windowFirst += float64(item.FirstFrames)
		totals.windowSessions += float64(item.Sessions)
		totals.windowStartupMs += float64(item.StartupMsTotal)
		totals.windowStartup += float64(item.StartupSamples)
		totals.windowRebuffer += float64(item.RebufferMsTotal)
		totals.windowWatchMs += float64(item.WatchMsTotal)
		totals.windowLatencyMs += float64(item.LatencyMsTotal)
		totals.windowLatency += float64(item.LatencySamples)
	}

	names := make([]string, 0, len(tenants))
	for name := range tenants {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		totals := tenants[name]
		ch <- prometheus.MustNewConstMetric(c.reportsTotal, prometheus.CounterValue, totals.reports, name)
		ch <- prometheus.MustNewConstMetric(c.cmcdReportsTotal, prometheus.CounterValue, totals.cmcdReports, name)
		ch <- prometheus.MustNewConstMetric(c.sessionsTotal, prometheus.CounterValue, totals.sessions, name)
		ch <- prometheus.MustNewConstMetric(c.firstFramesTotal, prometheus.CounterValue, totals.firstFrames, name)
		ch <- prometheus.MustNewConstMetric(c.stallsTotal, prometheus.CounterValue, totals.stalls, name)
		ch <- prometheus.MustNewConstMetric(c.errorsTotal, prometheus.CounterValue, totals.errors, name)
		ch <- prometheus.MustNewConstMetric(c.watchMsTotal, prometheus.CounterValue, totals.watchMs, name)
		ch <- prometheus.MustNewConstMetric(c.rebufferMsTotal, prometheus.CounterValue, totals.rebufferMs, name)
		ch <- prometheus.MustNewConstMetric(c.startupMsTotal, prometheus.CounterValue, totals.startupMs, name)
		ch <- prometheus.MustNewConstMetric(c.startupSamplesTotal, prometheus.CounterValue, totals.startupSamples, name)
		ch <- prometheus.MustNewConstMetric(c.windowActiveSessions, prometheus.GaugeValue, totals.active, name)
		ch <- prometheus.MustNewConstMetric(c.windowUniqueViewers, prometheus.GaugeValue, totals.uniqueViewers, name)
		ch <- prometheus.MustNewConstMetric(c.windowFirstFrameRate, prometheus.GaugeValue, ratio(totals.windowFirst, totals.windowSessions), name)
		ch <- prometheus.MustNewConstMetric(c.windowStartupMsAvg, prometheus.GaugeValue, ratio(totals.windowStartupMs, totals.windowStartup), name)
		ch <- prometheus.MustNewConstMetric(c.windowRebufferRatio, prometheus.GaugeValue, ratio(totals.windowRebuffer, totals.windowWatchMs+totals.windowRebuffer), name)
		ch <- prometheus.MustNewConstMetric(c.windowLatencyMsAvg, prometheus.GaugeValue, ratio(totals.windowLatencyMs, totals.windowLatency), name)
	}

	if !c.streamDetail || c.streamDetailLimit <= 0 {
		return
	}
	emitted := 0
	for _, item := range window.Streams {
		if len(c.streamDetailAllowlist) > 0 {
			if _, ok := c.streamDetailAllowlist[item.StreamKey]; !ok {
				continue
			}
		}
		tenant := c.server.StreamTenant(item.StreamKey)
		ch <- prometheus.MustNewConstMetric(c.streamActiveSessions, prometheus.GaugeValue, float64(item.ActiveSessions), item.StreamKey, tenant)
		ch <- prometheus.MustNewConstMetric(c.streamUniqueViewers, prometheus.GaugeValue, float64(item.UniqueViewers), item.StreamKey, tenant)
		ch <- prometheus.MustNewConstMetric(c.streamRebufferRatio, prometheus.GaugeValue, item.RebufferRatio, item.StreamKey, tenant)
		ch <- prometheus.MustNewConstMetric(c.streamStartupMsAvg, prometheus.GaugeValue, item.StartupMsAvg, item.StreamKey, tenant)
		ch <- prometheus.MustNewConstMetric(c.streamErrors, prometheus.GaugeValue, float64(item.Errors), item.StreamKey, tenant)
		emitted++
		if emitted == c.streamDetailLimit {
			break
		}
	}
}

func ratio(numerator, denominator float64) float64 {
	if denominator <= 0 {
		return 0
	}
	return numerator / denominator
}
