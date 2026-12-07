package gb28181

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
)

type lateAcceptDialog struct {
	final      *sip.Response
	done       chan struct{}
	closed     atomic.Bool
	closeCalls atomic.Int32
	byeCalls   atomic.Int32
}

func (d *lateAcceptDialog) Done() <-chan struct{} { return d.done }
func (d *lateAcceptDialog) Response() *sip.Response {
	if d.closed.Load() {
		return d.final
	}
	return nil
}
func (d *lateAcceptDialog) SendACK(context.Context) error { return nil }
func (d *lateAcceptDialog) SendBYE(context.Context) error { d.byeCalls.Add(1); return nil }
func (d *lateAcceptDialog) Close() {
	d.closed.Store(true)
	d.closeCalls.Add(1)
}

func TestWaitInviteResponseAnswersLateAcceptanceWithBYE(t *testing.T) {
	req := sip.NewRequest(sip.INVITE, sip.Uri{User: "channel", Host: "127.0.0.1"})
	dialog := &lateAcceptDialog{
		final: sip.NewResponseFromRequest(req, 200, "OK", nil),
		done:  make(chan struct{}),
	}
	err := waitInviteResponse(dialog, 10*time.Millisecond)
	if !errors.Is(err, errInviteTimeout) {
		t.Fatalf("waitInviteResponse error = %v, want timeout", err)
	}
	if got := dialog.byeCalls.Load(); got != 1 {
		t.Fatalf("BYE calls = %d, want 1 for a late 200 OK", got)
	}
	if !dialog.closed.Load() {
		t.Fatal("timed-out dialog was not closed")
	}
}

func TestWaitInviteResponseReturnsOnFinalResponse(t *testing.T) {
	done := make(chan struct{})
	close(done)
	dialog := &lateAcceptDialog{done: done}
	if err := waitInviteResponse(dialog, time.Second); err != nil {
		t.Fatalf("waitInviteResponse error = %v, want nil", err)
	}
	if got := dialog.byeCalls.Load(); got != 0 {
		t.Fatalf("BYE calls = %d, want 0", got)
	}
}
