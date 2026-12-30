package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func siemConfig(enabled bool) AuditSIEMConfig {
	return AuditSIEMConfig{
		Enabled:   enabled,
		Network:   DefaultAuditSIEMNetwork,
		Address:   "127.0.0.1:5514",
		Format:    DefaultAuditSIEMFormat,
		Timeout:   DefaultAuditSIEMTimeout,
		QueueSize: DefaultAuditSIEMQueueSize,
	}
}

func TestAuditSIEMDefaults(t *testing.T) {
	cfg := Defaults()
	siem := cfg.API.Audit.SIEM
	if siem.Enabled || siem.Network != "udp" || siem.Format != "json" || siem.Timeout != 2*time.Second || siem.QueueSize != 1024 || siem.Address != "" {
		t.Fatalf("default api.audit.siem = %+v", siem)
	}
}

func TestAuditSIEMValidation(t *testing.T) {
	valid := []AuditSIEMConfig{
		siemConfig(true),
		func() AuditSIEMConfig { c := siemConfig(true); c.Network = "tcp"; c.Format = "cef"; return c }(),
		func() AuditSIEMConfig {
			c := siemConfig(true)
			c.Address = "[::1]:514"
			c.Timeout = 100 * time.Millisecond
			c.QueueSize = 16
			return c
		}(),
		func() AuditSIEMConfig {
			c := siemConfig(true)
			c.Timeout = 30 * time.Second
			c.QueueSize = 65536
			return c
		}(),
		siemConfig(false),
	}
	for i, siem := range valid {
		cfg := Defaults()
		cfg.API.Audit.SIEM = siem
		if err := Validate(cfg); err != nil {
			t.Errorf("valid[%d] rejected: %v", i, err)
		}
	}

	cases := []struct {
		name string
		edit func(*AuditSIEMConfig)
		want string
	}{
		{"network", func(c *AuditSIEMConfig) { c.Network = "icmp" }, "network"},
		{"format", func(c *AuditSIEMConfig) { c.Format = "xml" }, "format"},
		{"missing address", func(c *AuditSIEMConfig) { c.Address = "" }, "address"},
		{"no port", func(c *AuditSIEMConfig) { c.Address = "127.0.0.1" }, "address"},
		{"empty host", func(c *AuditSIEMConfig) { c.Address = ":514" }, "address"},
		{"bad port", func(c *AuditSIEMConfig) { c.Address = "127.0.0.1:http" }, "address"},
		{"port zero", func(c *AuditSIEMConfig) { c.Address = "127.0.0.1:0" }, "address"},
		{"port high", func(c *AuditSIEMConfig) { c.Address = "127.0.0.1:65536" }, "address"},
		{"timeout short", func(c *AuditSIEMConfig) { c.Timeout = 99 * time.Millisecond }, "timeout"},
		{"timeout long", func(c *AuditSIEMConfig) { c.Timeout = 31 * time.Second }, "timeout"},
		{"timeout negative", func(c *AuditSIEMConfig) { c.Timeout = -time.Second }, "timeout"},
		{"queue small", func(c *AuditSIEMConfig) { c.QueueSize = 15 }, "queue_size"},
		{"queue large", func(c *AuditSIEMConfig) { c.QueueSize = 65537 }, "queue_size"},
	}
	for _, tc := range cases {
		cfg := Defaults()
		siem := siemConfig(true)
		tc.edit(&siem)
		cfg.API.Audit.SIEM = siem
		err := Validate(cfg)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want substring %q", tc.name, err, tc.want)
		}
	}

	disabled := Defaults()
	disabled.API.Audit.SIEM = AuditSIEMConfig{Enabled: false, Network: "bogus", Address: "nowhere", Format: "bogus", Timeout: -1, QueueSize: -1}
	if err := Validate(disabled); err != nil {
		t.Errorf("disabled siem validated: %v", err)
	}
}

func TestAuditSIEMYAML(t *testing.T) {
	cfg := Defaults()
	document := "api:\n  audit:\n    siem:\n      enabled: true\n      address: 10.0.0.5:6514\n      network: tcp\n      format: cef\n"
	if err := yaml.Unmarshal([]byte(document), cfg); err != nil {
		t.Fatal(err)
	}
	siem := cfg.API.Audit.SIEM
	if !siem.Enabled || siem.Address != "10.0.0.5:6514" || siem.Network != "tcp" || siem.Format != "cef" || siem.Timeout != 2*time.Second || siem.QueueSize != 1024 {
		t.Fatalf("parsed siem = %+v", siem)
	}
	if err := Validate(cfg); err != nil {
		t.Fatalf("valid siem YAML rejected: %v", err)
	}
}
