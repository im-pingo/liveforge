package playout

import (
	"reflect"
	"strings"
	"testing"
)

func TestRenderConcatList(t *testing.T) {
	got, err := renderConcatList([]string{"/media/a b.ts", "/media/it's.mp4"})
	if err != nil {
		t.Fatalf("renderConcatList: %v", err)
	}
	want := "ffconcat version 1.0\nfile '/media/a b.ts'\nfile '/media/it'\\''s.mp4'\n"
	if got != want {
		t.Errorf("renderConcatList = %q, want %q", got, want)
	}
	if strings.Contains(got, "duration") {
		t.Errorf("concat list must not declare duration directives: %q", got)
	}
}

func TestRenderConcatListRejectsInvalidInput(t *testing.T) {
	cases := [][]string{
		nil,
		{},
		{""},
		{"/media/a.ts", ""},
		{"/media/line\nbreak.ts"},
		{"/media/cr\r.ts"},
		{"/media/nul\x00.ts"},
	}
	for _, paths := range cases {
		if _, err := renderConcatList(paths); err == nil {
			t.Errorf("renderConcatList(%q) = nil error, want error", paths)
		}
	}
}

func TestBuildFFmpegArgs(t *testing.T) {
	list := "/tmp/playout/news-1.ffconcat"
	pub := "rtmp://127.0.0.1:1935/playout/news"

	loopArgs := buildFFmpegArgs(pub, list, true)
	wantLoop := []string{
		"-hide_banner", "-loglevel", "warning", "-nostdin", "-re",
		"-stream_loop", "-1",
		"-f", "concat", "-safe", "0", "-i", list,
		"-c", "copy", "-f", "flv", pub,
	}
	if !reflect.DeepEqual(loopArgs, wantLoop) {
		t.Errorf("loop args = %q, want %q", loopArgs, wantLoop)
	}

	onceArgs := buildFFmpegArgs(pub, list, false)
	wantOnce := []string{
		"-hide_banner", "-loglevel", "warning", "-nostdin", "-re",
		"-f", "concat", "-safe", "0", "-i", list,
		"-c", "copy", "-f", "flv", pub,
	}
	if !reflect.DeepEqual(onceArgs, wantOnce) {
		t.Errorf("non-loop args = %q, want %q", onceArgs, wantOnce)
	}
}

func TestPublishURL(t *testing.T) {
	tests := []struct {
		base, key, want string
	}{
		{"rtmp://127.0.0.1:1935", "playout/news", "rtmp://127.0.0.1:1935/playout/news"},
		{"rtmp://127.0.0.1:1935/", "playout/news", "rtmp://127.0.0.1:1935/playout/news"},
		{"rtmps://example.com/live", "app/key", "rtmps://example.com/live/app/key"},
		{"rtmp://127.0.0.1:1935//", "/playout/news", "rtmp://127.0.0.1:1935/playout/news"},
	}
	for _, tt := range tests {
		if got := publishURL(tt.base, tt.key); got != tt.want {
			t.Errorf("publishURL(%q, %q) = %q, want %q", tt.base, tt.key, got, tt.want)
		}
	}
}

func TestRotateItems(t *testing.T) {
	items := []int{0, 1, 2, 3}
	if got := rotateOrder(4, 2, true); !reflect.DeepEqual(got, []int{2, 3, 0, 1}) {
		t.Errorf("rotate loop from 2 = %v", got)
	}
	if got := rotateOrder(4, 0, true); !reflect.DeepEqual(got, []int{0, 1, 2, 3}) {
		t.Errorf("rotate loop from 0 = %v", got)
	}
	if got := rotateOrder(4, 2, false); !reflect.DeepEqual(got, []int{2, 3}) {
		t.Errorf("rotate non-loop from 2 = %v", got)
	}
	if got := rotateOrder(4, 3, false); !reflect.DeepEqual(got, []int{3}) {
		t.Errorf("rotate non-loop from 3 = %v", got)
	}
	if got := rotateOrder(4, 3, true); !reflect.DeepEqual(got, []int{3, 0, 1, 2}) {
		t.Errorf("rotate loop from 3 = %v", got)
	}
	_ = items
}
