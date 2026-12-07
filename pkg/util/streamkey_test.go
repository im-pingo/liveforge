package util

import "testing"

func TestValidStreamKey(t *testing.T) {
	valid := []string{"live/cam", "live/cam-1", "live/room_1/cam.2", "a", "live/zone/cam?variant#one%raw", "live/cam name"}
	for _, key := range valid {
		if !ValidStreamKey(key) {
			t.Errorf("ValidStreamKey(%q) = false, want true", key)
		}
	}
	invalid := []string{
		"", "/live/cam", "live//cam", "live/./cam", "live/../cam", "../cam",
		"live\\cam", "live/cam\n", "live/\x00cam", "live/cam\x7f",
	}
	for _, key := range invalid {
		if ValidStreamKey(key) {
			t.Errorf("ValidStreamKey(%q) = true, want false", key)
		}
	}
}
