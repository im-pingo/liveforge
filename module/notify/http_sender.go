package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/im-pingo/liveforge/config"
	"github.com/im-pingo/liveforge/core"
)

// NotifyPayload is the JSON body sent to webhook endpoints.
type NotifyPayload struct {
	Event      string         `json:"event"`
	StreamKey  string         `json:"stream_key"`
	Protocol   string         `json:"protocol,omitempty"`
	RemoteAddr string         `json:"remote_addr,omitempty"`
	Timestamp  int64          `json:"timestamp"`
	Extra      map[string]any `json:"extra,omitempty"`
}

// BuildPayload creates a NotifyPayload from an event name and context.
func BuildPayload(eventName string, ctx *core.EventContext) *NotifyPayload {
	return &NotifyPayload{
		Event:      eventName,
		StreamKey:  ctx.StreamKey,
		Protocol:   ctx.Protocol,
		RemoteAddr: ctx.RemoteAddr,
		Timestamp:  time.Now().Unix(),
		Extra:      ctx.Extra,
	}
}

// HTTPSender delivers webhook notifications to configured endpoints.
type HTTPSender struct {
	mu         sync.RWMutex
	endpoints  []config.NotifyEndpointConfig
	client     *http.Client
	queue      chan *NotifyPayload
	done       chan struct{}
	workerDone chan struct{}
	stateMu    sync.Mutex
	started    bool
	stopping   bool
}

// NewHTTPSender creates a new HTTP webhook sender.
func NewHTTPSender(endpoints []config.NotifyEndpointConfig) *HTTPSender {
	return &HTTPSender{
		endpoints:  endpoints,
		client:     &http.Client{Timeout: 5 * time.Second},
		queue:      make(chan *NotifyPayload, 1024),
		done:       make(chan struct{}),
		workerDone: make(chan struct{}),
	}
}

// Start begins the worker goroutine that drains the queue.
func (s *HTTPSender) Start() {
	s.stateMu.Lock()
	if s.started || s.stopping {
		s.stateMu.Unlock()
		return
	}
	s.started = true
	s.stateMu.Unlock()
	go s.worker()
}

// Stop signals the worker to exit and waits for drain.
func (s *HTTPSender) Stop() {
	s.StopWithTimeout(0)
}

// StopWithTimeout signals the worker, drains events admitted before the stop,
// and waits up to timeout. A non-positive timeout waits without a deadline.
func (s *HTTPSender) StopWithTimeout(timeout time.Duration) bool {
	s.stateMu.Lock()
	if !s.stopping {
		s.stopping = true
		close(s.done)
		if !s.started {
			close(s.workerDone)
		}
	}
	workerDone := s.workerDone
	s.stateMu.Unlock()

	if timeout <= 0 {
		<-workerDone
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-workerDone:
		return true
	case <-timer.C:
		return false
	}
}

// Send enqueues a payload for delivery. Non-blocking; drops if queue is full.
func (s *HTTPSender) Send(p *NotifyPayload) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.stopping {
		return
	}
	select {
	case s.queue <- p:
	default:
		slog.Warn("queue full, dropping event", "module", "notify", "event", p.Event, "stream", p.StreamKey)
	}
}

func (s *HTTPSender) worker() {
	defer close(s.workerDone)
	for {
		select {
		case p := <-s.queue:
			s.deliver(p)
		case <-s.done:
			// Drain remaining
			for {
				select {
				case p := <-s.queue:
					s.deliver(p)
				default:
					return
				}
			}
		}
	}
}

func (s *HTTPSender) deliver(p *NotifyPayload) {
	s.mu.RLock()
	endpoints := append([]config.NotifyEndpointConfig(nil), s.endpoints...)
	s.mu.RUnlock()
	for _, ep := range endpoints {
		if !matchEvent(ep.Events, p.Event) {
			continue
		}

		timeout := ep.Timeout
		if timeout <= 0 {
			timeout = defaultWebhookTimeout
		}
		client := &http.Client{Timeout: timeout}

		retries := ep.Retry
		if retries <= 0 {
			retries = 1
		}

		s.deliverToEndpoint(client, ep, p, retries)
	}
}

// UpdateEndpoints publishes a copied endpoint list for subsequent deliveries.
func (s *HTTPSender) UpdateEndpoints(endpoints []config.NotifyEndpointConfig) {
	s.mu.Lock()
	s.endpoints = append([]config.NotifyEndpointConfig(nil), endpoints...)
	s.mu.Unlock()
}

// Endpoints returns a copy of the active webhook policy.
func (s *HTTPSender) Endpoints() []config.NotifyEndpointConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]config.NotifyEndpointConfig(nil), s.endpoints...)
}

func (s *HTTPSender) deliverToEndpoint(client *http.Client, ep config.NotifyEndpointConfig, p *NotifyPayload, retries int) {
	logTarget := webhookLogTarget(ep.URL)
	for attempt := 0; attempt < retries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<uint(attempt-1)) * time.Second
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
			time.Sleep(backoff)
		}

		result := deliverWebhookAttempt(context.Background(), client, ep, p, time.Now())
		switch {
		case errors.Is(result.Err, errUnsupportedWebhookFormat), errors.Is(result.Err, errInvalidWebhookURL):
			slog.Error("request error", "module", "notify", "endpoint", logTarget, "reason", result.Err.Error())
			return
		case result.Err != nil:
			slog.Warn("POST failed", "module", "notify", "endpoint", logTarget, "attempt", attempt+1, "max_retries", retries, "reason", "delivery failed")
		case result.delivered():
			return
		case result.PlatformError != "":
			slog.Warn("POST rejected by webhook platform", "module", "notify", "endpoint", logTarget, "attempt", attempt+1, "max_retries", retries, "status", result.Status, "reason", result.PlatformError)
		default:
			slog.Warn("POST unexpected status", "module", "notify", "endpoint", logTarget, "attempt", attempt+1, "max_retries", retries, "status", result.Status)
		}
	}
}

func webhookLogTarget(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "invalid"
	}
	return parsed.Scheme + "://" + parsed.Host
}

// optInEvents are high-volume events delivered only to subscribers that list
// them explicitly; an empty event filter does not include them.
var optInEvents = map[string]bool{"on_chat_message": true}

// matchEvent checks if the payload event matches the endpoint's event filter.
// An empty filter matches every event except the opt-in events.
// Empty filter means all events match.
func matchEvent(filter []string, event string) bool {
	if len(filter) == 0 {
		return !optInEvents[event]
	}
	for _, e := range filter {
		if e == event {
			return true
		}
	}
	return false
}

// computeHMAC returns the hex-encoded HMAC-SHA256 of data using the given secret.
func computeHMAC(data []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}
