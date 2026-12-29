package config

import (
	"strings"
	"testing"
	"time"
)

func TestValidateNotifyConfigFormats(t *testing.T) {
	base := NotifyConfig{HTTP: NotifyHTTPConfig{Endpoints: []NotifyEndpointConfig{{
		URL:     "https://hooks.example.test/webhook",
		Events:  []string{"on_publish"},
		Retry:   2,
		Timeout: 5 * time.Second,
	}}}}
	if err := ValidateNotifyConfig(base); err != nil {
		t.Fatalf("valid webhook config rejected: %v", err)
	}
	for _, format := range []string{"", "json", "slack", "feishu", "dingtalk", "wecom", " Slack "} {
		cfg := NotifyConfig{HTTP: NotifyHTTPConfig{Endpoints: []NotifyEndpointConfig{{
			URL: "http://127.0.0.1:9000/hook", Format: format,
		}}}}
		if err := ValidateNotifyConfig(cfg); err != nil {
			t.Errorf("format %q rejected: %v", format, err)
		}
	}

	tests := []struct {
		name string
		ep   NotifyEndpointConfig
		want string
	}{
		{"missing url", NotifyEndpointConfig{Format: "slack"}, "url"},
		{"unsupported scheme", NotifyEndpointConfig{URL: "ftp://example.test/hook"}, "http or https"},
		{"missing host", NotifyEndpointConfig{URL: "https:///hook"}, "http or https"},
		{"unknown format", NotifyEndpointConfig{URL: "https://example.test/hook", Format: "email"}, "format"},
		{"negative retry", NotifyEndpointConfig{URL: "https://example.test/hook", Retry: -1}, "retry"},
		{"negative timeout", NotifyEndpointConfig{URL: "https://example.test/hook", Timeout: -time.Second}, "timeout"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := NotifyConfig{HTTP: NotifyHTTPConfig{Endpoints: []NotifyEndpointConfig{tc.ep}}}
			err := ValidateNotifyConfig(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation error = %v, want %q", err, tc.want)
			}
			if err != nil && !strings.Contains(err.Error(), "notify.http.endpoints[0]") {
				t.Fatalf("validation error %q does not name the endpoint path", err)
			}
		})
	}

	cfg := Defaults()
	cfg.Notify.HTTP.Endpoints = []NotifyEndpointConfig{{URL: "https://example.test/hook", Format: "pager"}}
	if err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "notify.http.endpoints[0]") {
		t.Fatalf("Validate error = %v, want notify endpoint failure", err)
	}
}
