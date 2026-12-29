package config

import (
	"fmt"
	"net/url"
	"strings"
)

// NormalizeNotifyEndpointFormat returns the canonical webhook payload format
// name. An empty format selects the generic JSON payload. The second result is
// false when the format is not supported.
func NormalizeNotifyEndpointFormat(format string) (string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(format))
	if normalized == "" {
		return "json", true
	}
	switch normalized {
	case "json", "slack", "feishu", "dingtalk", "wecom":
		return normalized, true
	default:
		return "", false
	}
}

// ValidateNotifyEndpoint checks a single webhook endpoint configuration.
func ValidateNotifyEndpoint(ep NotifyEndpointConfig) error {
	raw := strings.TrimSpace(ep.URL)
	if raw == "" {
		return fmt.Errorf("url must not be empty")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("url is invalid: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("url must use the http or https scheme")
	}
	if parsed.Host == "" {
		return fmt.Errorf("url must be an absolute http or https URL with a host")
	}
	if _, ok := NormalizeNotifyEndpointFormat(ep.Format); !ok {
		return fmt.Errorf("format %q is not supported; use json, slack, feishu, dingtalk, or wecom", ep.Format)
	}
	if ep.Retry < 0 {
		return fmt.Errorf("retry must not be negative")
	}
	if ep.Timeout < 0 {
		return fmt.Errorf("timeout must not be negative")
	}
	return nil
}

// ValidateNotifyConfig checks all webhook endpoints.
func ValidateNotifyConfig(cfg NotifyConfig) error {
	for i, ep := range cfg.HTTP.Endpoints {
		if err := ValidateNotifyEndpoint(ep); err != nil {
			return fmt.Errorf("notify.http.endpoints[%d]: %w", i, err)
		}
	}
	return nil
}
