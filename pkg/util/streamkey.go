package util

import "strings"

// ValidStreamKey reports whether key is safe to embed in a storage path.
// Slash-separated segments must be non-empty and neither "." nor "..", so
// equivalent keys cannot alias the same directory. Absolute paths,
// backslashes and control characters are rejected; other printable
// characters are allowed because route builders escape them per segment.
func ValidStreamKey(key string) bool {
	if key == "" || len(key) > 512 || strings.HasPrefix(key, "/") || strings.Contains(key, "\\") {
		return false
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
		for _, r := range segment {
			if r < 0x20 || r == 0x7f {
				return false
			}
		}
	}
	return true
}
