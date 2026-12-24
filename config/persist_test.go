package config

import (
	"strings"
	"testing"
	"time"
)

func TestValidatePersistConfig(t *testing.T) {
	if err := ValidatePersistConfig("x.persist", PersistConfig{}); err != nil {
		t.Fatalf("disabled config rejected zero values: %v", err)
	}
	if err := ValidatePersistConfig("x.persist", PersistConfig{Storage: "ftp", Path: "~someone/records"}); err != nil {
		t.Fatalf("disabled config rejected staged values: %v", err)
	}
	valid := []PersistConfig{
		{Enabled: true, Path: "./data/consent"},
		{Enabled: true, Storage: "file", Path: "./data/consent", Retention: 30 * 24 * time.Hour},
		{Enabled: true, Storage: "local", Path: "/var/lib/liveforge/transcript"},
		{Enabled: true, Storage: "s3"},
		{Enabled: true, Storage: "s3", Retention: 24 * time.Hour},
		{Enabled: true, Storage: "S3", Path: "./ignored"},
	}
	for _, cfg := range valid {
		if err := ValidatePersistConfig("x.persist", cfg); err != nil {
			t.Fatalf("valid config %+v rejected: %v", cfg, err)
		}
	}
	tests := []struct {
		name string
		cfg  PersistConfig
		want string
	}{
		{"file without path", PersistConfig{Enabled: true}, "x.persist.path"},
		{"file blank path", PersistConfig{Enabled: true, Storage: "file", Path: "  "}, "x.persist.path"},
		{"file named user path", PersistConfig{Enabled: true, Path: "~root/data"}, "x.persist.path"},
		{"unknown storage", PersistConfig{Enabled: true, Storage: "ftp", Path: "./data"}, "x.persist.storage"},
		{"negative retention", PersistConfig{Enabled: true, Storage: "s3", Retention: -time.Second}, "x.persist.retention"},
		{"sub-second retention", PersistConfig{Enabled: true, Storage: "s3", Retention: 500 * time.Millisecond}, "x.persist.retention"},
		{"retention too large", PersistConfig{Enabled: true, Storage: "s3", Retention: 11 * 365 * 24 * time.Hour}, "x.persist.retention"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePersistConfig("x.persist", tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidatePersistConfig() error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestValidatePersistStorage(t *testing.T) {
	s3 := S3Config{Bucket: "liveforge", Region: "us-east-1"}
	if err := ValidatePersistStorage("x.persist", PersistConfig{}, S3Config{}); err != nil {
		t.Fatalf("disabled persist rejected empty s3: %v", err)
	}
	if err := ValidatePersistStorage("x.persist", PersistConfig{Enabled: true, Path: "./data"}, S3Config{}); err != nil {
		t.Fatalf("file persist rejected empty s3: %v", err)
	}
	if err := ValidatePersistStorage("x.persist", PersistConfig{Enabled: true, Storage: "s3"}, s3); err != nil {
		t.Fatalf("valid s3 persist rejected: %v", err)
	}
	err := ValidatePersistStorage("x.persist", PersistConfig{Enabled: true, Storage: "s3"}, S3Config{})
	if err == nil || !strings.Contains(err.Error(), "x.persist.storage") || !strings.Contains(err.Error(), "bucket") {
		t.Fatalf("ValidatePersistStorage() error = %v, want x.persist.storage bucket error", err)
	}
}

func TestRootValidateChecksPersistStorage(t *testing.T) {
	cfg := *Defaults()
	cfg.Moderation.Enabled = true
	cfg.Moderation.Rules = []ModerationRule{{Type: "moderation", Label: "nsfw"}}
	cfg.Moderation.Persist = PersistConfig{Enabled: true, Storage: "s3"}
	if err := Validate(&cfg); err == nil || !strings.Contains(err.Error(), "moderation.persist.storage") {
		t.Fatalf("Validate() error = %v, want moderation.persist.storage", err)
	}
	cfg.Moderation.Persist = PersistConfig{Enabled: true, Path: "./data/moderation"}
	if err := Validate(&cfg); err != nil {
		t.Fatalf("file moderation persist rejected: %v", err)
	}

	cfg = *Defaults()
	cfg.Transcript.Enabled = true
	cfg.Transcript.Persist = PersistConfig{Enabled: true, Storage: "s3"}
	if err := Validate(&cfg); err == nil || !strings.Contains(err.Error(), "transcript.persist.storage") {
		t.Fatalf("Validate() error = %v, want transcript.persist.storage", err)
	}

	cfg = *Defaults()
	cfg.Privacy.Consent.Persist = PersistConfig{Enabled: true, Storage: "s3"}
	if err := Validate(&cfg); err == nil || !strings.Contains(err.Error(), "privacy.consent.persist.storage") {
		t.Fatalf("Validate() error = %v, want privacy.consent.persist.storage", err)
	}

	cfg = *Defaults()
	cfg.Storage.S3 = S3Config{Bucket: "liveforge", Region: "us-east-1"}
	cfg.Transcript.Enabled = true
	cfg.Transcript.Persist = PersistConfig{Enabled: true, Storage: "s3"}
	cfg.Moderation.Enabled = true
	cfg.Moderation.Rules = []ModerationRule{{Type: "moderation", Label: "nsfw"}}
	cfg.Moderation.Persist = PersistConfig{Enabled: true, Storage: "s3"}
	cfg.Privacy.Consent.Persist = PersistConfig{Enabled: true, Storage: "s3"}
	if err := Validate(&cfg); err != nil {
		t.Fatalf("valid s3 persistence rejected: %v", err)
	}
}
