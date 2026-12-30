package playout

import (
	"errors"
	"fmt"
	"strings"
)

// renderConcatList renders an ffconcat playlist for the given media files.
// Duration directives are deliberately omitted: with stream copy, a declared
// duration that differs from the media runtime produces timestamp gaps or
// non-monotonic DTS. ffmpeg therefore advances the list using the real media
// timestamps, while the declared item durations drive only the EPG schedule.
func renderConcatList(paths []string) (string, error) {
	if len(paths) == 0 {
		return "", errors.New("playout: no media files to play")
	}
	var b strings.Builder
	b.WriteString("ffconcat version 1.0\n")
	for _, p := range paths {
		if p == "" {
			return "", errors.New("playout: empty media path")
		}
		if strings.ContainsAny(p, "\r\n\x00") {
			return "", fmt.Errorf("playout: media path contains unsupported characters: %q", p)
		}
		b.WriteString("file '")
		// ffmpeg tokenizes single-quoted strings shell-style: close the quote,
		// emit an escaped quote, and reopen it.
		b.WriteString(strings.ReplaceAll(p, "'", `'\''`))
		b.WriteString("'\n")
	}
	return b.String(), nil
}

// buildFFmpegArgs builds the ffmpeg invocation that publishes the concat list
// to the local RTMP listener at native frame rate without re-encoding.
func buildFFmpegArgs(publishURL, listPath string, loop bool) []string {
	args := []string{"-hide_banner", "-loglevel", "warning", "-nostdin", "-re"}
	if loop {
		args = append(args, "-stream_loop", "-1")
	}
	args = append(args, "-f", "concat", "-safe", "0", "-i", listPath, "-c", "copy", "-f", "flv", publishURL)
	return args
}

// publishURL appends a stream key to an ingest base URL.
func publishURL(base, streamKey string) string {
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(streamKey, "/")
}
