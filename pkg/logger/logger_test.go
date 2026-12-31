package logger

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestInitSetsLevel(t *testing.T) {
	tests := []struct {
		input string
		want  slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"info", slog.LevelInfo},
		{"warn", slog.LevelWarn},
		{"warning", slog.LevelWarn},
		{"error", slog.LevelError},
		{"", slog.LevelInfo},
		{"INFO", slog.LevelInfo},
		{"unknown", slog.LevelInfo},
	}

	for _, tt := range tests {
		Init(tt.input)
		if !slog.Default().Enabled(nil, tt.want) {
			t.Errorf("Init(%q): expected level %v to be enabled", tt.input, tt.want)
		}
	}
}

func TestInitWithFormatJSON(t *testing.T) {
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	defer func() { os.Stderr = old }()

	InitWithFormat("warn", "json")
	slog.Info("hidden")
	slog.Warn("visible", "stream", "live/a")
	_ = w.Close()
	os.Stderr = old
	data, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("logged %d lines %q, want 1", len(lines), data)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
		t.Fatalf("log line is not JSON: %v (%q)", err, lines[0])
	}
	if entry["msg"] != "visible" || entry["level"] != "WARN" || entry["stream"] != "live/a" {
		t.Fatalf("entry = %v", entry)
	}
}

func TestInitWithFormatDefaultsToText(t *testing.T) {
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	defer func() { os.Stderr = old }()

	InitWithFormat("info", "")
	slog.Info("text line", "k", "v")
	_ = w.Close()
	os.Stderr = old
	data, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `msg="text line"`) || strings.HasPrefix(strings.TrimSpace(string(data)), "{") {
		t.Fatalf("text log = %q", data)
	}
	Init("info")
}
