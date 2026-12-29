package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/coder/websocket"
)

const (
	clientQueueDepth = 64
	writeTimeout     = 5 * time.Second
	pingInterval     = 30 * time.Second
	likeRate         = 5.0
	likeBurst        = 10
	maxLikesPerFrame = 10
	frameOverhead    = 512
)

// client is one connected chat viewer. send is never closed: broadcasters use
// non-blocking sends and the writer exits when ctx is cancelled.
type client struct {
	id     string
	name   string
	key    string
	conn   *websocket.Conn
	send   chan []byte
	ctx    context.Context
	cancel context.CancelFunc
	// The buckets are only touched by the client's read loop.
	messages tokenBucket
	likes    tokenBucket
}

// tokenBucket is a single-goroutine rate limiter whose rate and burst may
// change between calls when the configuration reloads.
type tokenBucket struct {
	tokens float64
	last   time.Time
	primed bool
}

func (b *tokenBucket) allow(now time.Time, rate float64, burst int) bool {
	capacity := float64(burst)
	if capacity < 1 {
		capacity = 1
	}
	if !b.primed {
		b.tokens = capacity
		b.last = now
		b.primed = true
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * rate
		b.last = now
	}
	if b.tokens > capacity {
		b.tokens = capacity
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// enqueue offers data to the client's queue without blocking and reports
// whether it was queued.
func (c *client) enqueue(data []byte) bool {
	if data == nil {
		return true
	}
	select {
	case <-c.ctx.Done():
		return false
	default:
	}
	select {
	case c.send <- data:
		return true
	default:
		return false
	}
}

// writeLoop drains the send queue and keeps the connection alive with pings.
func (m *Module) writeLoop(c *client, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case data := <-c.send:
			ctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
			err := c.conn.Write(ctx, websocket.MessageText, data)
			cancel()
			if err != nil {
				c.cancel()
				return
			}
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
			err := c.conn.Ping(ctx)
			cancel()
			if err != nil {
				c.cancel()
				return
			}
		}
	}
}

// readLoop processes client frames until the connection closes.
func (m *Module) readLoop(c *client, r *room) {
	for {
		kind, data, err := c.conn.Read(c.ctx)
		if err != nil {
			return
		}
		if kind != websocket.MessageText {
			m.sendError(c, "frames must be JSON text")
			continue
		}
		var frame clientFrame
		if err := json.Unmarshal(data, &frame); err != nil {
			m.rejected.Add(1)
			m.sendError(c, "invalid JSON frame")
			continue
		}
		switch frame.Type {
		case "message":
			m.handleChatFrame(c, frame.Text)
		case "like":
			m.handleLikeFrame(c, r, frame.Count)
		default:
			m.rejected.Add(1)
			m.sendError(c, "unsupported frame type")
		}
	}
}

func (m *Module) handleChatFrame(c *client, raw string) {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		m.sendError(c, errDisabled.Error())
		return
	}
	now := m.now()
	if !c.messages.allow(now, cfg.RateLimit, cfg.Burst) {
		m.rateLimited.Add(1)
		m.sendError(c, "rate limited; slow down")
		return
	}
	text, ok := cleanText(raw)
	if !ok || text == "" {
		m.rejected.Add(1)
		m.sendError(c, "message must be non-empty UTF-8 text")
		return
	}
	if len(text) > cfg.MaxMessageBytes {
		m.rejected.Add(1)
		m.sendError(c, fmt.Sprintf("message exceeds %d bytes", cfg.MaxMessageBytes))
		return
	}
	if containsBlocked(text, cfg.BlockedWords) {
		m.blocked.Add(1)
		m.sendError(c, "message blocked")
		return
	}
	text, allowed := m.moderate(c.ctx, cfg, c.key, c.name, text)
	if !allowed {
		m.blocked.Add(1)
		m.sendError(c, "message blocked")
		return
	}
	text = m.redact(text)
	msg := Message{ID: newID(messageIDPrefix), StreamKey: c.key, Kind: KindChat, Name: c.name, Text: text, CreatedAt: now.UTC()}
	if err := m.publish(msg, cfg); err != nil {
		m.setLastError(err)
		m.sendError(c, err.Error())
		return
	}
	m.accepted.Add(1)
	m.emitMessage(msg)
}

func (m *Module) handleLikeFrame(c *client, r *room, count int) {
	if count <= 0 {
		count = 1
	}
	if count > maxLikesPerFrame {
		count = maxLikesPerFrame
	}
	if !c.likes.allow(m.now(), likeRate, likeBurst) {
		m.rateLimited.Add(1)
		return
	}
	m.likesTotal.Add(uint64(count))
	m.hub.addLikes(r, uint64(count), m.now())
}

func (m *Module) sendError(c *client, message string) {
	c.enqueue(encodeEvent(map[string]any{"type": "error", "error": message}))
}
