package rtp

import "testing"

func TestTimestampUnwrapperAccumulatesAcrossWrap(t *testing.T) {
	var u TimestampUnwrapper
	if got := u.Tick(0xFFFFFF00, 90000); got != 0 {
		t.Fatalf("first tick = %d, want 0", got)
	}
	if got := u.Tick(0x00000100, 90000); got != 512 {
		t.Fatalf("wrapped tick = %d, want 512", got)
	}
}

func TestTimestampUnwrapperAccumulatesBeyond32Bits(t *testing.T) {
	var u TimestampUnwrapper
	steps := []uint32{0, 0x7FFFFFFF, 0x80000000, 0x80000001}
	want := []int64{0, 2147483647, 2147483648, 2147483649}
	for i, ts := range steps {
		if got := u.Tick(ts, 90000); got != want[i] {
			t.Fatalf("tick %d = %d, want %d", i, got, want[i])
		}
	}
}

func TestTimestampUnwrapperHoldsSmallRewind(t *testing.T) {
	var u TimestampUnwrapper
	u.Tick(58000, 48000)
	if got := u.Tick(50000, 48000); got != 0 {
		t.Fatalf("small rewind advanced the clock to %d, want 0", got)
	}
	if got := u.Tick(51024, 48000); got != 1024 {
		t.Fatalf("post-rewind tick = %d, want 1024", got)
	}
}

func TestTimestampUnwrapperResetsAfterLargeRewind(t *testing.T) {
	var u TimestampUnwrapper
	u.Tick(0, 48000)
	if got := u.Tick(96000, 48000); got != 96000 {
		t.Fatalf("forward tick = %d, want 96000", got)
	}
	if got := u.Tick(0, 48000); got != 0 {
		t.Fatalf("large rewind tick = %d, want reset to 0", got)
	}
	if got := u.Tick(1024, 48000); got != 1024 {
		t.Fatalf("tick after reset = %d, want 1024", got)
	}
}

func TestFrameTimestampAdvancesPerAccessUnit(t *testing.T) {
	pkt := aacHBRPacket(t, 100, []byte{1}, []byte{2}, []byte{3})
	d := &AACDepacketizer{}
	for i := 0; i < 3; i++ {
		if got, want := FrameTimestamp(d, pkt, i), pkt.Timestamp+uint32(i*1024); got != want {
			t.Fatalf("frame %d timestamp = %d, want %d", i, got, want)
		}
	}
}
