//go:build !audiocodec

package audiocodec

// FFmpegEnabled reports whether the FFmpeg-backed codec backend is compiled
// in. Builds without the audiocodec tag only carry codecs implemented in pure
// Go by their consumers.
func FFmpegEnabled() bool { return false }
