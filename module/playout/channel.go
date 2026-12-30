package playout

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"github.com/im-pingo/liveforge/config"
)

const (
	stateDisabled   = "disabled"
	stateStopped    = "stopped"
	stateScheduled  = "scheduled"
	stateRunning    = "running"
	stateRestarting = "restarting"
	stateFinished   = "finished"

	timerRestart   = "restart"
	timerScheduled = "scheduled"
)

type controlAction int

const (
	actionStart controlAction = iota
	actionStop
	actionSwitch
)

type controlRequest struct {
	action controlAction
	index  int
	next   bool
	done   chan struct{}
}

// channelState is the immutable supervisor snapshot published for status
// reads from HTTP handler goroutines.
type channelState struct {
	state     string
	anchor    time.Time
	pid       int
	startedAt time.Time
	restarts  uint64
	switches  uint64
	lastError string
}

// ChannelStatus is the management representation of one playout channel.
type ChannelStatus struct {
	Name      string     `json:"name"`
	StreamKey string     `json:"stream_key"`
	Enabled   bool       `json:"enabled"`
	Loop      bool       `json:"loop"`
	State     string     `json:"state"`
	Anchor    time.Time  `json:"anchor"`
	ItemIndex int        `json:"item_index"`
	ItemCount int        `json:"item_count"`
	Current   *Program   `json:"current"`
	Next      *Program   `json:"next"`
	PID       int        `json:"pid,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	Restarts  uint64     `json:"restarts"`
	Switches  uint64     `json:"switches"`
	LastError string     `json:"last_error,omitempty"`
}

// channelRunner supervises one playout channel's ffmpeg process. A single
// goroutine owns the loop state; HTTP handlers only read the atomic snapshot
// and send control requests on reqs.
type channelRunner struct {
	m         *Module
	cfg       config.PlayoutChannelConfig
	streamKey string
	loop      bool
	disabled  bool
	anchor    time.Time

	reqs chan controlRequest
	snap atomic.Pointer[channelState]
}

type runningProc struct {
	cmd      *exec.Cmd
	cancel   context.CancelFunc
	done     chan error
	stderr   *tailBuffer
	listPath string
}

// loopState is owned exclusively by the runner goroutine.
type loopState struct {
	sched     *schedule
	state     string
	proc      *runningProc
	timer     *time.Timer
	timerC    <-chan time.Time
	timerKind string
	restarts  uint64
	switches  uint64
	lastError string
	startedAt time.Time
}

func newChannelRunner(m *Module, cfg config.PlayoutChannelConfig, disabled bool, now time.Time) *channelRunner {
	r := &channelRunner{
		m:         m,
		cfg:       cfg,
		streamKey: cfg.ResolvedStreamKey(),
		loop:      cfg.ChannelLoop(),
		disabled:  disabled,
		reqs:      make(chan controlRequest),
	}
	anchor := now
	if raw := strings.TrimSpace(cfg.Anchor); raw != "" {
		if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
			anchor = parsed
		}
	}
	r.anchor = anchor

	initial := &channelState{state: stateStopped, anchor: anchor}
	if disabled {
		initial.state = stateDisabled
	} else if !r.loop {
		if now.Before(anchor) {
			initial.state = stateScheduled
		} else if _, ok := newSchedule(cfg, anchor).at(now); !ok {
			initial.state = stateFinished
		}
	}
	r.snap.Store(initial)
	return r
}

// status builds the management view from the last published snapshot. The
// schedule is immutable configuration plus the snapshot anchor, so the
// current and next programs are projected at read time.
func (r *channelRunner) status() ChannelStatus {
	snap := r.snap.Load()
	cs := ChannelStatus{
		Name:      r.cfg.Name,
		StreamKey: r.streamKey,
		Enabled:   !r.disabled,
		Loop:      r.loop,
		State:     snap.state,
		Anchor:    snap.anchor.UTC(),
		ItemIndex: -1,
		ItemCount: len(r.cfg.Items),
		PID:       snap.pid,
		Restarts:  snap.restarts,
		Switches:  snap.switches,
		LastError: snap.lastError,
	}
	if !snap.startedAt.IsZero() {
		started := snap.startedAt.UTC()
		cs.StartedAt = &started
	}
	if r.disabled {
		return cs
	}
	sched := newSchedule(r.cfg, snap.anchor)
	switch snap.state {
	case stateRunning:
		if current, ok := sched.at(r.m.now()); ok {
			cs.ItemIndex = current.Index
			prog := sched.program(r.cfg.Name, r.streamKey, current.Index, current.Start)
			cs.Current = &prog
			if nextIndex, nextStart, ok := sched.nextProgram(current.Index, current.Start); ok {
				next := sched.program(r.cfg.Name, r.streamKey, nextIndex, nextStart)
				cs.Next = &next
			}
		}
	case stateScheduled:
		if len(sched.items) > 0 {
			prog := sched.program(r.cfg.Name, r.streamKey, 0, sched.anchor)
			cs.Next = &prog
		}
	}
	return cs
}

func (r *channelRunner) run() {
	ls := &loopState{sched: newSchedule(r.cfg, r.anchor)}
	ls.state = r.snap.Load().state

	switch ls.state {
	case stateScheduled:
		r.armTimer(ls, ls.sched.anchor.Sub(r.m.now()), timerScheduled)
	case stateStopped:
		r.startOrResume(ls, r.m.now(), false)
	}

	for {
		var exitCh <-chan error
		if ls.proc != nil {
			exitCh = ls.proc.done
		}
		select {
		case <-r.m.stopCh:
			r.clearTimer(ls)
			r.stopProcess(ls)
			return
		case req := <-r.reqs:
			r.handleAction(ls, req)
			close(req.done)
		case err := <-exitCh:
			r.handleExit(ls, err)
		case <-ls.timerC:
			kind := ls.timerKind
			ls.timer = nil
			ls.timerC = nil
			ls.timerKind = ""
			r.handleTimer(ls, kind)
		}
	}
}

func (r *channelRunner) handleAction(ls *loopState, req controlRequest) {
	now := r.m.now()
	switch req.action {
	case actionStart:
		switch ls.state {
		case stateStopped:
			r.startOrResume(ls, now, false)
		case stateFinished:
			r.startOrResume(ls, now, true)
		}
	case actionStop:
		switch ls.state {
		case stateRunning, stateRestarting, stateScheduled:
			r.clearTimer(ls)
			r.stopProcess(ls)
			ls.state = stateStopped
			ls.startedAt = time.Time{}
			r.publish(ls)
		}
	case actionSwitch:
		index := req.index
		if req.next {
			index = r.nextIndex(ls, now)
		}
		r.clearTimer(ls)
		r.stopProcess(ls)
		ls.switches++
		r.launchAt(ls, now, index)
	}
}

// startOrResume resumes a stopped channel at its current schedule position.
// A finished channel or a schedule that has already ended starts over from
// the first item, anchored at now.
func (r *channelRunner) startOrResume(ls *loopState, now time.Time, fresh bool) {
	if !fresh {
		if current, ok := ls.sched.at(now); ok {
			r.launchAt(ls, now, current.Index)
			return
		}
		if now.Before(ls.sched.anchor) {
			ls.state = stateScheduled
			ls.lastError = ""
			r.armTimer(ls, ls.sched.anchor.Sub(now), timerScheduled)
			r.publish(ls)
			return
		}
	}
	r.launchAt(ls, now, 0)
}

func (r *channelRunner) nextIndex(ls *loopState, now time.Time) int {
	n := len(ls.sched.items)
	if n == 0 {
		return 0
	}
	if current, ok := ls.sched.at(now); ok {
		return (current.Index + 1) % n
	}
	return 0
}

func (r *channelRunner) handleTimer(ls *loopState, kind string) {
	now := r.m.now()
	switch kind {
	case timerScheduled:
		current, ok := ls.sched.at(now)
		if !ok {
			if now.Before(ls.sched.anchor) {
				r.armTimer(ls, ls.sched.anchor.Sub(now), timerScheduled)
				return
			}
			ls.state = stateFinished
			r.publish(ls)
			return
		}
		r.launchAt(ls, now, current.Index)
	case timerRestart:
		ls.restarts++
		current, ok := ls.sched.at(now)
		if !ok {
			ls.state = stateFinished
			ls.lastError = ""
			r.publish(ls)
			return
		}
		r.launchAt(ls, now, current.Index)
	}
}

// launchAt stops any running process, re-anchors the schedule so index starts
// at now, and launches ffmpeg. A failed launch enters the restart backoff.
func (r *channelRunner) launchAt(ls *loopState, now time.Time, index int) {
	r.clearTimer(ls)
	r.stopProcess(ls)
	next := ls.sched.reanchored(now, index)
	if err := r.tryLaunch(ls, next, index); err != nil {
		ls.state = stateRestarting
		ls.lastError = err.Error()
		ls.startedAt = time.Time{}
		r.armTimer(ls, r.m.restartDelay(r.m.cfg.Load()), timerRestart)
		r.publish(ls)
		return
	}
	ls.sched = next
	ls.state = stateRunning
	ls.lastError = ""
	r.publish(ls)
}

func (r *channelRunner) tryLaunch(ls *loopState, sched *schedule, index int) error {
	cfg := r.m.cfg.Load()
	paths, err := r.m.resolveItems(sched, index)
	if err != nil {
		return err
	}
	list, err := renderConcatList(paths)
	if err != nil {
		return err
	}
	listPath, err := r.m.writeConcatList(r.cfg.Name, list)
	if err != nil {
		return err
	}
	target := publishURL(publishBaseValue(cfg), r.streamKey)
	args := buildFFmpegArgs(target, listPath, sched.loop)
	ctx, cancel := context.WithCancel(context.Background())
	cmd := r.m.command(ctx, ffmpegPathValue(cfg), args...)
	stderr := newTailBuffer(maxStderrBytes)
	cmd.Stderr = stderr
	cmd.WaitDelay = ffmpegWaitDelay
	if err := cmd.Start(); err != nil {
		cancel()
		_ = os.Remove(listPath)
		return fmt.Errorf("playout: start ffmpeg: %w", err)
	}
	proc := &runningProc{
		cmd:      cmd,
		cancel:   cancel,
		done:     make(chan error, 1),
		stderr:   stderr,
		listPath: listPath,
	}
	go func() {
		proc.done <- cmd.Wait()
	}()
	ls.proc = proc
	ls.startedAt = r.m.now()
	return nil
}

func (r *channelRunner) handleExit(ls *loopState, err error) {
	proc := ls.proc
	ls.proc = nil
	ls.startedAt = time.Time{}
	stderr := ""
	if proc != nil {
		stderr = proc.stderr.String()
		_ = os.Remove(proc.listPath)
	}
	if err == nil && !ls.sched.loop {
		ls.state = stateFinished
		ls.lastError = ""
		r.publish(ls)
		return
	}
	ls.state = stateRestarting
	ls.lastError = exitMessage(err, stderr)
	r.armTimer(ls, r.m.restartDelay(r.m.cfg.Load()), timerRestart)
	r.publish(ls)
}

// stopProcess cancels the running ffmpeg process and waits for it to be
// reaped, so a subsequent launch never overlaps with the previous publisher.
func (r *channelRunner) stopProcess(ls *loopState) {
	proc := ls.proc
	if proc == nil {
		return
	}
	ls.proc = nil
	proc.cancel()
	<-proc.done
	_ = os.Remove(proc.listPath)
	ls.startedAt = time.Time{}
}

func (r *channelRunner) armTimer(ls *loopState, d time.Duration, kind string) {
	r.clearTimer(ls)
	if d < 0 {
		d = 0
	}
	ls.timer = time.NewTimer(d)
	ls.timerC = ls.timer.C
	ls.timerKind = kind
}

func (r *channelRunner) clearTimer(ls *loopState) {
	if ls.timer != nil {
		ls.timer.Stop()
		ls.timer = nil
	}
	ls.timerC = nil
	ls.timerKind = ""
}

func (r *channelRunner) publish(ls *loopState) {
	snap := &channelState{
		state:     ls.state,
		anchor:    ls.sched.anchor,
		startedAt: ls.startedAt,
		restarts:  ls.restarts,
		switches:  ls.switches,
		lastError: ls.lastError,
	}
	if ls.proc != nil && ls.proc.cmd.Process != nil {
		snap.pid = ls.proc.cmd.Process.Pid
	}
	r.snap.Store(snap)
}

// exitMessage condenses an ffmpeg exit into a single status line, preferring
// the last stderr line ffmpeg wrote.
func exitMessage(err error, stderr string) string {
	msg := strings.TrimSpace(stderr)
	if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
		msg = strings.TrimSpace(msg[i+1:])
	}
	switch {
	case msg != "" && err != nil:
		msg = fmt.Sprintf("%s (%v)", msg, err)
	case msg != "":
	case err != nil:
		msg = fmt.Sprintf("ffmpeg exited: %v", err)
	default:
		msg = "ffmpeg exited unexpectedly"
	}
	return truncateString(msg, 512)
}

func truncateString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}
