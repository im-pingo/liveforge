package chat

import (
	"strings"
	"testing"
	"time"
)

func TestValidStreamKey(t *testing.T) {
	valid := []string{"live/demo", "a", "app/room-1/cam_2"}
	for _, key := range valid {
		if !validStreamKey(key) {
			t.Fatalf("validStreamKey(%q) = false", key)
		}
	}
	invalid := []string{"", "/live", "live/", "live//demo", "live/./demo", "live/../demo", "live demo", "live\tdemo", strings.Repeat("a", maxStreamKeyBytes+1)}
	for _, key := range invalid {
		if validStreamKey(key) {
			t.Fatalf("validStreamKey(%q) = true", key)
		}
	}
}

func TestCleanTextRemovesControlAndBidiCharacters(t *testing.T) {
	got, ok := cleanText("  hello\x00\tworld\u202e!\r\n ")
	if !ok || got != "hello world!" {
		t.Fatalf("cleanText = %q, %v", got, ok)
	}
	if _, ok := cleanText("bad\xffutf8"); ok {
		t.Fatal("cleanText accepted invalid UTF-8")
	}
	if got, ok := cleanText("   \n\t  "); !ok || got != "" {
		t.Fatalf("whitespace cleanText = %q, %v", got, ok)
	}
}

func TestTruncateBytesKeepsRuneBoundaries(t *testing.T) {
	if got := truncateBytes("héllo", 2); got != "h" {
		t.Fatalf("truncateBytes = %q", got)
	}
	if got := truncateBytes("hello", 10); got != "hello" {
		t.Fatalf("truncateBytes = %q", got)
	}
	if got := truncateBytes("hello", 0); got != "" {
		t.Fatalf("truncateBytes zero = %q", got)
	}
	if got := cleanName("  Alice\x07 Smith  ", 5); got != "Alice" {
		t.Fatalf("cleanName = %q", got)
	}
}

func TestContainsBlocked(t *testing.T) {
	if !containsBlocked("Buy CHEAP pills", []string{"cheap"}) {
		t.Fatal("blocked word not matched case-insensitively")
	}
	if containsBlocked("hello", []string{"", "  "}) {
		t.Fatal("blank blocked words must not match")
	}
	if containsBlocked("hello", nil) {
		t.Fatal("nil blocked words matched")
	}
}

func TestNormalizeProduct(t *testing.T) {
	product, err := normalizeProduct(Product{ID: " sku-1 ", Title: " Desk lamp ", Price: "$20", URL: "https://shop.example.com/lamp", ImageURL: "http://cdn.example.com/lamp.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	if product.ID != "sku-1" || product.Title != "Desk lamp" || product.Price != "$20" {
		t.Fatalf("product = %+v", product)
	}
	cases := []Product{
		{Title: ""},
		{Title: strings.Repeat("x", maxProductTitleBytes+1)},
		{Title: "Lamp", Price: strings.Repeat("9", maxProductPriceBytes+1)},
		{Title: "Lamp", URL: "javascript:alert(1)"},
		{Title: "Lamp", URL: "/relative"},
		{Title: "Lamp", ImageURL: "ftp://example.com/a.jpg"},
		{Title: "Lamp", ID: strings.Repeat("i", maxProductIDBytes+1)},
	}
	for _, tc := range cases {
		if _, err := normalizeProduct(tc); err == nil {
			t.Fatalf("normalizeProduct(%+v) succeeded", tc)
		}
	}
}

func TestTokenBucket(t *testing.T) {
	var bucket tokenBucket
	now := time.Unix(100, 0)
	if !bucket.allow(now, 1, 2) {
		t.Fatal("first burst token was not available")
	}
	if !bucket.allow(now, 1, 2) {
		t.Fatal("second burst token was not available")
	}
	if bucket.allow(now, 1, 2) {
		t.Fatal("bucket allowed more than burst")
	}
	if !bucket.allow(now.Add(time.Second), 1, 2) {
		t.Fatal("bucket did not refill")
	}
	if bucket.allow(now.Add(time.Second), 1, 2) {
		t.Fatal("bucket refilled more than rate")
	}
}

func TestNewIDPrefixes(t *testing.T) {
	id := newID(messageIDPrefix)
	if !strings.HasPrefix(id, messageIDPrefix) || len(id) != len(messageIDPrefix)+2*idBytes {
		t.Fatalf("id = %q", id)
	}
	if newID(messageIDPrefix) == id {
		t.Fatal("ids repeated")
	}
}
