package ctl

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// DebounceKey identifies an isolated debounce lane for a (project, role) pair.
type DebounceKey struct {
	Project string
	Role    string
}

// DispatchFunc executes a single coalesced invocation for key.
// Returning ErrLockBusy (directly or wrapped) signals that another process
// currently holds the role's run lock and causes the debouncer to schedule one
// follow-up run after the debounce window.
type DispatchFunc func(ctx context.Context, key DebounceKey) error

// DebounceTimer represents a stoppable timer used by Debouncer.
type DebounceTimer interface {
	Stop() bool
}

// DebounceClock creates timers for Debouncer.
// Implementations must not invoke f synchronously inside AfterFunc (matching time.AfterFunc).
type DebounceClock interface {
	AfterFunc(d time.Duration, f func()) DebounceTimer
}

type realDebounceClock struct{}

func (realDebounceClock) AfterFunc(d time.Duration, f func()) DebounceTimer {
	return time.AfterFunc(d, f)
}

// DebouncerConfig configures a coalescing Debouncer.
type DebouncerConfig struct {
	// Window is the debounce interval used to coalesce rapid triggers and space
	// follow-up runs. Must be >= 0.
	Window time.Duration

	// Dispatch is called once per coalesced trigger batch for a key. Required.
	Dispatch DispatchFunc

	// OnError optionally receives non-ErrLockBusy errors returned by Dispatch.
	OnError func(DebounceKey, error)

	// Clock optionally overrides timer creation for deterministic tests.
	// Defaults to the standard time package when nil.
	Clock DebounceClock
}

type debounceLane struct {
	timer    DebounceTimer
	timerGen uint64
	running  bool
	dirty    bool
}

// Debouncer coalesces bursty triggers per (project, role) key into single
// serialized invocations, scheduling one follow-up run if a trigger arrives
// while an invocation is already active or if Dispatch reports ErrLockBusy.
type Debouncer struct {
	ctx      context.Context
	cancel   context.CancelFunc
	window   time.Duration
	dispatch DispatchFunc
	onError  func(DebounceKey, error)
	clock    DebounceClock

	mu      sync.Mutex
	closed  bool
	lanes   map[DebounceKey]*debounceLane
	wg      sync.WaitGroup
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
		dispatch: cfg.Dispatch,
		onError:  cfg.OnError,
		clock:    clock,
		lanes:    make(map[DebounceKey]*debounceLane),
	}
	d.stopCtx = context.AfterFunc(childCtx, d.shutdown)
	return d, nil
}

// Trigger records a trigger for key.
//
// If no invocation is active for key, Trigger arms (or resets) a debounce timer
// for the configured window. If an invocation is already running for key,
// Trigger sets the lane's dirty flag so one follow-up run is scheduled after
// the active invocation completes.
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

	d.armTimerLocked(key, lane)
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
	d.wg.Wait()
}

// Wait blocks until all in-flight invocations have completed.
// If the debouncer's context has already been canceled, Wait also ensures
// pending timers are stopped before returning.
func (d *Debouncer) Wait() {
	if d.ctx.Err() != nil {
		d.shutdown()
	}
	d.wg.Wait()
}

func (d *Debouncer) armTimerLocked(key DebounceKey, lane *debounceLane) {
	if lane.timer != nil {
		lane.timer.Stop()
		lane.timer = nil
	}
	lane.timerGen++
	gen := lane.timerGen
	lane.timer = d.clock.AfterFunc(d.window, func() {
		d.fire(key, gen)
	})
}

func (d *Debouncer) fire(key DebounceKey, gen uint64) {
	d.mu.Lock()
	if d.closed || d.ctx.Err() != nil {
		if lane, ok := d.lanes[key]; ok && !lane.running {
			if lane.timer != nil {
				lane.timer.Stop()
				lane.timer = nil
			}
			delete(d.lanes, key)
		}
		d.mu.Unlock()
		return
	}

	lane, ok := d.lanes[key]
	if !ok || lane.timerGen != gen || lane.running {
		d.mu.Unlock()
		return
	}

	lane.timer = nil
	lane.running = true
	lane.dirty = false
	d.wg.Add(1)
	d.mu.Unlock()

	go d.runLane(key)
}

func (d *Debouncer) runLane(key DebounceKey) {
	defer d.wg.Done()

	err := d.dispatch(d.ctx, key)
	lockBusy := errors.Is(err, ErrLockBusy)
	if err != nil && !lockBusy && d.onError != nil {
		d.onError(key, err)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	lane, ok := d.lanes[key]
	if !ok {
		return
	}
	lane.running = false

	if d.closed || d.ctx.Err() != nil {
		lane.dirty = false
		if lane.timer != nil {
			lane.timer.Stop()
			lane.timer = nil
		}
		delete(d.lanes, key)
		return
	}

	if lane.dirty || lockBusy {
		lane.dirty = false
		d.armTimerLocked(key, lane)
		return
	}

	delete(d.lanes, key)
}

func (d *Debouncer) shutdown() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.closed = true
	for key, lane := range d.lanes {
		lane.dirty = false
		lane.timerGen++
		if lane.timer != nil {
			lane.timer.Stop()
			lane.timer = nil
		}
		if !lane.running {
			delete(d.lanes, key)
		}
	}
}
