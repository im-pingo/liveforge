package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

// AuditSIEMStatus reports the state of the optional syslog forwarding sink.
type AuditSIEMStatus struct {
	Enabled   bool   `json:"enabled"`
	Network   string `json:"network,omitempty"`
	Address   string `json:"address,omitempty"`
	Format    string `json:"format,omitempty"`
	Healthy   bool   `json:"healthy"`
	Sent      uint64 `json:"sent_total"`
	Failed    uint64 `json:"failed_total"`
	Dropped   uint64 `json:"dropped_total"`
	LastError string `json:"last_error,omitempty"`
}

// siemExporter forwards audit entries to a syslog collector without blocking
// the request path. Events are dropped when the bounded queue is full.
type siemExporter struct {
	cfg    config.AuditSIEMConfig
	queue  chan []byte
	stop   chan struct{}
	done   chan struct{}
	closed atomic.Bool

	sent    atomic.Uint64
	failed  atomic.Uint64
	dropped atomic.Uint64

	connMu sync.Mutex
	conn   net.Conn

	stateMu   sync.Mutex
	healthy   bool
	lastError string
}

func newSIEMExporter(cfg config.AuditSIEMConfig) (*siemExporter, error) {
	if err := config.ValidateAuditSIEMConfig(cfg); err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, errors.New("audit SIEM export is disabled")
	}
	e := &siemExporter{
		cfg:     cfg,
		queue:   make(chan []byte, cfg.QueueSize),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
		healthy: true,
	}
	go e.run()
	return e, nil
}

func (e *siemExporter) run() {
	defer close(e.done)
	for {
		select {
		case payload := <-e.queue:
			e.deliver(payload)
		case <-e.stop:
			return
		}
	}
}

func (e *siemExporter) deliver(payload []byte) {
	data := payload
	if e.cfg.Network == "tcp" {
		data = make([]byte, 0, len(payload)+1)
		data = append(data, payload...)
		data = append(data, '\n')
	}
	for attempt := 0; ; attempt++ {
		conn, err := e.dial()
		if err == nil {
			_ = conn.SetWriteDeadline(time.Now().Add(e.cfg.Timeout))
			_, err = conn.Write(data)
		}
		if err == nil {
			e.sent.Add(1)
			e.markHealthy()
			return
		}
		e.dropConn()
		if attempt == 0 && e.cfg.Network == "tcp" && !e.closed.Load() {
			continue
		}
		e.failed.Add(1)
		e.markFailed(err)
		return
	}
}

func (e *siemExporter) dial() (net.Conn, error) {
	e.connMu.Lock()
	defer e.connMu.Unlock()
	if e.conn != nil {
		return e.conn, nil
	}
	conn, err := net.DialTimeout(e.cfg.Network, e.cfg.Address, e.cfg.Timeout)
	if err != nil {
		return nil, err
	}
	e.conn = conn
	return conn, nil
}

func (e *siemExporter) dropConn() {
	e.connMu.Lock()
	conn := e.conn
	e.conn = nil
	e.connMu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (e *siemExporter) markHealthy() {
	e.stateMu.Lock()
	e.healthy = true
	e.lastError = ""
	e.stateMu.Unlock()
}

func (e *siemExporter) markFailed(err error) {
	message := sanitizeAuditText(err.Error(), 256)
	e.stateMu.Lock()
	wasHealthy := e.healthy
	e.healthy = false
	e.lastError = message
	e.stateMu.Unlock()
	if wasHealthy {
		slog.Warn("audit SIEM export failed", "network", e.cfg.Network, "address", e.cfg.Address, "error", message)
	}
}

func (e *siemExporter) enqueue(entry AuditEntry) {
	if e.closed.Load() {
		return
	}
	payload, err := formatAuditSIEM(e.cfg.Format, entry)
	if err != nil {
		e.dropped.Add(1)
		e.markFailed(err)
		return
	}
	select {
	case e.queue <- payload:
	default:
		e.dropped.Add(1)
	}
}

func (e *siemExporter) close() error {
	if !e.closed.CompareAndSwap(false, true) {
		return nil
	}
	close(e.stop)
	e.dropConn()
	<-e.done
	return nil
}

func (e *siemExporter) status() AuditSIEMStatus {
	if e.closed.Load() {
		return AuditSIEMStatus{Enabled: false, Healthy: true}
	}
	e.stateMu.Lock()
	healthy, lastError := e.healthy, e.lastError
	e.stateMu.Unlock()
	return AuditSIEMStatus{
		Enabled:   true,
		Network:   e.cfg.Network,
		Address:   e.cfg.Address,
		Format:    e.cfg.Format,
		Healthy:   healthy,
		Sent:      e.sent.Load(),
		Failed:    e.failed.Load(),
		Dropped:   e.dropped.Load(),
		LastError: lastError,
	}
}

func formatAuditSIEM(format string, entry AuditEntry) ([]byte, error) {
	switch format {
	case "json":
		return json.Marshal(entry)
	case "cef":
		return []byte(formatAuditCEF(entry)), nil
	default:
		return nil, fmt.Errorf("unsupported audit SIEM format %q", format)
	}
}

// formatAuditCEF renders one audit entry as an ArcSight Common Event Format
// line. Pipe characters in the header and equals signs in the extension are
// escaped so collector parsers see the fixed field layout.
func formatAuditCEF(entry AuditEntry) string {
	severity := 5
	switch strings.ToLower(entry.Result) {
	case "success", "allowed":
		severity = 3
	case "denied":
		severity = 6
	case "failure", "failed", "error":
		severity = 7
	}
	action := cefHeaderValue(entry.Action)
	version := cefHeaderValue(core.Version)
	if version == "" {
		version = "0"
	}
	var builder strings.Builder
	builder.WriteString("CEF:0|LiveForge|LiveForge|")
	builder.WriteString(version)
	builder.WriteByte('|')
	builder.WriteString(action)
	builder.WriteByte('|')
	builder.WriteString(action)
	builder.WriteByte('|')
	builder.WriteString(strconv.Itoa(severity))
	builder.WriteString("|rt=")
	builder.WriteString(strconv.FormatInt(entry.Time.UnixMilli(), 10))

	writeExt := func(key, value string) {
		if value == "" {
			return
		}
		builder.WriteByte(' ')
		builder.WriteString(key)
		builder.WriteByte('=')
		builder.WriteString(cefExtensionValue(value))
	}
	writeExt("suser", entry.Principal)
	writeExt("cs1Label", "role")
	writeExt("cs1", entry.Role)
	if entry.Tenant != "" {
		writeExt("cs2Label", "tenant")
		writeExt("cs2", entry.Tenant)
	}
	writeExt("cs3Label", "requestId")
	writeExt("cs3", entry.RequestID)
	writeExt("cs4Label", "resource")
	writeExt("cs4", entry.Resource)
	if host := remoteHost(entry.RemoteAddr); host != "" {
		writeExt("src", host)
	}
	writeExt("outcome", entry.Result)
	writeExt("msg", entry.Action)
	if len(entry.Metadata) > 0 {
		keys := make([]string, 0, len(entry.Metadata))
		for key := range entry.Metadata {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		pairs := make(map[string]string, len(keys))
		for _, key := range keys {
			pairs[key] = entry.Metadata[key]
		}
		if encoded, err := json.Marshal(pairs); err == nil {
			writeExt("cs5Label", "metadata")
			writeExt("cs5", string(encoded))
		}
	}
	return builder.String()
}

func cefHeaderValue(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, "|", `\|`)
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	return value
}

func cefExtensionValue(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, "=", `\=`)
	value = strings.ReplaceAll(value, "\n", `\n`)
	value = strings.ReplaceAll(value, "\r", `\r`)
	return value
}

func remoteHost(address string) string {
	if address == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	return address
}
