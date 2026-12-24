package capture

import (
	"context"
	"fmt"
	"io"
	"os/exec"

	"github.com/im-pingo/liveforge/core"
)

// commandFunc builds an external command. Tests replace it to run a stub
// decoder without requiring ffmpeg on the build host.
type commandFunc func(ctx context.Context, name string, args ...string) *exec.Cmd

const (
	snapshotMaxStderr   = 8 << 10
	snapshotJPEGQuality = "3"
)

// snapshotArgs returns the ffmpeg invocation that decodes one keyframe from an
// elementary stream on stdin and writes one JPEG to stdout.
func snapshotArgs(inputFormat string) []string {
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-nostats",
		"-f", inputFormat,
		"-i", "pipe:0",
		"-frames:v", "1",
		"-an",
		"-c:v", "mjpeg",
		"-q:v", snapshotJPEGQuality,
		"-f", "image2pipe",
		"pipe:1",
	}
}

// captureSnapshot produces one JPEG from the newest video keyframe in the GOP
// cache, falling back to waiting for the next keyframe when the cache has
// none. Decoding happens in an external ffmpeg process; liveforge only
// repackages encoded frames into Annex-B.
func (m *Module) captureSnapshot(ctx context.Context, stream *core.Stream, artifact *Artifact) error {
	cfg := m.cfg.Load()
	if cfg == nil || !cfg.Enabled {
		return errDisabled
	}

	snapshot, codec, parameterSets, err := snapshotSource(stream)
	if err != nil {
		return err
	}
	inputFormat, ok := ffmpegInputFormat(codec)
	if !ok {
		return errUnsupportedVideo
	}

	ctx, cancel := context.WithTimeout(ctx, cfg.SnapshotTimeout)
	defer cancel()

	keyframe, _ := latestCachedKeyframe(snapshot.ReplayFrames, codec)
	if keyframe == nil {
		keyframe, err = waitForKeyframe(ctx, stream, snapshot)
		if err != nil {
			return err
		}
	}
	payload, err := annexBFrame(keyframe)
	if err != nil {
		return err
	}

	cmd := m.command(ctx, cfg.FFmpegPath, snapshotArgs(inputFormat)...)
	stderr := &cappedBuffer{max: snapshotMaxStderr}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open ffmpeg stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("open ffmpeg stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg: %w", err)
	}

	// ffmpeg needs the parameter sets before the keyframe, then EOF to flush
	// the single image. Write errors are reported by Wait; a broken pipe means
	// ffmpeg rejected the input, and stderr carries the reason.
	writeErr := make(chan error, 1)
	go func() {
		_, err := stdin.Write(parameterSets)
		if err == nil {
			_, err = stdin.Write(payload)
		}
		closeErr := stdin.Close()
		if err == nil {
			err = closeErr
		}
		writeErr <- err
	}()

	data, readErr := io.ReadAll(io.LimitReader(stdout, cfg.MaxArtifactBytes+1))
	if readErr != nil || int64(len(data)) > cfg.MaxArtifactBytes {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if readErr != nil {
			return fmt.Errorf("read ffmpeg output: %w", readErr)
		}
		return errArtifactTooLarge
	}
	waitErr := cmd.Wait()
	if err := <-writeErr; err != nil && waitErr == nil {
		return fmt.Errorf("write ffmpeg input: %w", err)
	}
	if waitErr != nil {
		return fmt.Errorf("ffmpeg snapshot: %w: %s", waitErr, stderr.String())
	}
	if !isJPEG(data) {
		message := stderr.String()
		if message == "" {
			message = "no image produced"
		}
		return fmt.Errorf("ffmpeg snapshot: %s", message)
	}
	return m.store.writeFile(ctx, artifact, data)
}
