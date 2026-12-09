package config

import (
	"strings"
	"testing"
)

func TestValidateCaptureStorage(t *testing.T) {
	s3 := S3Config{Region: "us-east-1", Bucket: "bucket", AccessKeyEnv: "A", SecretKeyEnv: "S"}
	if err := ValidateCaptureStorage(CaptureConfig{Enabled: true, Storage: "local"}, S3Config{}); err != nil {
		t.Fatalf("local backend rejected: %v", err)
	}
	if err := ValidateCaptureStorage(CaptureConfig{Enabled: true}, S3Config{}); err != nil {
		t.Fatalf("empty storage rejected: %v", err)
	}
	if err := ValidateCaptureStorage(CaptureConfig{Enabled: true, Storage: "s3"}, s3); err != nil {
		t.Fatalf("s3 backend rejected: %v", err)
	}
	err := ValidateCaptureStorage(CaptureConfig{Enabled: true, Storage: "s3"}, S3Config{})
	if err == nil || !strings.Contains(err.Error(), "bucket") {
		t.Fatalf("missing bucket error = %v", err)
	}
	if err := ValidateCaptureStorage(CaptureConfig{Enabled: true, Storage: "ftp"}, s3); err == nil {
		t.Fatal("unknown storage backend accepted")
	}
	if err := ValidateCaptureStorage(CaptureConfig{Storage: "ftp"}, S3Config{}); err != nil {
		t.Fatalf("disabled capture rejected a staged value: %v", err)
	}
}

func TestValidateS3Config(t *testing.T) {
	valid := S3Config{Region: "us-east-1", Bucket: "bucket"}
	if err := ValidateS3Config(valid); err != nil {
		t.Fatalf("valid s3 config rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*S3Config)
		want   string
	}{
		{"bucket", func(c *S3Config) { c.Bucket = "" }, "bucket"},
		{"bucket separators", func(c *S3Config) { c.Bucket = "a/b" }, "bucket"},
		{"endpoint path", func(c *S3Config) { c.Endpoint = "http://host:9000/path" }, "endpoint"},
		{"prefix traversal", func(c *S3Config) { c.Prefix = "a/../b" }, "prefix"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)
			err := ValidateS3Config(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}

	for _, endpoint := range []string{"http://127.0.0.1:9000", "minio.local:9000", "https://s3.example.com"} {
		cfg := valid
		cfg.Endpoint = endpoint
		if err := ValidateS3Config(cfg); err != nil {
			t.Errorf("endpoint %q rejected: %v", endpoint, err)
		}
	}
}

func TestDefaultStorageConfig(t *testing.T) {
	cfg := Defaults()
	s3 := cfg.Storage.S3
	if s3.Region != "us-east-1" || s3.AccessKeyEnv != "AWS_ACCESS_KEY_ID" ||
		s3.SecretKeyEnv != "AWS_SECRET_ACCESS_KEY" || s3.SessionTokenEnv != "AWS_SESSION_TOKEN" || !s3.PathStyle {
		t.Fatalf("default s3 config = %+v", s3)
	}
	if cfg.Capture.Storage != "local" {
		t.Fatalf("default capture storage = %q", cfg.Capture.Storage)
	}
}

func TestLoadSampleStorageDefaults(t *testing.T) {
	cfg, err := Load("../configs/liveforge.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Capture.Storage != "local" || cfg.Storage.S3.Region != "us-east-1" || !cfg.Storage.S3.PathStyle {
		t.Fatalf("sample storage config = %+v / %+v", cfg.Capture, cfg.Storage)
	}
}
