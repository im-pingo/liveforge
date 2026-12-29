package config

import (
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"
)

// Chat access modes.
const (
	ChatAccessOpen   = "open"
	ChatAccessSigned = "signed"
)

const minChatTokenSecretBytes = 16

// ValidateChatConfig checks viewer chat bounds. A disabled module accepts any
// values so partial configuration does not block startup.
func ValidateChatConfig(cfg ChatConfig) error {
	if !cfg.Enabled {
		return nil
	}
	pattern := strings.TrimSpace(cfg.StreamPattern)
	if pattern == "" {
		return fmt.Errorf("chat.stream_pattern must not be blank")
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return fmt.Errorf("chat.stream_pattern is not a valid glob: %w", err)
	}
	if err := validateChatAccess(cfg); err != nil {
		return err
	}
	if len(cfg.AllowedOrigins) > 32 {
		return fmt.Errorf("chat.allowed_origins must not exceed 32 entries")
	}
	for i, origin := range cfg.AllowedOrigins {
		if strings.TrimSpace(origin) == "" || len(origin) > 256 || strings.ContainsAny(origin, " \t\r\n") {
			return fmt.Errorf("chat.allowed_origins[%d] must be a host pattern without whitespace of at most 256 bytes", i)
		}
	}
	if err := validateChatBounds(cfg); err != nil {
		return err
	}
	if len(cfg.BlockedWords) > 256 {
		return fmt.Errorf("chat.blocked_words must not exceed 256 entries")
	}
	for i, word := range cfg.BlockedWords {
		if strings.TrimSpace(word) == "" || len(word) > 64 {
			return fmt.Errorf("chat.blocked_words[%d] must be a non-blank value of at most 64 bytes", i)
		}
	}
	return validateChatModeration(cfg.Moderation)
}

func validateChatAccess(cfg ChatConfig) error {
	secret := strings.TrimSpace(cfg.TokenSecret)
	if secret != "" && len(secret) < minChatTokenSecretBytes {
		return fmt.Errorf("chat.token_secret must be at least %d bytes", minChatTokenSecretBytes)
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Access)) {
	case "", ChatAccessOpen:
		return nil
	case ChatAccessSigned:
		if secret == "" {
			return fmt.Errorf("chat.access signed requires chat.token_secret")
		}
		return nil
	default:
		return fmt.Errorf("chat.access must be open or signed")
	}
}

func validateChatBounds(cfg ChatConfig) error {
	switch {
	case cfg.MaxMessageBytes < 1 || cfg.MaxMessageBytes > 4096:
		return fmt.Errorf("chat.max_message_bytes must be between 1 and 4096")
	case cfg.MaxNameBytes < 1 || cfg.MaxNameBytes > 64:
		return fmt.Errorf("chat.max_name_bytes must be between 1 and 64")
	case cfg.HistorySize < 1 || cfg.HistorySize > 1000:
		return fmt.Errorf("chat.history_size must be between 1 and 1000")
	case cfg.MaxStreams < 1 || cfg.MaxStreams > 65536:
		return fmt.Errorf("chat.max_streams must be between 1 and 65536")
	case cfg.MaxClientsPerStream < 1 || cfg.MaxClientsPerStream > 100000:
		return fmt.Errorf("chat.max_clients_per_stream must be between 1 and 100000")
	case !(cfg.RateLimit > 0) || cfg.RateLimit > 100:
		return fmt.Errorf("chat.rate_limit must be greater than 0 and at most 100 messages per second")
	case cfg.Burst < 1 || cfg.Burst > 100:
		return fmt.Errorf("chat.burst must be between 1 and 100")
	}
	return nil
}

func validateChatModeration(cfg ChatModerationConfig) error {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return nil
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("chat.moderation.endpoint must be an absolute http or https URL")
	}
	if cfg.Timeout < 100*time.Millisecond || cfg.Timeout > 10*time.Second {
		return fmt.Errorf("chat.moderation.timeout must be between 100ms and 10s")
	}
	return nil
}
