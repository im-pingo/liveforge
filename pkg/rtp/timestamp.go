package rtp

// TimestampUnwrapper converts 32-bit RTP timestamps into a 64-bit clock that
// survives wraparound and backwards resynchronization.
//
// RTP timestamps wrap every 2^32 ticks (about 13.25 hours at 90 kHz), and
// encoders may also restart their clock. Subtracting the first timestamp with
// unsigned arithmetic turns a small rewind into an almost-2^32 jump. Tracking
// each consecutive delta instead keeps forward wraparound exact and absorbs
// short reordering without moving the media clock backwards.
type TimestampUnwrapper struct {
	reference uint32
	ticks     int64
	have      bool
}

// Tick returns the clock position of ts relative to the first observed
// timestamp. clockRate bounds how large a backwards jump is still treated as
// reordering; a rewind of more than one second resets the epoch to zero.
func (u *TimestampUnwrapper) Tick(ts uint32, clockRate uint32) int64 {
	if !u.have {
		u.reference = ts
		u.have = true
		return 0
	}
	delta := int64(int32(ts - u.reference)) //nolint:gosec // intentional two's-complement step: the wrapped uint32 difference is the signed RTP delta
	u.reference = ts
	if delta >= 0 {
		u.ticks += delta
		return u.ticks
	}
	limit := int64(clockRate)
	if limit <= 0 {
		limit = 90000
	}
	if -delta > limit {
		u.ticks = 0
		return 0
	}
	// Small backwards steps are packet reordering; keep the clock steady so
	// downstream DTS never moves backwards.
	return u.ticks
}
