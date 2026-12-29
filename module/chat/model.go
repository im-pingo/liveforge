package chat

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Message kinds. Viewer messages are chat; bot and system messages are posted
// through the management API by external automation or operators.
const (
	KindChat   = "chat"
	KindBot    = "bot"
	KindSystem = "system"
)

const (
	messageIDPrefix      = "msg_"
	clientIDPrefix       = "cl_"
	idBytes              = 8
	maxStreamKeyBytes    = 256
	maxPostedTextBytes   = 4096
	maxProductIDBytes    = 64
	maxProductTitleBytes = 128
	maxProductPriceBytes = 32
	maxProductURLBytes   = 2048
	defaultBotName       = "LiveForge Bot"
)

// Message is one retained chat message.
type Message struct {
	ID        string    `json:"id"`
	StreamKey string    `json:"stream_key"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name,omitempty"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

// Product is the product card pinned to a stream's chat.
type Product struct {
	ID       string    `json:"id,omitempty"`
	Title    string    `json:"title"`
	Price    string    `json:"price,omitempty"`
	URL      string    `json:"url,omitempty"`
	ImageURL string    `json:"image_url,omitempty"`
	PinnedAt time.Time `json:"pinned_at"`
}

// clientFrame is one JSON frame sent by a chat client.
type clientFrame struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Count int    `json:"count"`
}

func newID(prefix string) string {
	var raw [idBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// crypto/rand does not fail on supported platforms; fall back to a
		// time-derived suffix so IDs stay unique enough to index.
		return fmt.Sprintf("%s%016x", prefix, time.Now().UnixNano())
	}
	return prefix + hex.EncodeToString(raw[:])
}

// validStreamKey rejects empty, oversized, whitespace, control-character, and
// dot-segment keys, matching the rules used by watch pages and media URLs.
func validStreamKey(key string) bool {
	if key == "" || len(key) > maxStreamKeyBytes {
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

// cleanText removes control and bidirectional-override characters, folds tabs
// and newlines to spaces, and trims surrounding whitespace. It reports false
// for invalid UTF-8.
func cleanText(raw string) (string, bool) {
	if !utf8.ValidString(raw) {
		return "", false
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r), isBidiControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String()), true
}

func isBidiControl(r rune) bool {
	return (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f
}

// truncateBytes shortens s to at most limit bytes without splitting a rune.
func truncateBytes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

// cleanName returns a display name bounded by limit bytes, or "" when the raw
// value has no printable characters.
func cleanName(raw string, limit int) string {
	name, ok := cleanText(raw)
	if !ok {
		return ""
	}
	return truncateBytes(name, limit)
}

// containsBlocked reports whether text contains any blocked word,
// case-insensitively.
func containsBlocked(text string, words []string) bool {
	if len(words) == 0 {
		return false
	}
	lower := strings.ToLower(text)
	for _, word := range words {
		word = strings.ToLower(strings.TrimSpace(word))
		if word != "" && strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

func validWebURL(raw string) bool {
	if raw == "" {
		return true
	}
	if len(raw) > maxProductURLBytes {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return false
	}
	return parsed.Scheme == "http" || parsed.Scheme == "https"
}

// normalizeProduct validates and cleans a product card supplied through the
// management API.
func normalizeProduct(in Product) (Product, error) {
	out := Product{}
	id, ok := cleanText(in.ID)
	if !ok || len(id) > maxProductIDBytes {
		return out, fmt.Errorf("id must be UTF-8 text of at most %d bytes", maxProductIDBytes)
	}
	title, ok := cleanText(in.Title)
	if !ok || title == "" || len(title) > maxProductTitleBytes {
		return out, fmt.Errorf("title must be non-empty text of at most %d bytes", maxProductTitleBytes)
	}
	price, ok := cleanText(in.Price)
	if !ok || len(price) > maxProductPriceBytes {
		return out, fmt.Errorf("price must be text of at most %d bytes", maxProductPriceBytes)
	}
	link := strings.TrimSpace(in.URL)
	if !validWebURL(link) {
		return out, fmt.Errorf("url must be an absolute http or https URL of at most %d bytes", maxProductURLBytes)
	}
	image := strings.TrimSpace(in.ImageURL)
	if !validWebURL(image) {
		return out, fmt.Errorf("image_url must be an absolute http or https URL of at most %d bytes", maxProductURLBytes)
	}
	out.ID = id
	out.Title = title
	out.Price = price
	out.URL = link
	out.ImageURL = image
	return out, nil
}
