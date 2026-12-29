package restream

import (
	"net/url"
	"path"
	"strings"

	"github.com/im-pingo/liveforge/config"
)

const defaultDubSuffix = "@dub-"

// streamInfo is the per-stream view used to expand destination URL templates.
type streamInfo struct {
	// key is the full publishing stream key (for example live/demo or
	// live/demo@dub-ja).
	key string
	// name is the stream name: the part of the key after the first slash.
	name string
	// primaryKey and primaryName identify the primary stream; they equal key
	// and name for non-dub streams.
	primaryKey  string
	primaryName string
	// lang is the canonical dub language for companion streams.
	lang string
}

func newStreamInfo(key, suffix string) streamInfo {
	info := streamInfo{key: key, name: streamName(key), primaryKey: key, primaryName: streamName(key)}
	if primary, lang, ok := splitDubStreamKey(key, suffix); ok {
		info.primaryKey = primary
		info.primaryName = streamName(primary)
		info.lang = lang
	}
	return info
}

func streamName(key string) string {
	if idx := strings.Index(key, "/"); idx >= 0 {
		return key[idx+1:]
	}
	return key
}

// splitDubStreamKey splits a dub companion stream key
// ("<primary><suffix><language>") into its primary key and canonical language.
// The language must already be canonical and must not be "und".
func splitDubStreamKey(key, suffix string) (primary, lang string, ok bool) {
	if suffix == "" || len(key) <= len(suffix) {
		return "", "", false
	}
	idx := strings.LastIndex(key, suffix)
	if idx <= 0 {
		return "", "", false
	}
	raw := key[idx+len(suffix):]
	norm, valid := config.NormalizeLanguageTag(raw)
	if !valid || norm != raw || strings.EqualFold(norm, "und") {
		return "", "", false
	}
	return key[:idx], norm, true
}

// destination is a compiled restream destination from configuration.
type destination struct {
	name          string
	preset        string
	url           string
	streamKey     string
	pattern       string
	dub           string
	backupURLs    []string
	failoverAfter int
	enabled       bool
}

func compileDestinations(cfg *config.RestreamConfig) []*destination {
	if cfg == nil {
		return nil
	}
	defaultPattern := cfg.StreamPattern
	if defaultPattern == "" {
		defaultPattern = "*"
	}
	out := make([]*destination, 0, len(cfg.Destinations))
	for _, dc := range cfg.Destinations {
		preset := strings.ToLower(strings.TrimSpace(dc.Preset))
		if preset == "" {
			preset = config.RestreamPresetCustom
		}
		pattern := dc.StreamPattern
		if pattern == "" {
			pattern = defaultPattern
		}
		dub := ""
		if dc.Dub != "" {
			if norm, ok := config.NormalizeLanguageTag(dc.Dub); ok {
				dub = norm
			}
		}
		failoverAfter := dc.FailoverAfter
		if failoverAfter == 0 {
			failoverAfter = 3
		}
		out = append(out, &destination{
			name:          dc.Name,
			preset:        preset,
			url:           dc.URL,
			streamKey:     dc.StreamKey,
			pattern:       pattern,
			dub:           dub,
			backupURLs:    append([]string(nil), dc.BackupURLs...),
			failoverAfter: failoverAfter,
			enabled:       dc.DestinationEnabled(),
		})
	}
	return out
}

// matches reports whether the destination receives info's stream. Destinations
// with dub receive only the matching companion stream; destinations without
// dub never receive companion streams. A bare "*" pattern matches every
// stream, following the convention used by analyze, moderation, and quota.
func (d *destination) matches(info streamInfo) bool {
	if !d.enabled {
		return false
	}
	if d.dub != "" {
		if info.lang == "" || !strings.EqualFold(info.lang, d.dub) {
			return false
		}
	} else if info.lang != "" {
		return false
	}
	if d.pattern == "" || d.pattern == "*" {
		return true
	}
	matched, err := path.Match(d.pattern, info.primaryKey)
	return err == nil && matched
}

// protocol returns the relay protocol of the destination's primary target.
func (d *destination) protocol() string {
	target := d.primaryURL(streamInfo{key: "live/probe", name: "probe", primaryKey: "live/probe", primaryName: "probe", lang: "ja"})
	switch {
	case strings.HasPrefix(target, "rtmps://"):
		return "rtmps"
	case strings.HasPrefix(target, "srt://"):
		return "srt"
	default:
		return "rtmp"
	}
}

// primaryURL resolves the destination's primary target URL for info.
func (d *destination) primaryURL(info streamInfo) string {
	if d.preset != config.RestreamPresetCustom {
		base := d.url
		if base == "" {
			base = config.RestreamPresetBase(d.preset)
		}
		return strings.TrimRight(base, "/") + "/" + d.streamKey
	}
	return expandTemplate(d.url, info)
}

// targetURLs resolves the primary target followed by backup targets.
func (d *destination) targetURLs(info streamInfo) []string {
	targets := make([]string, 0, 1+len(d.backupURLs))
	targets = append(targets, d.primaryURL(info))
	for _, backup := range d.backupURLs {
		targets = append(targets, expandTemplate(backup, info))
	}
	return targets
}

// redactedEndpoint returns a safe display form of the primary target.
func (d *destination) redactedEndpoint() string {
	probe := streamInfo{key: "live/probe", name: "probe", primaryKey: "live/probe", primaryName: "probe", lang: "ja"}
	return redactEndpoint(d.primaryURL(probe))
}

var placeholderReplacer = strings.NewReplacer(
	"{key}", "\x00key\x00",
	"{primary}", "\x00primary\x00",
	"{stream}", "\x00stream\x00",
	"{lang}", "\x00lang\x00",
)

// expandTemplate fills stream placeholders in a URL template. Templates
// without a stream placeholder get the stream name appended to the URL path
// so configured base URLs behave like cluster forward targets.
func expandTemplate(template string, info streamInfo) string {
	hasPlaceholder := strings.Contains(template, "{stream}") || strings.Contains(template, "{primary}") ||
		strings.Contains(template, "{key}") || strings.Contains(template, "{lang}")
	if !hasPlaceholder {
		return appendStreamName(template, info.name)
	}
	replaced := placeholderReplacer.Replace(template)
	replaced = strings.ReplaceAll(replaced, "\x00key\x00", info.key)
	replaced = strings.ReplaceAll(replaced, "\x00primary\x00", info.primaryName)
	replaced = strings.ReplaceAll(replaced, "\x00stream\x00", info.name)
	replaced = strings.ReplaceAll(replaced, "\x00lang\x00", info.lang)
	return replaced
}

func appendStreamName(rawURL, name string) string {
	suffix := ""
	if idx := strings.IndexAny(rawURL, "?#"); idx >= 0 {
		suffix = rawURL[idx:]
		rawURL = rawURL[:idx]
	}
	return strings.TrimRight(rawURL, "/") + "/" + name + suffix
}

func redactEndpoint(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/***"
}
