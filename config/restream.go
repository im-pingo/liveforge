package config

import (
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"
)

// Restream presets resolve to a platform ingest base URL. The destination's
// stream_key is appended as the final path segment. The preset only builds the
// ingest URL; using it still requires a platform account and stream key that
// are allowed to publish.
const (
	RestreamPresetCustom   = "custom"
	RestreamPresetYouTube  = "youtube"
	RestreamPresetTwitch   = "twitch"
	RestreamPresetFacebook = "facebook"
)

// restreamPresetBaseURL returns the ingest base URL for a preset.
func restreamPresetBaseURL(preset string) (string, bool) {
	switch preset {
	case RestreamPresetYouTube:
		return "rtmps://a.rtmp.youtube.com/live2", true
	case RestreamPresetTwitch:
		return "rtmps://live-api-s.twitch.com:443/app", true
	case RestreamPresetFacebook:
		return "rtmps://live-api-s.facebook.com:443/rtmp", true
	default:
		return "", false
	}
}

// RestreamConfig controls multi-destination restreaming of publishing streams
// to external RTMP, RTMPS, and SRT endpoints.
type RestreamConfig struct {
	Enabled bool `yaml:"enabled"`
	// StreamPattern is the default glob applied to publishing stream keys.
	StreamPattern string `yaml:"stream_pattern"`
	// RetryInterval is the delay before the first reconnect attempt.
	RetryInterval time.Duration `yaml:"retry_interval"`
	// RetryMaxInterval caps the exponential reconnect backoff.
	RetryMaxInterval time.Duration `yaml:"retry_max_interval"`
	// MaxDestinationsPerStream bounds how many destinations one stream pushes
	// to. Zero selects the default of 8.
	MaxDestinationsPerStream int `yaml:"max_destinations_per_stream"`
	// SRT carries SRT transport settings shared by SRT destinations.
	SRT ClusterSRTConfig `yaml:"srt"`
	// Destinations lists external targets. Order is preserved and matters when
	// max_destinations_per_stream truncates a stream's destination list.
	Destinations []RestreamDestinationConfig `yaml:"destinations"`
}

// RestreamDestinationConfig describes one external restream target.
//
// Presets (youtube, twitch, facebook) build the ingest URL from the preset
// base plus stream_key. A custom destination uses url, which may contain the
// placeholders {stream} (stream name), {primary} (primary stream name),
// {lang} (dub language), and {key} (full source stream key); without a
// placeholder the stream name is appended to the URL path. url on a preset
// overrides the preset base URL.
//
// A destination with dub set receives the AI-dubbed companion stream for that
// language (<primary key><http_stream.dubs.suffix><language>) instead of the
// primary stream. Destinations without dub never receive companion streams.
type RestreamDestinationConfig struct {
	Name string `yaml:"name"`
	// Enabled defaults to true when omitted.
	Enabled       *bool    `yaml:"enabled"`
	Preset        string   `yaml:"preset"`
	URL           string   `yaml:"url"`
	StreamKey     string   `yaml:"stream_key"`
	StreamPattern string   `yaml:"stream_pattern"`
	Dub           string   `yaml:"dub"`
	BackupURLs    []string `yaml:"backup_urls"`
	// FailoverAfter is the number of consecutive failed attempts on one target
	// before rotating to the next backup URL. Zero selects the default of 3;
	// backups are ignored when there are none.
	FailoverAfter int `yaml:"failover_after"`
}

// DestinationEnabled reports whether a destination is active. Omitted enabled
// fields default to true.
func (d RestreamDestinationConfig) DestinationEnabled() bool {
	return d.Enabled == nil || *d.Enabled
}

// RestreamPresetBase returns the ingest base URL for a preset, or the empty
// string for custom destinations.
func RestreamPresetBase(preset string) string {
	base, _ := restreamPresetBaseURL(strings.ToLower(strings.TrimSpace(preset)))
	return base
}

// ValidateRestreamConfig checks restream destinations and transport settings.
// Disabled restreaming still validates configured values so a staged
// configuration stays loadable only when it can be enabled safely.
func ValidateRestreamConfig(cfg RestreamConfig) error {
	pattern := cfg.StreamPattern
	if pattern == "" {
		pattern = "*"
	}
	if _, err := path.Match(pattern, "probe"); err != nil {
		return fmt.Errorf("restream.stream_pattern must be a valid glob")
	}
	if cfg.RetryInterval < 0 {
		return fmt.Errorf("restream.retry_interval must not be negative")
	}
	if cfg.RetryMaxInterval < 0 {
		return fmt.Errorf("restream.retry_max_interval must not be negative")
	}
	retryInterval := cfg.RetryInterval
	if retryInterval == 0 {
		retryInterval = 2 * time.Second
	}
	retryMax := cfg.RetryMaxInterval
	if retryMax == 0 {
		retryMax = 30 * time.Second
	}
	if retryMax < retryInterval {
		return fmt.Errorf("restream.retry_max_interval must be greater than or equal to restream.retry_interval")
	}
	if cfg.MaxDestinationsPerStream < 0 || cfg.MaxDestinationsPerStream > 64 {
		return fmt.Errorf("restream.max_destinations_per_stream must be between 0 and 64")
	}
	if cfg.SRT.Latency < 0 {
		return fmt.Errorf("restream.srt.latency must not be negative")
	}
	if err := validateRestreamSRT(cfg.SRT); err != nil {
		return err
	}
	if len(cfg.Destinations) > 64 {
		return fmt.Errorf("restream.destinations must contain at most 64 entries")
	}
	seen := make(map[string]struct{}, len(cfg.Destinations))
	for i, dest := range cfg.Destinations {
		if err := validateRestreamDestination(i, dest); err != nil {
			return err
		}
		if _, exists := seen[dest.Name]; exists {
			return fmt.Errorf("restream.destinations contains a duplicate name %q", dest.Name)
		}
		seen[dest.Name] = struct{}{}
	}
	return nil
}

func validateRestreamSRT(cfg ClusterSRTConfig) error {
	if cfg.Passphrase == "" {
		return nil
	}
	if len(cfg.Passphrase) < 10 || len(cfg.Passphrase) > 79 {
		return fmt.Errorf("restream.srt.passphrase must be 10 to 79 bytes")
	}
	switch cfg.PBKeyLen {
	case 0, 16, 24, 32:
	default:
		return fmt.Errorf("restream.srt.pbkeylen must be 16, 24, or 32")
	}
	return nil
}

func validateRestreamDestination(index int, dest RestreamDestinationConfig) error {
	prefix := fmt.Sprintf("restream.destinations[%d]", index)
	if !validRestreamName(dest.Name) {
		return fmt.Errorf("%s.name must start with an alphanumeric character and contain only letters, digits, '_', '.', or '-' (at most 32 bytes)", prefix)
	}
	preset := strings.ToLower(strings.TrimSpace(dest.Preset))
	if preset == "" {
		preset = RestreamPresetCustom
	}
	switch preset {
	case RestreamPresetCustom, RestreamPresetYouTube, RestreamPresetTwitch, RestreamPresetFacebook:
	default:
		return fmt.Errorf("%s.preset must be youtube, twitch, facebook, or custom", prefix)
	}
	if preset != RestreamPresetCustom {
		if err := validateRestreamStreamKey(dest.StreamKey); err != nil {
			return fmt.Errorf("%s.stream_key %w", prefix, err)
		}
		if dest.URL != "" {
			if err := validateRestreamURLTemplate(dest.URL, false); err != nil {
				return fmt.Errorf("%s.url %w", prefix, err)
			}
		}
	} else {
		if strings.TrimSpace(dest.URL) == "" {
			return fmt.Errorf("%s.url is required for custom destinations", prefix)
		}
		if err := validateRestreamURLTemplate(dest.URL, true); err != nil {
			return fmt.Errorf("%s.url %w", prefix, err)
		}
	}
	pattern := dest.StreamPattern
	if pattern == "" {
		pattern = "*"
	}
	if _, err := path.Match(pattern, "probe"); err != nil {
		return fmt.Errorf("%s.stream_pattern must be a valid glob", prefix)
	}
	if dest.Dub != "" {
		norm, ok := NormalizeLanguageTag(dest.Dub)
		if !ok || norm != dest.Dub || strings.EqualFold(norm, "und") {
			return fmt.Errorf("%s.dub must be a canonical language tag such as en or ja", prefix)
		}
	}
	if len(dest.BackupURLs) > 8 {
		return fmt.Errorf("%s.backup_urls must contain at most 8 entries", prefix)
	}
	for j, backup := range dest.BackupURLs {
		if err := validateRestreamURLTemplate(backup, true); err != nil {
			return fmt.Errorf("%s.backup_urls[%d] %w", prefix, j, err)
		}
	}
	if dest.FailoverAfter < 0 || dest.FailoverAfter > 100 {
		return fmt.Errorf("%s.failover_after must be between 0 and 100", prefix)
	}
	return nil
}

func validRestreamName(name string) bool {
	if len(name) == 0 || len(name) > 32 {
		return false
	}
	for i, r := range name {
		alnum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if i == 0 && !alnum {
			return false
		}
		if !alnum && r != '_' && r != '.' && r != '-' {
			return false
		}
	}
	return true
}

func validateRestreamStreamKey(key string) error {
	if key == "" {
		return fmt.Errorf("must not be empty")
	}
	if len(key) > 512 {
		return fmt.Errorf("must be at most 512 bytes")
	}
	for _, r := range key {
		if r <= 0x20 || r == 0x7F || r == '/' {
			return fmt.Errorf("must not contain whitespace, control characters, or '/'")
		}
	}
	return nil
}

var restreamPlaceholders = strings.NewReplacer(
	"{key}", "live/probe",
	"{primary}", "probe",
	"{stream}", "probe",
	"{lang}", "ja",
)

func validateRestreamURLTemplate(raw string, allowPlaceholders bool) error {
	if raw == "" {
		return fmt.Errorf("must not be empty")
	}
	if len(raw) > 1024 {
		return fmt.Errorf("must be at most 1024 bytes")
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7F {
			return fmt.Errorf("must not contain whitespace or control characters")
		}
	}
	expanded := raw
	if allowPlaceholders {
		expanded = restreamPlaceholders.Replace(raw)
	} else if strings.ContainsAny(raw, "{}") {
		return fmt.Errorf("must not contain placeholders")
	}
	u, err := url.Parse(expanded)
	if err != nil {
		return fmt.Errorf("is not a valid URL")
	}
	switch strings.ToLower(u.Scheme) {
	case "rtmp", "rtmps", "srt":
	default:
		return fmt.Errorf("must use the rtmp, rtmps, or srt scheme")
	}
	if u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("must include a host")
	}
	if u.User != nil {
		return fmt.Errorf("must not embed credentials; use stream_key instead")
	}
	if u.Scheme == "srt" {
		return nil
	}
	if strings.Trim(u.Path, "/") == "" {
		return fmt.Errorf("must include an application path")
	}
	return nil
}

// NormalizeLanguageTag canonicalizes a BCP-47-style language tag to the form
// used by HLS dub companion stream keys (for example "ja" or "pt-BR"). It
// reports false for empty, oversized, or malformed tags.
func NormalizeLanguageTag(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 35 {
		return "", false
	}
	parts := strings.Split(trimmed, "-")
	if len(parts) == 0 || len(parts) > 8 {
		return "", false
	}
	out := make([]string, 0, len(parts))
	for i, part := range parts {
		if part == "" || len(part) > 8 {
			return "", false
		}
		for _, r := range part {
			if !isASCIIAlphanumeric(r) {
				return "", false
			}
		}
		if i == 0 {
			if len(part) < 2 || len(part) > 3 {
				return "", false
			}
			for _, r := range part {
				if !isASCIIAlpha(r) {
					return "", false
				}
			}
			out = append(out, strings.ToLower(part))
			continue
		}
		allAlpha := true
		for _, r := range part {
			if !isASCIIAlpha(r) {
				allAlpha = false
				break
			}
		}
		switch {
		case len(part) == 4 && allAlpha:
			out = append(out, strings.ToUpper(part[:1])+strings.ToLower(part[1:]))
		case len(part) == 2 && allAlpha:
			out = append(out, strings.ToUpper(part))
		default:
			out = append(out, strings.ToLower(part))
		}
	}
	return strings.Join(out, "-"), true
}

func isASCIIAlpha(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

func isASCIIAlphanumeric(r rune) bool {
	return isASCIIAlpha(r) || r >= '0' && r <= '9'
}
