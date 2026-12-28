package voiceai

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	wavHeaderSize = 44
	recordingName = "voiceai-"
	// duplexFrameMS is the flush cadence used to interleave caller and agent
	// audio into stereo frames at wall-clock pace.
	duplexFrameMS = 20
)

// callRecorder writes a bridged call as 16-bit PCM WAV: mono caller audio by
// default, or stereo (left caller, right agent) when duplex recording is
// enabled. Writes stop at the configured duration cap so a long call cannot
// fill the disk; the header is finalized on close.
type callRecorder struct {
	mu         sync.Mutex
	file       *os.File
	path       string
	dataBytes  int64
	maxBytes   int64
	closed     bool
	writeErr   error
	sampleRate int
	channels   int
	duplex     bool
	left       []byte
	right      []byte
	stop       chan struct{}
}

func newCallRecorder(dir string, maxDuration, retention time.Duration, sampleRate int, duplex bool) (*callRecorder, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create recording directory: %w", err)
	}
	pruneRecordings(dir, retention, time.Now())
	rate := normalizeSampleRate(sampleRate)
	channels := 1
	if duplex {
		channels = 2
	}
	name := fmt.Sprintf("%s%d-%s.wav", recordingName, time.Now().UnixNano(), uuid.NewString()[:8])
	path := filepath.Join(dir, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640) //nolint:gosec // the file name is generated locally
	if err != nil {
		return nil, fmt.Errorf("create recording: %w", err)
	}
	if _, err := file.Write(wavHeader(0, rate, channels)); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("write recording header: %w", err)
	}
	byteRate := rate * channels * 2
	maxBytes := int64(maxDuration) * int64(byteRate) / int64(time.Second)
	r := &callRecorder{
		file:       file,
		path:       path,
		maxBytes:   maxBytes,
		sampleRate: rate,
		channels:   channels,
		duplex:     duplex,
	}
	if duplex {
		r.stop = make(chan struct{})
		go r.flushLoop(r.stop)
	}
	return r, nil
}

// write appends one caller PCM16 chunk, clamped to the remaining duration
// budget. Duplex recorders buffer the caller channel until the next flush.
func (r *callRecorder) write(pcm []byte) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.maxBytes <= 0 {
		return
	}
	if r.duplex {
		r.left = append(r.left, pcm...)
		r.flushReadyDuplexLocked()
		return
	}
	r.writeMonoLocked(pcm)
}

// writeAgent appends one agent (voice backend) PCM16 chunk to the right
// channel. It is a no-op for mono recordings.
func (r *callRecorder) writeAgent(pcm []byte) {
	if r == nil || !r.duplex {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.maxBytes <= 0 {
		return
	}
	r.right = append(r.right, pcm...)
	r.flushReadyDuplexLocked()
}

func (r *callRecorder) writeMonoLocked(pcm []byte) {
	remaining := r.maxBytes - r.dataBytes
	if remaining <= 0 {
		return
	}
	if int64(len(pcm)) > remaining {
		pcm = pcm[:remaining]
	}
	n, err := r.file.Write(pcm)
	r.dataBytes += int64(n)
	if err != nil && r.writeErr == nil {
		r.writeErr = err
	}
}

func (r *callRecorder) flushLoop(stop <-chan struct{}) {
	ticker := time.NewTicker(duplexFrameMS * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			r.mu.Lock()
			if !r.closed {
				r.flushDuplexLocked()
			}
			r.mu.Unlock()
		}
	}
}

func (r *callRecorder) frameBytes() int {
	frameBytes := r.sampleRate * 2 / 1000 * duplexFrameMS
	if frameBytes < 2 {
		frameBytes = 2
	}
	return frameBytes
}

// flushReadyDuplexLocked writes full 20 ms frames while both sides have a
// full frame buffered. One-sided audio waits for the wall-clock tick so
// silence on the other side is preserved in the recording.
func (r *callRecorder) flushReadyDuplexLocked() {
	frameBytes := r.frameBytes()
	for len(r.left) >= frameBytes && len(r.right) >= frameBytes {
		r.writeDuplexLocked(frameBytes / 2)
	}
}

// flushDuplexLocked writes one tick worth of interleaved stereo frames. Each
// side contributes at most one 20 ms frame; a side without audio is padded
// with silence.
func (r *callRecorder) flushDuplexLocked() {
	frameBytes := r.frameBytes()
	n := len(r.left)
	if len(r.right) > n {
		n = len(r.right)
	}
	if n > frameBytes {
		n = frameBytes
	}
	n &^= 1
	if n == 0 {
		return
	}
	r.writeDuplexLocked(n / 2)
}

func (r *callRecorder) writeDuplexLocked(samples int) {
	leftSamples := len(r.left) / 2
	rightSamples := len(r.right) / 2
	if leftSamples > samples {
		leftSamples = samples
	}
	if rightSamples > samples {
		rightSamples = samples
	}
	remainingFrames := (r.maxBytes - r.dataBytes) / 4
	if remainingFrames <= 0 {
		r.left, r.right = nil, nil
		return
	}
	if int64(samples) > remainingFrames {
		samples = int(remainingFrames)
	}
	if leftSamples > samples {
		leftSamples = samples
	}
	if rightSamples > samples {
		rightSamples = samples
	}
	if samples <= 0 {
		r.left, r.right = nil, nil
		return
	}
	buf := make([]byte, samples*4)
	for i := 0; i < leftSamples; i++ {
		copy(buf[i*4:i*4+2], r.left[i*2:i*2+2])
	}
	for i := 0; i < rightSamples; i++ {
		copy(buf[i*4+2:i*4+4], r.right[i*2:i*2+2])
	}
	n, err := r.file.Write(buf)
	r.dataBytes += int64(n)
	if err != nil && r.writeErr == nil {
		r.writeErr = err
	}
	r.left = trimRecordingPrefix(r.left, leftSamples*2)
	r.right = trimRecordingPrefix(r.right, rightSamples*2)
}

func trimRecordingPrefix(buf []byte, n int) []byte {
	if n >= len(buf) {
		return nil
	}
	if n <= 0 {
		return buf
	}
	return append([]byte(nil), buf[n:]...)
}

// finalize flushes buffered duplex audio, rewrites the RIFF sizes, syncs, and
// closes the file.
func (r *callRecorder) finalize() (string, time.Duration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return r.path, r.duration(), nil
	}
	r.closed = true
	if r.stop != nil {
		close(r.stop)
		r.stop = nil
	}
	if r.duplex {
		samples := len(r.left) / 2
		if right := len(r.right) / 2; right > samples {
			samples = right
		}
		if samples > 0 {
			r.writeDuplexLocked(samples)
		}
	}
	var headerErr error
	if _, err := r.file.Seek(0, io.SeekStart); err != nil {
		headerErr = err
	} else if _, err := r.file.Write(wavHeader(uint32(r.dataBytes), r.sampleRate, r.channels)); err != nil { //nolint:gosec // bounded by max_duration
		headerErr = err
	}
	syncErr := r.file.Sync()
	closeErr := r.file.Close()
	return r.path, r.duration(), errors.Join(r.writeErr, headerErr, syncErr, closeErr)
}

func (r *callRecorder) byteRate() int {
	return r.sampleRate * r.channels * 2
}

func (r *callRecorder) duration() time.Duration {
	return time.Duration(r.dataBytes) * time.Second / time.Duration(r.byteRate())
}

// size reports how many audio bytes have been written.
func (r *callRecorder) size() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dataBytes
}

func wavHeader(dataBytes uint32, sampleRate, channels int) []byte {
	if channels != 2 {
		channels = 1
	}
	rate := normalizeSampleRate(sampleRate)
	byteRate := rate * channels * 2
	header := make([]byte, wavHeaderSize)
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], 36+dataBytes)
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(header[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(header[24:28], uint32(rate))     //nolint:gosec // rate is one of the supported sample rates
	binary.LittleEndian.PutUint32(header[28:32], uint32(byteRate)) //nolint:gosec // bounded by supported sample rates
	binary.LittleEndian.PutUint16(header[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(header[34:36], 16)
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], dataBytes)
	return header
}

// pruneRecordings removes expired local recordings. Errors are ignored: a
// stale file must never prevent a new call from recording.
func pruneRecordings(dir string, retention time.Duration, now time.Time) {
	if retention <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-retention)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, recordingName) || !strings.HasSuffix(name, ".wav") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// finishRecording finalizes the caller audio, transcribes it when configured,
// and archives it to S3 when selected.
func (b *bridge) finishRecording() {
	if b.recorder == nil {
		return
	}
	path, duration, err := b.recorder.finalize()
	if err != nil {
		b.module.setLastError("voiceai recording: " + err.Error())
		return
	}
	if duration <= 0 {
		_ = os.Remove(path)
		return
	}
	b.module.processRecording(b.key, b.callID, path, duration)
}
