package config

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// maxPersistRetention bounds the optional retention window for persisted
// module records.
const maxPersistRetention = 10 * 365 * 24 * time.Hour

// PersistConfig selects optional durable storage for module records such as
// privacy consent decisions, transcript segments, and moderation hits. With
// Storage empty, "file", or "local" each record is written as one file under
// Path; "s3" writes through the shared storage.s3 backend under a
// module-specific namespace. Retention is the maximum age of persisted
// records; zero keeps records until they are deleted explicitly.
type PersistConfig struct {
	Enabled   bool          `yaml:"enabled"`
	Storage   string        `yaml:"storage"`
	Path      string        `yaml:"path"`
	Retention time.Duration `yaml:"retention"`
}

// PersistStorageName returns the normalized persistence backend name. Unknown
// values are returned normalized so validation can report them.
func PersistStorageName(cfg PersistConfig) string {
	switch value := strings.ToLower(strings.TrimSpace(cfg.Storage)); value {
	case "", "file", "local":
		return "file"
	default:
		return value
	}
}

// ValidatePersistConfig checks the module-relative persistence settings. A
// disabled persistence section accepts any staged values.
func ValidatePersistConfig(prefix string, cfg PersistConfig) error {
	if !cfg.Enabled {
		return nil
	}
	switch PersistStorageName(cfg) {
	case "file":
		raw := strings.TrimSpace(cfg.Path)
		if raw == "" {
			return fmt.Errorf("%s.path must not be blank when storage is file", prefix)
		}
		resolved, err := ResolveUserPath(raw)
		if err != nil {
			return fmt.Errorf("%s.path: %w", prefix, err)
		}
		if resolved == "" || filepath.Clean(resolved) == "." {
			return fmt.Errorf("%s.path must name a directory", prefix)
		}
	case "s3":
	default:
		return fmt.Errorf("%s.storage must be file or s3", prefix)
	}
	if cfg.Retention < 0 {
		return fmt.Errorf("%s.retention must not be negative", prefix)
	}
	if cfg.Retention > 0 && cfg.Retention < time.Second {
		return fmt.Errorf("%s.retention must be at least 1s", prefix)
	}
	if cfg.Retention > maxPersistRetention {
		return fmt.Errorf("%s.retention must not exceed %s", prefix, maxPersistRetention)
	}
	return nil
}

// ValidatePersistStorage checks persistence that selects the shared S3
// backend. The S3 section is validated only when persistence is enabled and
// selects s3.
func ValidatePersistStorage(prefix string, cfg PersistConfig, s3 S3Config) error {
	if !cfg.Enabled || PersistStorageName(cfg) != "s3" {
		return nil
	}
	if err := ValidateS3Config(s3); err != nil {
		return fmt.Errorf("%s.storage: %w", prefix, err)
	}
	return nil
}
