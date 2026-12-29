package config

import (
	"strings"
	"testing"
	"time"
)

func enabledChatConfig() ChatConfig {
	cfg := Defaults().Chat
	cfg.Enabled = true
	return cfg
}

func TestValidateChatConfigDisabledAllowsZeroValues(t *testing.T) {
	if err := ValidateChatConfig(ChatConfig{}); err != nil {
		t.Fatalf("disabled chat config should be valid: %v", err)
	}
}

func TestValidateChatConfigAcceptsDefaults(t *testing.T) {
	if Defaults().Chat.Enabled {
		t.Fatal("defaults should keep chat disabled")
	}
	if err := ValidateChatConfig(enabledChatConfig()); err != nil {
		t.Fatalf("default chat config rejected: %v", err)
	}
	signed := enabledChatConfig()
	signed.Access = "signed"
	signed.TokenSecret = "0123456789abcdef"
	signed.Moderation.Endpoint = "https://classifier.example.com/moderate"
	signed.AllowedOrigins = []string{"app.example.com", "*.example.org"}
	signed.BlockedWords = []string{"spam"}
	if err := ValidateChatConfig(signed); err != nil {
		t.Fatalf("signed chat config rejected: %v", err)
	}
}

func TestValidateChatConfigRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*ChatConfig)
		want   string
	}{
		{"blank pattern", func(c *ChatConfig) { c.StreamPattern = " " }, "chat.stream_pattern must not be blank"},
		{"bad glob", func(c *ChatConfig) { c.StreamPattern = "live/[" }, "chat.stream_pattern is not a valid glob"},
		{"unknown access", func(c *ChatConfig) { c.Access = "private" }, "chat.access must be open or signed"},
		{"signed without secret", func(c *ChatConfig) { c.Access = "signed" }, "chat.access signed requires chat.token_secret"},
		{"short secret", func(c *ChatConfig) { c.TokenSecret = "short" }, "chat.token_secret must be at least"},
		{"too many origins", func(c *ChatConfig) { c.AllowedOrigins = make([]string, 33) }, "chat.allowed_origins must not exceed"},
		{"blank origin", func(c *ChatConfig) { c.AllowedOrigins = []string{" "} }, "chat.allowed_origins[0]"},
		{"origin with space", func(c *ChatConfig) { c.AllowedOrigins = []string{"a b"} }, "chat.allowed_origins[0]"},
		{"zero message bytes", func(c *ChatConfig) { c.MaxMessageBytes = 0 }, "chat.max_message_bytes"},
		{"large message bytes", func(c *ChatConfig) { c.MaxMessageBytes = 4097 }, "chat.max_message_bytes"},
		{"zero name bytes", func(c *ChatConfig) { c.MaxNameBytes = 0 }, "chat.max_name_bytes"},
		{"large name bytes", func(c *ChatConfig) { c.MaxNameBytes = 65 }, "chat.max_name_bytes"},
		{"zero history", func(c *ChatConfig) { c.HistorySize = 0 }, "chat.history_size"},
		{"large history", func(c *ChatConfig) { c.HistorySize = 1001 }, "chat.history_size"},
		{"zero streams", func(c *ChatConfig) { c.MaxStreams = 0 }, "chat.max_streams"},
		{"large streams", func(c *ChatConfig) { c.MaxStreams = 65537 }, "chat.max_streams"},
		{"zero clients", func(c *ChatConfig) { c.MaxClientsPerStream = 0 }, "chat.max_clients_per_stream"},
		{"large clients", func(c *ChatConfig) { c.MaxClientsPerStream = 100001 }, "chat.max_clients_per_stream"},
		{"zero rate", func(c *ChatConfig) { c.RateLimit = 0 }, "chat.rate_limit"},
		{"large rate", func(c *ChatConfig) { c.RateLimit = 101 }, "chat.rate_limit"},
		{"zero burst", func(c *ChatConfig) { c.Burst = 0 }, "chat.burst"},
		{"large burst", func(c *ChatConfig) { c.Burst = 101 }, "chat.burst"},
		{"too many blocked words", func(c *ChatConfig) { c.BlockedWords = make([]string, 257) }, "chat.blocked_words must not exceed"},
		{"blank blocked word", func(c *ChatConfig) { c.BlockedWords = []string{""} }, "chat.blocked_words[0]"},
		{"long blocked word", func(c *ChatConfig) { c.BlockedWords = []string{strings.Repeat("a", 65)} }, "chat.blocked_words[0]"},
		{"relative endpoint", func(c *ChatConfig) { c.Moderation.Endpoint = "/moderate" }, "chat.moderation.endpoint"},
		{"ftp endpoint", func(c *ChatConfig) { c.Moderation.Endpoint = "ftp://example.com/moderate" }, "chat.moderation.endpoint"},
		{"short timeout", func(c *ChatConfig) {
			c.Moderation.Endpoint = "http://127.0.0.1:9400/moderate"
			c.Moderation.Timeout = time.Millisecond
		}, "chat.moderation.timeout"},
		{"long timeout", func(c *ChatConfig) {
			c.Moderation.Endpoint = "http://127.0.0.1:9400/moderate"
			c.Moderation.Timeout = time.Minute
		}, "chat.moderation.timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := enabledChatConfig()
			tt.mutate(&cfg)
			err := ValidateChatConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want contains %q", err, tt.want)
			}
		})
	}
}

func TestValidateRunsChatValidation(t *testing.T) {
	cfg := Defaults()
	cfg.Chat.Enabled = true
	cfg.Chat.Access = "signed"
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "chat.access signed requires chat.token_secret") {
		t.Fatalf("error = %v", err)
	}
}
