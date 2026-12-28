package config

import (
	"fmt"
	"regexp"
	"strings"
)

// PrivacyBuiltinPatterns maps the built-in PII redaction names to regular
// expressions. Expressions use RE2 syntax and run over bounded text only.
var PrivacyBuiltinPatterns = map[string]string{ //nolint:gosec // G101: regular expressions, not credentials.
	"email":       `[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`,
	"credit_card": `\b(?:\d[ -]?){12,18}\d\b`,
	"ipv4":        `\b(?:\d{1,3}\.){3}\d{1,3}\b`,
	"phone":       `\+?\d[\d() .\-]{5,}\d`,
}

// PrivacyBuiltinPatternOrder fixes the application order: email first, then
// numeric identifiers before the broader phone matcher, so a credit card or IP
// address is not reclassified as a phone number.
var PrivacyBuiltinPatternOrder = []string{"email", "credit_card", "ipv4", "phone"}

// PrivacyConfig controls PII redaction and per-stream AI consent. Redaction
// applies to bounded text such as transcript segments and moderation hits.
type PrivacyConfig struct {
	Enabled   bool                   `yaml:"enabled"`
	Redaction PrivacyRedactionConfig `yaml:"redaction"`
	Consent   PrivacyConsentConfig   `yaml:"consent"`
}

// PrivacyRedactionConfig selects built-in and custom redaction patterns.
type PrivacyRedactionConfig struct {
	Enabled  bool                  `yaml:"enabled"`
	Patterns []string              `yaml:"patterns"`
	Custom   []PrivacyCustomRegexp `yaml:"custom"`
}

// PrivacyCustomRegexp is one operator-supplied redaction pattern. Name is used
// in the replacement marker, for example [redacted:ssn].
type PrivacyCustomRegexp struct {
	Name    string `yaml:"name"`
	Pattern string `yaml:"pattern"`
}

// PrivacyConsentConfig controls the fallback decision for streams without an
// explicit consent record and optional durable storage for consent decisions.
type PrivacyConsentConfig struct {
	Default string        `yaml:"default"`
	Persist PersistConfig `yaml:"persist"`
}

var privacyPatternName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ValidatePrivacyConfig checks pattern names and expressions and the consent
// default. Unknown built-in names, duplicate names, invalid regexes, and
// invalid defaults are rejected at load time.
func ValidatePrivacyConfig(cfg PrivacyConfig) error {
	if cfg.Redaction.Enabled {
		if len(cfg.Redaction.Patterns) > 32 {
			return fmt.Errorf("privacy.redaction.patterns must contain at most 32 entries")
		}
		seen := make(map[string]bool, len(cfg.Redaction.Patterns)+len(cfg.Redaction.Custom))
		for _, raw := range cfg.Redaction.Patterns {
			name := strings.TrimSpace(raw)
			if name == "" {
				return fmt.Errorf("privacy.redaction.patterns entries must not be blank")
			}
			if seen[name] {
				return fmt.Errorf("privacy.redaction pattern %q is duplicated", name)
			}
			seen[name] = true
			if _, ok := PrivacyBuiltinPatterns[name]; !ok {
				return fmt.Errorf("privacy.redaction pattern %q is not a built-in pattern", name)
			}
		}
		if len(cfg.Redaction.Custom) > 16 {
			return fmt.Errorf("privacy.redaction.custom must contain at most 16 entries")
		}
		for _, custom := range cfg.Redaction.Custom {
			name := strings.TrimSpace(custom.Name)
			if !privacyPatternName.MatchString(name) {
				return fmt.Errorf("privacy.redaction.custom name %q must match %s", name, privacyPatternName.String())
			}
			if seen[name] {
				return fmt.Errorf("privacy.redaction pattern %q is duplicated", name)
			}
			seen[name] = true
			if _, ok := PrivacyBuiltinPatterns[name]; ok {
				return fmt.Errorf("privacy.redaction.custom name %q is reserved for a built-in pattern", name)
			}
			pattern := custom.Pattern
			if pattern == "" {
				return fmt.Errorf("privacy.redaction.custom %q pattern must not be empty", name)
			}
			if len(pattern) > 512 {
				return fmt.Errorf("privacy.redaction.custom %q pattern must not exceed 512 bytes", name)
			}
			if _, err := regexp.Compile(pattern); err != nil {
				return fmt.Errorf("privacy.redaction.custom %q pattern is invalid: %w", name, err)
			}
		}
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Consent.Default)) {
	case "", "allow", "deny":
	default:
		return fmt.Errorf("privacy.consent.default must be allow or deny")
	}
	if err := ValidatePersistConfig("privacy.consent.persist", cfg.Consent.Persist); err != nil {
		return err
	}
	return nil
}

// PrivacyConsentDefault returns the normalized consent fallback.
func PrivacyConsentDefault(cfg PrivacyConsentConfig) string {
	value := strings.ToLower(strings.TrimSpace(cfg.Default))
	if value == "" {
		return "allow"
	}
	return value
}
