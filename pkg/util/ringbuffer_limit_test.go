package util

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestRingBufferSize(t *testing.T) {
	if got := NewRingBuffer[int](7).Size(); got != 7 {
		t.Fatalf("Size() = %d, want 7", got)
	}
	if got := NewRingBuffer[int](0).Size(); got != 1 {
		t.Fatalf("Size() for zero capacity = %d, want 1", got)
	}
}

func TestRingReaderWithLimitStopsAtLimitAndResumesOnNotify(t *testing.T) {
	rb := NewRingBuffer[int](16)
	for i := 0; i < 10; i++ {
		rb.Write(i)
	}
	var limit atomic.Int64
	limit.Store(5)
	reader := rb.NewReaderAtWithLimit(0, &limit)

	for want := 0; want < 5; want++ {
		got, ok := reader.TryRead()
		if !ok || got != want {
			t.Fatalf("TryRead() = (%d, %v), want (%d, true)", got, ok, want)
		}
	}
	if got, ok := reader.TryRead(); ok {
		t.Fatalf("TryRead() past limit = (%d, true), want no data", got)
	}

	limit.Store(8)
	rb.Notify()
	for want := 5; want < 8; want++ {
		got, ok := reader.TryRead()
		if !ok || got != want {
			t.Fatalf("TryRead() = (%d, %v), want (%d, true)", got, ok, want)
		}
	}
	if got, ok := reader.TryRead(); ok {
		t.Fatalf("TryRead() past new limit = (%d, true), want no data", got)
	}
	if reader.ReadCursor() != 8 {
		t.Fatalf("ReadCursor() = %d, want 8", reader.ReadCursor())
	}
}

func TestRingReaderWithLimitClampsToWriteCursor(t *testing.T) {
	rb := NewRingBuffer[int](8)
	rb.Write(1)
	rb.Write(2)
	var limit atomic.Int64
	limit.Store(100)
	reader := rb.NewReaderAtWithLimit(0, &limit)
	if got, ok := reader.TryRead(); !ok || got != 1 {
		t.Fatalf("TryRead() = (%d, %v), want (1, true)", got, ok)
	}
	if got, ok := reader.TryRead(); !ok || got != 2 {
		t.Fatalf("TryRead() = (%d, %v), want (2, true)", got, ok)
	}
	if got, ok := reader.TryRead(); ok {
		t.Fatalf("TryRead() past write cursor = (%d, true), want no data", got)
	}
}

func TestRingReaderWithLimitReportsOverwrite(t *testing.T) {
	rb := NewRingBuffer[int](4)
	for i := 0; i < 10; i++ {
		rb.Write(i)
	}
	var limit atomic.Int64
	limit.Store(8)
	reader := rb.NewReaderAtWithLimit(0, &limit)
	result := reader.TryReadResult()
	if !result.OK || result.Value != 6 || result.Overwritten != 6 {
		t.Fatalf("TryReadResult() = %+v, want value 6 overwritten 6", result)
	}
	result = reader.TryReadResult()
	if !result.OK || result.Value != 7 || result.Overwritten != 0 {
		t.Fatalf("TryReadResult() = %+v, want value 7 overwritten 0", result)
	}
	if result = reader.TryReadResult(); result.OK {
		t.Fatalf("TryReadResult() = %+v, want no data at limit", result)
	}
}

func TestRingReaderWithLimitReadResultContextWakesOnNotify(t *testing.T) {
	rb := NewRingBuffer[int](8)
	rb.Write(42)
	var limit atomic.Int64
	reader := rb.NewReaderAtWithLimit(0, &limit)
	defer reader.Close()

	type outcome struct {
		result RingReadResult[int]
	}
	done := make(chan outcome, 1)
	go func() {
		done <- outcome{result: reader.ReadResultContext(context.Background())}
	}()

	select {
	case out := <-done:
		t.Fatalf("read returned before limit advanced: %+v", out.result)
	case <-time.After(30 * time.Millisecond):
	}

	limit.Store(1)
	rb.Notify()

	select {
	case out := <-done:
		if !out.result.OK || out.result.Value != 42 {
			t.Fatalf("ReadResultContext() = %+v, want (42, true)", out.result)
		}
	case <-time.After(time.Second):
		t.Fatal("ReadResultContext did not wake after Notify")
	}
}

func TestRingReaderWithLimitReadContextHonorsCancellation(t *testing.T) {
	rb := NewRingBuffer[int](8)
	rb.Write(1)
	var limit atomic.Int64
	reader := rb.NewReaderAtWithLimit(0, &limit)
	defer reader.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() {
		_, ok := reader.ReadContext(ctx)
		done <- ok
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("ReadContext returned a value after cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("ReadContext did not unblock after cancellation")
	}
}

func TestRingReaderWithLimitWaitContext(t *testing.T) {
	rb := NewRingBuffer[int](8)
	rb.Write(1)
	var limit atomic.Int64
	reader := rb.NewReaderAtWithLimit(0, &limit)
	defer reader.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if reader.WaitContext(ctx) {
		t.Fatal("WaitContext returned true before limit advanced")
	}
	if reader.ReadCursor() != 0 {
		t.Fatalf("WaitContext consumed a position: cursor=%d", reader.ReadCursor())
	}

	done := make(chan bool, 1)
	go func() {
		done <- reader.WaitContext(context.Background())
	}()
	select {
	case ready := <-done:
		t.Fatalf("WaitContext returned %v before limit advanced", ready)
	case <-time.After(20 * time.Millisecond):
	}

	limit.Store(1)
	rb.Notify()
	select {
	case ready := <-done:
		if !ready {
			t.Fatal("WaitContext returned false after limit advanced")
		}
	case <-time.After(time.Second):
		t.Fatal("WaitContext did not wake after Notify")
	}
	if reader.ReadCursor() != 0 {
		t.Fatalf("WaitContext consumed a position: cursor=%d", reader.ReadCursor())
	}
}

func TestRingReaderWithLimitLagAndAdvanceToLive(t *testing.T) {
	rb := NewRingBuffer[int](8)
	for i := 0; i < 10; i++ {
		rb.Write(i)
	}
	var limit atomic.Int64
	limit.Store(4)
	reader := rb.NewReaderAtWithLimit(0, &limit)
	if got := reader.Lag(); got != 0.5 {
		t.Fatalf("Lag() = %v, want 0.5", got)
	}
	if advanced := reader.AdvanceToLive(); advanced != 4 {
		t.Fatalf("AdvanceToLive() = %d, want 4", advanced)
	}
	if reader.ReadCursor() != 4 {
		t.Fatalf("ReadCursor() = %d, want 4", reader.ReadCursor())
	}
	if got, ok := reader.TryRead(); ok {
		t.Fatalf("TryRead() after AdvanceToLive at limit = (%d, true), want no data", got)
	}
	limit.Store(5)
	if got, ok := reader.TryRead(); !ok || got != 4 {
		t.Fatalf("TryRead() after limit advance = (%d, %v), want (4, true)", got, ok)
	}
}

func TestRingReaderTransformDropsAndReplaces(t *testing.T) {
	rb := NewRingBuffer[int](8)
	for i := 0; i < 5; i++ {
		rb.Write(i)
	}
	reader := rb.NewReaderAt(0)
	reader.SetTransform(func(v int) (int, bool) {
		if v%2 == 0 {
			return 0, false
		}
		return v * 10, true
	})
	defer reader.Close()

	got, ok := reader.ReadContext(context.Background())
	if !ok || got != 10 {
		t.Fatalf("first transformed read = (%d, %v), want (10, true)", got, ok)
	}
	got, ok = reader.ReadContext(context.Background())
	if !ok || got != 30 {
		t.Fatalf("second transformed read = (%d, %v), want (30, true)", got, ok)
	}
	if _, ok = reader.TryRead(); ok {
		t.Fatal("expected all remaining values to be dropped by transform")
	}
	if reader.ReadCursor() != 5 {
		t.Fatalf("ReadCursor() = %d, want 5 after dropping", reader.ReadCursor())
	}
}

func TestRingReaderTransformWaitsForNextValue(t *testing.T) {
	rb := NewRingBuffer[int](8)
	reader := rb.NewReaderAt(0)
	reader.SetTransform(func(v int) (int, bool) {
		if v < 0 {
			return 0, false
		}
		return v, true
	})
	defer reader.Close()
	rb.Write(-1)
	done := make(chan int, 1)
	go func() {
		got, ok := reader.Read()
		if ok {
			done <- got
		}
	}()
	select {
	case got := <-done:
		t.Fatalf("transform should have dropped -1, got %d", got)
	case <-time.After(30 * time.Millisecond):
	}
	rb.Write(7)
	select {
	case got := <-done:
		if got != 7 {
			t.Fatalf("got %d, want 7", got)
		}
	case <-time.After(time.Second):
		t.Fatal("reader did not return after a kept value was written")
	}
}
