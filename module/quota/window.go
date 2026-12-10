package quota

import "time"

// windowBuckets bounds cost-metric memory at one small record per slot per
// tenant. With the default one-hour window each bucket covers one minute.
const windowBuckets = 60

type metricBucket struct {
	slot         int64
	captureBytes int64
	analyzeBytes int64
	voiceSeconds int64
}

// rollingWindow keeps cost metrics in a fixed number of time buckets so memory
// stays bounded regardless of traffic. A bucket resets when its slot is reused,
// so expiration needs no background goroutine.
type rollingWindow struct {
	bucketNanos int64
	buckets     []metricBucket
}

func newRollingWindow(window time.Duration) *rollingWindow {
	if window <= 0 {
		window = time.Hour
	}
	bucketNanos := int64(window) / windowBuckets
	if bucketNanos <= 0 {
		bucketNanos = int64(time.Second)
	}
	return &rollingWindow{
		bucketNanos: bucketNanos,
		buckets:     make([]metricBucket, windowBuckets),
	}
}

func (w *rollingWindow) bucket(now time.Time) *metricBucket {
	slot := now.UnixNano() / w.bucketNanos
	b := &w.buckets[int(slot%int64(len(w.buckets)))]
	if b.slot != slot {
		*b = metricBucket{slot: slot}
	}
	return b
}

func (w *rollingWindow) add(now time.Time, captureBytes, analyzeBytes, voiceSeconds int64) {
	if w == nil || (captureBytes == 0 && analyzeBytes == 0 && voiceSeconds == 0) {
		return
	}
	b := w.bucket(now)
	b.captureBytes += captureBytes
	b.analyzeBytes += analyzeBytes
	b.voiceSeconds += voiceSeconds
}

// totals sums the live buckets. Slots older than the window are ignored even
// before their bucket is reused.
func (w *rollingWindow) totals(now time.Time) (captureBytes, analyzeBytes, voiceSeconds int64) {
	if w == nil || w.bucketNanos <= 0 {
		return 0, 0, 0
	}
	slot := now.UnixNano() / w.bucketNanos
	oldest := slot - int64(len(w.buckets)) + 1
	for i := range w.buckets {
		b := &w.buckets[i]
		if b.slot < oldest || b.slot > slot {
			continue
		}
		captureBytes += b.captureBytes
		analyzeBytes += b.analyzeBytes
		voiceSeconds += b.voiceSeconds
	}
	return captureBytes, analyzeBytes, voiceSeconds
}
