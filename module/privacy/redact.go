package privacy

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/im-pingo/liveforge/config"
)

type redactionPattern struct {
	name        string
	re          *regexp.Regexp
	replacement string
}

type redactor struct {
	patterns []redactionPattern
}

// compileRedactor compiles the configured patterns in application order:
// custom expressions first so specific operator patterns (for example an ID
// format) win over broad built-ins such as the phone matcher, then built-ins in
// the listed order.
func compileRedactor(cfg config.PrivacyConfig) (*redactor, error) {
	if !cfg.Redaction.Enabled {
		return nil, nil
	}
	red := &redactor{patterns: make([]redactionPattern, 0, len(cfg.Redaction.Patterns)+len(cfg.Redaction.Custom))}
	for _, custom := range cfg.Redaction.Custom {
		name := strings.TrimSpace(custom.Name)
		re, err := regexp.Compile(custom.Pattern)
		if err != nil {
			return nil, fmt.Errorf("privacy: compile custom pattern %q: %w", name, err)
		}
		red.patterns = append(red.patterns, redactionPattern{
			name:        name,
			re:          re,
			replacement: "[redacted:" + name + "]",
		})
	}
	for _, raw := range cfg.Redaction.Patterns {
		name := strings.TrimSpace(raw)
		source, ok := config.PrivacyBuiltinPatterns[name]
		if !ok {
			return nil, fmt.Errorf("privacy: unknown built-in pattern %q", name)
		}
		re, err := regexp.Compile(source)
		if err != nil {
			return nil, fmt.Errorf("privacy: compile pattern %q: %w", name, err)
		}
		red.patterns = append(red.patterns, redactionPattern{
			name:        name,
			re:          re,
			replacement: "[redacted:" + name + "]",
		})
	}
	return red, nil
}

// Redact applies every pattern in order and returns the cleaned text with the
// number of replacements.
func (r *redactor) Redact(text string) (string, int) {
	if r == nil || text == "" {
		return text, 0
	}
	total := 0
	for _, pattern := range r.patterns {
		matches := pattern.re.FindAllStringIndex(text, -1)
		if len(matches) == 0 {
			continue
		}
		total += len(matches)
		text = pattern.re.ReplaceAllString(text, pattern.replacement)
	}
	return text, total
}
