// module/cluster/transport.go
package cluster

import (
	"context"
	"errors"
	"io"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/core"
	"github.com/prometheus/client_golang/prometheus"
)

// ErrCodecMismatch is returned when remote node rejects all offered codecs.
// This error is non-retryable.
var ErrCodecMismatch = errors.New("codec mismatch: remote rejected all offered codecs")

type relayObservationContextKey struct{}

type relayConnectedCallbackKey struct{}

type relayRedactedEndpointKey struct{}

// WithRelayConnectedCallback registers fn to run once a relay transport
// reports a successful connection. Callers outside the cluster module use it
// to observe connection establishment without the relay metrics context.
func WithRelayConnectedCallback(ctx context.Context, fn func()) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, relayConnectedCallbackKey{}, fn)
}

// WithRedactedRelayEndpointLogs marks ctx so relay transports log only the
// scheme and host of the endpoint. External restream targets carry secrets in
// their path, so restream pushes set it before calling a transport.
func WithRedactedRelayEndpointLogs(ctx context.Context) context.Context {
	return context.WithValue(ctx, relayRedactedEndpointKey{}, true)
}

// relayLogEndpoint returns the endpoint suitable for logs under ctx. With
// redacted logging it returns scheme://host/***; otherwise it returns the
// cluster status endpoint form.
func relayLogEndpoint(ctx context.Context, rawURL string) string {
	if redacted, _ := ctx.Value(relayRedactedEndpointKey{}).(bool); redacted {
		return RedactRelayEndpoint(rawURL)
	}
	return statusEndpoint(rawURL)
}

// RedactRelayEndpoint returns scheme://host/*** for rawURL, dropping userinfo,
// path, query, and fragment. It returns the empty string for invalid URLs.
func RedactRelayEndpoint(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/***"
}

type relayObservation struct {
	started      time.Time
	metrics      *RelayMetrics
	bytesTotal   prometheus.Counter
	direction    string
	protocol     string
	connected    atomic.Bool
	firstFlush   atomic.Bool
	pendingBytes atomic.Int64
}

func bindRelayGeneration(ctx context.Context, snapshot core.StreamStartupSnapshot) (context.Context, context.CancelFunc) {
	bound, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-snapshot.GenerationDone:
			cancel()
		case <-bound.Done():
		}
	}()
	return bound, cancel
}

const relayMetricsFlushBytes int64 = 64 * 1024

func observeRelay(ctx context.Context, metrics *RelayMetrics, direction, protocol string) context.Context {
	observation := &relayObservation{
		started:    time.Now(),
		metrics:    metrics,
		bytesTotal: metrics.bytesCounter(direction, protocol),
		direction:  direction,
		protocol:   protocol,
	}
	return context.WithValue(ctx, relayObservationContextKey{}, observation)
}

func recordRelayBytes(ctx context.Context, count int64) {
	if count <= 0 {
		return
	}
	if observation, ok := ctx.Value(relayObservationContextKey{}).(*relayObservation); ok {
		observation.recordBytes(count)
	}
}

func (o *relayObservation) recordBytes(count int64) {
	if o == nil || o.bytesTotal == nil || count <= 0 {
		return
	}
	if o.firstFlush.CompareAndSwap(false, true) {
		o.bytesTotal.Add(float64(count))
		return
	}
	if o.pendingBytes.Add(count) >= relayMetricsFlushBytes {
		o.flushBytes()
	}
}

func (o *relayObservation) flushBytes() {
	if o == nil || o.bytesTotal == nil {
		return
	}
	if pending := o.pendingBytes.Swap(0); pending > 0 {
		o.bytesTotal.Add(float64(pending))
	}
}

func flushRelayBytes(ctx context.Context) {
	if observation, ok := ctx.Value(relayObservationContextKey{}).(*relayObservation); ok {
		observation.flushBytes()
	}
}

func markRelayConnected(ctx context.Context) {
	if fn, ok := ctx.Value(relayConnectedCallbackKey{}).(func()); ok && fn != nil {
		fn()
	}
	observation, ok := ctx.Value(relayObservationContextKey{}).(*relayObservation)
	if !ok || !observation.connected.CompareAndSwap(false, true) {
		return
	}
	observation.metrics.RecordLatency(observation.protocol, time.Since(observation.started).Seconds())
}

func closeOnContextDone(ctx context.Context, closer io.Closer) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = closer.Close()
		case <-done:
		}
	}()
	return func() { close(done) }
}

// RelayTransport is the plugin interface for cluster relay protocols.
// Each protocol (RTMP, SRT, RTSP, RTP) implements this interface and
// registers with the TransportRegistry.
type RelayTransport interface {
	// Scheme returns the URL scheme this transport handles ("rtmp", "srt", "rtsp", "rtp").
	Scheme() string

	// Push connects to a remote node and pushes frames from a local stream.
	// Returns nil on normal termination (stream ended, context cancelled).
	// Returns error on abnormal disconnection (network error, protocol error).
	// Callers use errors.Is(err, ErrCodecMismatch) to detect non-retryable errors.
	Push(ctx context.Context, targetURL string, stream *core.Stream) error

	// Pull connects to a remote node and pulls frames into a local stream.
	// Publisher-bound writes that return false for bitrate limiting are silently dropped.
	// A relay that no longer owns the stream generation stops receiving.
	// Returns nil on normal termination, error on abnormal disconnection.
	Pull(ctx context.Context, sourceURL string, stream *core.Stream) error

	// Close releases any resources held by this transport.
	Close() error
}
