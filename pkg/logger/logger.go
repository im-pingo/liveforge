package logger

import (
	"log/slog"
	"os"
	"strings"
)

// Init configures the default slog logger based on the given log level string.
// Supported levels: "debug", "info", "warn", "error". Default: "info".
func Init(level string) {
	InitWithFormat(level, "text")
}

// InitWithFormat configures the default slog logger with the given level and
// output format. Supported formats: "text" (default) and "json".
func InitWithFormat(level, format string) {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{
		Level: lvl,
	}
	var handler slog.Handler
	if strings.EqualFold(strings.TrimSpace(format), "json") {
		handler = slog.NewJSONHandler(os.Stderr, opts)
	} else {
		handler = slog.NewTextHandler(os.Stderr, opts)
	}
	slog.SetDefault(slog.New(handler))
}
