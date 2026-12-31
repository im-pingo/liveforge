package config

import (
	"fmt"
	"math"
	"net/url"
	"strings"
)

// ValidateLogFormat checks server.log_format. Empty means text.
func ValidateLogFormat(format string) error {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text", "json":
		return nil
	default:
		return fmt.Errorf("server.log_format must be text or json")
	}
}

// ValidateTracingConfig checks the OTLP/HTTP trace exporter settings. An empty
// endpoint falls back to the default collector URL; a non-empty endpoint must
// be an absolute http or https URL.
func ValidateTracingConfig(cfg TracingConfig) error {
	if math.IsNaN(cfg.SampleRatio) || cfg.SampleRatio < 0 || cfg.SampleRatio > 1 {
		return fmt.Errorf("tracing.sample_ratio must be between 0 and 1")
	}
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("tracing.endpoint must be an http or https URL")
	}
	return nil
}
