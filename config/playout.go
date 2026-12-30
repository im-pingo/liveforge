package config

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

// Playout defaults and bounds.
const (
	PlayoutDefaultMediaDir       = "./playout"
	PlayoutDefaultFFmpegPath     = "ffmpeg"
	PlayoutDefaultPublishBaseURL = "rtmp://127.0.0.1:1935"
	PlayoutDefaultRestartDelay   = 2 * time.Second
	PlayoutDefaultEPGWindow      = 24 * time.Hour
	PlayoutMinEPGWindow          = time.Hour
	PlayoutMaxEPGWindow          = 7 * 24 * time.Hour
	PlayoutMaxRestartDelay       = time.Hour
	PlayoutMaxChannels           = 64
	PlayoutMaxItemsPerChannel    = 256
	PlayoutMaxItemDuration       = 24 * time.Hour
	PlayoutStreamKeyDefaultApp   = "playout"
)

var playoutChannelNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,31}$`)

// PlayoutConfig controls 24/7 scheduled playout channels (VOD-as-live). Each
// channel runs an external ffmpeg process that reads a concat list of playlist
// items at native frame rate and publishes the result to the local RTMP
// listener, so DVR, recording, restream, and AI pipelines see an ordinary live
// publisher. LiveForge never decodes or transcodes playout media in-process.
// Changes require a restart.
type PlayoutConfig struct {
	Enabled bool `yaml:"enabled"`
	// MediaDir is the root directory that relative file items resolve under.
	MediaDir string `yaml:"media_dir"`
	// FFmpegPath is the ffmpeg binary used to publish each channel.
	FFmpegPath string `yaml:"ffmpeg_path"`
	// PublishBaseURL is the local ingest base URL; the channel stream key is
	// appended as the URL path.
	PublishBaseURL string `yaml:"publish_base_url"`
	// RestartDelay is the backoff between attempts after a channel's ffmpeg
	// process exits unexpectedly.
	RestartDelay time.Duration `yaml:"restart_delay"`
	// EPGWindow caps the time span an EPG query may request.
	EPGWindow time.Duration `yaml:"epg_window"`
	// Channels lists the playout channels. Order is preserved.
	Channels []PlayoutChannelConfig `yaml:"channels"`
}

// PlayoutChannelConfig describes one playout channel and its playlist.
//
// Loop (default true) repeats the playlist forever. Anchor pins the start of
// the repeating schedule used to project EPG programs; an empty anchor uses
// the time the playout module started. Items are played in order and their
// declared durations define one schedule cycle.
type PlayoutChannelConfig struct {
	Name      string              `yaml:"name"`
	Enabled   *bool               `yaml:"enabled"`
	StreamKey string              `yaml:"stream_key"`
	Loop      *bool               `yaml:"loop"`
	Anchor    string              `yaml:"anchor"`
	Items     []PlayoutItemConfig `yaml:"items"`
}

// PlayoutItemConfig is one playlist item. Exactly one of File, Recording, or
// DVR selects its media source:
//
//   - File is a relative path below playout.media_dir.
//   - Recording is a completed recording ID from the record module. Only
//     recordings stored on local disk can be played.
//   - DVR is a stream key whose retained DVR segments are concatenated. Only
//     DVR segments stored on local disk can be played.
//
// Duration is the scheduled slot length. It must be positive and drives the
// EPG timeline; keep it close to the media's real duration.
type PlayoutItemConfig struct {
	Title       string        `yaml:"title"`
	Description string        `yaml:"description"`
	File        string        `yaml:"file"`
	Recording   string        `yaml:"recording"`
	DVR         string        `yaml:"dvr"`
	Duration    time.Duration `yaml:"duration"`
}

// ChannelEnabled reports whether the channel is active. Omitted enabled fields
// default to true.
func (c PlayoutChannelConfig) ChannelEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// ChannelLoop reports whether the playlist repeats forever. Omitted loop
// fields default to true.
func (c PlayoutChannelConfig) ChannelLoop() bool {
	return c.Loop == nil || *c.Loop
}

// ResolvedStreamKey returns the channel stream key. Without an explicit
// stream_key the key is playout/<name>.
func (c PlayoutChannelConfig) ResolvedStreamKey() string {
	if key := strings.TrimSpace(c.StreamKey); key != "" {
		return key
	}
	return PlayoutStreamKeyDefaultApp + "/" + strings.TrimSpace(c.Name)
}

// PlayoutSource reports which source field an item selects: "file",
// "recording", "dvr", or "" when zero or more than one field is set.
func (i PlayoutItemConfig) PlayoutSource() string {
	source := ""
	for _, field := range []struct{ name, value string }{
		{"file", strings.TrimSpace(i.File)},
		{"recording", strings.TrimSpace(i.Recording)},
		{"dvr", strings.TrimSpace(i.DVR)},
	} {
		if field.value == "" {
			continue
		}
		if source != "" {
			return ""
		}
		source = field.name
	}
	return source
}

// ValidatePlayoutConfig checks playout channel definitions and bounds. Channel
// definitions are validated even while disabled so a staged configuration
// cannot be enabled with values that fail at runtime.
func ValidatePlayoutConfig(cfg PlayoutConfig) error {
	if cfg.RestartDelay < 0 || cfg.RestartDelay > PlayoutMaxRestartDelay {
		return fmt.Errorf("playout.restart_delay must be between 0 and %s", PlayoutMaxRestartDelay)
	}
	if cfg.EPGWindow != 0 && (cfg.EPGWindow < PlayoutMinEPGWindow || cfg.EPGWindow > PlayoutMaxEPGWindow) {
		return fmt.Errorf("playout.epg_window must be between %s and %s", PlayoutMinEPGWindow, PlayoutMaxEPGWindow)
	}
	if err := validatePlayoutPublishBase(cfg.PublishBaseURL); err != nil {
		return err
	}
	if len(cfg.Channels) > PlayoutMaxChannels {
		return fmt.Errorf("playout.channels must not exceed %d entries", PlayoutMaxChannels)
	}
	if cfg.Enabled && len(cfg.Channels) == 0 {
		return fmt.Errorf("playout.channels must not be empty when playout is enabled")
	}
	names := make(map[string]int, len(cfg.Channels))
	streamKeys := make(map[string]int, len(cfg.Channels))
	for i := range cfg.Channels {
		channel := cfg.Channels[i]
		prefix := fmt.Sprintf("playout.channels[%d]", i)
		name := strings.TrimSpace(channel.Name)
		if !playoutChannelNamePattern.MatchString(name) {
			return fmt.Errorf("%s.name must match %s", prefix, playoutChannelNamePattern.String())
		}
		if prev, ok := names[name]; ok {
			return fmt.Errorf("%s.name %q is duplicated (also playout.channels[%d])", prefix, name, prev)
		}
		names[name] = i
		streamKey := channel.ResolvedStreamKey()
		if err := validatePlayoutStreamKey(streamKey); err != nil {
			return fmt.Errorf("%s.stream_key %q %s", prefix, streamKey, err.Error())
		}
		if prev, ok := streamKeys[streamKey]; ok {
			return fmt.Errorf("%s.stream_key %q is duplicated (also playout.channels[%d])", prefix, streamKey, prev)
		}
		streamKeys[streamKey] = i
		if strings.TrimSpace(channel.Anchor) != "" {
			if _, err := time.Parse(time.RFC3339, strings.TrimSpace(channel.Anchor)); err != nil {
				return fmt.Errorf("%s.anchor must be an RFC 3339 timestamp", prefix)
			}
		}
		if len(channel.Items) == 0 {
			return fmt.Errorf("%s.items must not be empty", prefix)
		}
		if len(channel.Items) > PlayoutMaxItemsPerChannel {
			return fmt.Errorf("%s.items must not exceed %d entries", prefix, PlayoutMaxItemsPerChannel)
		}
		for j := range channel.Items {
			if err := validatePlayoutItem(channel.Items[j], fmt.Sprintf("%s.items[%d]", prefix, j)); err != nil {
				return err
			}
		}
	}
	return nil
}

func validatePlayoutPublishBase(base string) error {
	base = strings.TrimSpace(base)
	if base == "" {
		return nil
	}
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "rtmp" && parsed.Scheme != "rtmps") || parsed.Host == "" {
		return fmt.Errorf("playout.publish_base_url must be an rtmp:// or rtmps:// URL with a host")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("playout.publish_base_url must not contain a query or fragment")
	}
	return nil
}

func validatePlayoutStreamKey(key string) error {
	if strings.ContainsAny(key, " \t\r\n") {
		return fmt.Errorf("must not contain whitespace")
	}
	app, name, ok := strings.Cut(key, "/")
	if !ok || app == "" || name == "" || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") {
		return fmt.Errorf("must be <app>/<stream> with non-empty parts")
	}
	if len(key) > 200 {
		return fmt.Errorf("must not exceed 200 bytes")
	}
	return nil
}

func validatePlayoutItem(item PlayoutItemConfig, prefix string) error {
	source := item.PlayoutSource()
	if source == "" {
		return fmt.Errorf("%s must set exactly one of file, recording, or dvr", prefix)
	}
	if item.Duration <= 0 || item.Duration > PlayoutMaxItemDuration {
		return fmt.Errorf("%s.duration must be greater than 0 and at most %s", prefix, PlayoutMaxItemDuration)
	}
	if len(item.Title) > 256 {
		return fmt.Errorf("%s.title must not exceed 256 bytes", prefix)
	}
	if len(item.Description) > 1024 {
		return fmt.Errorf("%s.description must not exceed 1024 bytes", prefix)
	}
	switch source {
	case "file":
		if err := validatePlayoutRelativePath(item.File, "file"); err != nil {
			return fmt.Errorf("%s.file %s", prefix, err.Error())
		}
	case "recording":
		if err := validatePlayoutRelativePath(item.Recording, "recording"); err != nil {
			return fmt.Errorf("%s.recording %s", prefix, err.Error())
		}
	case "dvr":
		if err := validatePlayoutStreamKey(strings.TrimSpace(item.DVR)); err != nil {
			return fmt.Errorf("%s.dvr %s", prefix, err.Error())
		}
	}
	return nil
}

// validatePlayoutRelativePath requires a clean relative slash path without
// traversal segments. It is applied to configuration values; runtime access
// additionally resolves the path inside the configured root.
func validatePlayoutRelativePath(value, field string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("must not be blank")
	}
	if strings.ContainsAny(value, "\x00\r\n") {
		return fmt.Errorf("must not contain control characters")
	}
	if strings.HasPrefix(value, "/") || strings.HasPrefix(value, "\\") {
		return fmt.Errorf("must be a relative path")
	}
	if strings.Contains(value, "\\") {
		return fmt.Errorf("must use / separators")
	}
	clean := path.Clean(value)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return fmt.Errorf("must not contain .. traversal")
	}
	if path.IsAbs(clean) {
		return fmt.Errorf("must be a relative path")
	}
	_ = field
	return nil
}
