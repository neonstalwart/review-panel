package ctl

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const minLockBusyRetry = 100 * time.Millisecond

// DebounceKey identifies an isolated debounce lane for a (project, role) pair.
type DebounceKey struct {
	Project string
	Role    string
}

// DispatchFunc executes a single coalesced invocation for key.
// Returning ErrLockBusy (directly or wrapped) signals that another process
// currently holds the role's run lock and causes the debouncer to schedule one
// follow-up run after at least minLockBusyRetry (or Window when larger).
type DispatchFunc func(ctx context.Context, key DebounceKey) error

// DebounceTimer represents a stoppable timer used by Debouncer.
type DebounceTimer interface {
	Stop() bool
}

// DebounceClock creates timers and provides the current time for Debouncer.
// Implementations must not invoke f synchronously inside AfterFunc (matching time.AfterFunc).
type DebounceClock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) DebounceTimer
}

type realDebounceClock struct{}

func (realDebounceClock) Now() time.Time {
	return time.Now()
}

func (realDebounceClock) AfterFunc(d time.Duration, f func()) DebounceTimer {
	return time.AfterFunc(d, f)
}

// DebouncerConfig configures a coalescing Debouncer.
type DebouncerConfig struct {
	// Window is the debounce interval used to coalesce rapid triggers and space
	// follow-up runs. Must be >= 0. When 0, ErrLockBusy retries are still
	// floored at minLockBusyRetry (100ms) to prevent tight spin loops.
	Window time.Duration

	// MaxWait optionally caps how long sustained triggers within a burst can
	// defer dispatch for a key. Zero disables the cap. Must be >= 0.
	MaxWait time.Duration

	// Dispatch is called once per coalesced trigger batch for a key. Required.
	Dispatch DispatchFunc

	// OnError optionally receives non-ErrLockBusy errors returned by Dispatch.
	OnError func(DebounceKey, error)

	// Clock optionally overrides timer creation and time lookup for
	// deterministic tests. Defaults to the standard time package when nil.
	Clock DebounceClock
}

type debounceLane struct {
	timer        DebounceTimer
	timerGen     uint64
	firstTrigger time.Time
	running      bool
	dirty        bool
}

func (l *debounceLane) stopTimer() {
	l.timerGen++
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
}

// Debouncer coalesces bursty triggers per (project, role) key into single
// serialized invocations, scheduling one follow-up run if a trigger arrives
// while an invocation is already active or if Dispatch reports ErrLockBusy.
type Debouncer struct {
	ctx      context.Context
	cancel   context.CancelFunc
	window   time.Duration
	maxWait  time.Duration
	dispatch DispatchFunc
	onError  func(DebounceKey, error)
	clock    DebounceClock

	mu      sync.Mutex
	closed  bool
	active  int
	idle    *sync.Cond
	lanes   map[DebounceKey]*debounceLane
	stopCtx func() bool
}

// NewDebouncer constructs a coalescing Debouncer bound to ctx.
// Canceling ctx or calling Close stops all pending timers and prevents new
// invocations; call Wait or Close to wait for in-flight invocations to finish.
func NewDebouncer(ctx context.Context, cfg DebouncerConfig) (*Debouncer, error) {
	if cfg.Dispatch == nil {
		return nil, errors.New("debouncer dispatch function is required")
	}
	if cfg.Window < 0 {
		return nil, fmt.Errorf("debouncer window must be >= 0, got %s", cfg.Window)
	}
	if cfg.MaxWait < 0 {
		return nil, fmt.Errorf("debouncer max wait must be >= 0, got %s", cfg.MaxWait)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	clock := cfg.Clock
	if clock == nil {
		clock = realDebounceClock{}
	}

	childCtx, cancel := context.WithCancel(ctx)
	d := &Debouncer{
		ctx:      childCtx,
		cancel:   cancel,
		window:   cfg.Window,
		maxWait:  cfg.MaxWait,
		dispatch: cfg.Dispatch,
		onError:  cfg.OnError,
		clock:    clock,
		lanes:    make(map[DebounceKey]*debounceLane),
	}
	d.idle = sync.NewCond(&d.mu)
	d.stopCtx = context.AfterFunc(childCtx, d.shutdown)
	return d, nil
}

// Trigger records a trigger for key.
//
// If no invocation is active for key, Trigger arms (or resets) a debounce timer
// for the configured window (bounded by MaxWait when set). If an invocation is
// already running for key, Trigger sets the lane's dirty flag so one follow-up
// run is scheduled after the active invocation completes.
//
// Returns false if the debouncer has been closed or its context is canceled.
func (d *Debouncer) Trigger(key DebounceKey) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.closed || d.ctx.Err() != nil {
		return false
	}

	lane, ok := d.lanes[key]
	if !ok {
		lane = &debounceLane{}
		d.lanes[key] = lane
	}

	if lane.running {
		lane.dirty = true
		return true
	}

	d.armTimerLocked(key, lane, d.window)
	return true
}

// Close cancels the debouncer's context, stops all pending timers, and waits
// for any in-flight invocations to finish. Calling Close multiple times is safe.
func (d *Debouncer) Close() {
	d.cancel()
	if d.stopCtx != nil {
		d.stopCtx()
	}
	d.shutdown()
	d.waitIdle()
}

// Wait blocks until all currently in-flight invocations have completed.
// It is safe to call concurrently with Trigger, active timers, and Close.
// If the debouncer's context has already been canceled, Wait also ensures
// pending timers are stopped before returning.
func (d *Debouncer) Wait() {
	if d.ctx.Err() != nil {
		d.shutdown()
	}
	d.waitIdle()
}

func (d *Debouncer) waitIdle() {
	d.mu.Lock()
	for d.active > 0 {
		d.idle.Wait()
	}
	d.mu.Unlock()
}

func (d *Debouncer) armTimerLocked(key DebounceKey, lane *debounceLane, delay time.Duration) {
	lane.stopTimer()
	if d.maxWait > 0 {
		now := d.clock.Now()
		if lane.firstTrigger.IsZero() {
			lane.firstTrigger = now
		}
		remaining := d.maxWait - now.Sub(lane.firstTrigger)
		if remaining < 0 {
			remaining = 0
		}
		if remaining < delay {
			delay = remaining
		}
	}
	gen := lane.timerGen
	lane.timer = d.clock.AfterFunc(delay, func() {
		d.fire(key, gen)
	})
}

func (d *Debouncer) fire(key DebounceKey, gen uint64) {
	d.mu.Lock()
	if d.closed || d.ctx.Err() != nil {
		d.shutdownLocked()
		d.mu.Unlock()
		return
	}

	lane, ok := d.lanes[key]
	if !ok || lane.timerGen != gen || lane.running {
		d.mu.Unlock()
		return
	}

	lane.timer = nil
	lane.firstTrigger = time.Time{}
	lane.running = true
	lane.dirty = false
	d.active++
	d.mu.Unlock()

	go d.runLane(key)
}

func (d *Debouncer) runLane(key DebounceKey) {
	err := d.dispatch(d.ctx, key)
	lockBusy := errors.Is(err, ErrLockBusy)
	if err != nil && !lockBusy && d.onError != nil {
		d.onError(key, err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	d.active--
	if d.active == 0 {
		d.idle.Broadcast()
	}

	lane, ok := d.lanes[key]
	if !ok {
		return
	}
	lane.running = false

	if d.closed || d.ctx.Err() != nil {
		lane.dirty = false
		delete(d.lanes, key)
		return
	}

	if lane.dirty || lockBusy {
		lane.dirty = false
		delay := d.window
		if lockBusy && delay < minLockBusyRetry {
			delay = minLockBusyRetry
		}
		d.armTimerLocked(key, lane, delay)
		return
	}

	delete(d.lanes, key)
}

func (d *Debouncer) shutdown() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.shutdownLocked()
}

func (d *Debouncer) shutdownLocked() {
	d.closed = true
	for key, lane := range d.lanes {
		lane.dirty = false
		lane.firstTrigger = time.Time{}
		lane.stopTimer()
		if !lane.running {
			delete(d.lanes, key)
		}
	}
}
