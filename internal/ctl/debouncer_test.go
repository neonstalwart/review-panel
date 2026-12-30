package ctl

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeDebounceTimer struct {
	clock    *fakeDebounceClock
	id       uint64
	deadline time.Time
	fn       func()
	stopped  bool
	fired    bool
}

func (t *fakeDebounceTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.stopped || t.fired {
		return false
	}
	t.stopped = true
	return true
}

type fakeDebounceClock struct {
	mu          sync.Mutex
	now         time.Time
	nextID      uint64
	timers      []*fakeDebounceTimer
	lastDelay   time.Duration
	ignoreStop  bool
	armedCh     chan struct{}
	allTimerLog []*fakeDebounceTimer
}

func newFakeDebounceClock() *fakeDebounceClock {
	return &fakeDebounceClock{
		now:     time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		armedCh: make(chan struct{}, 64),
	}
}

func (c *fakeDebounceClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeDebounceClock) LastDelay() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastDelay
}

func (c *fakeDebounceClock) AfterFunc(d time.Duration, f func()) DebounceTimer {
	c.mu.Lock()
	c.nextID++
	t := &fakeDebounceTimer{
		clock:    c,
		id:       c.nextID,
		deadline: c.now.Add(d),
		fn:       f,
	}
	c.lastDelay = d
	c.timers = append(c.timers, t)
	c.allTimerLog = append(c.allTimerLog, t)
	c.mu.Unlock()

	select {
	case c.armedCh <- struct{}{}:
	default:
	}
	return t
}

func (c *fakeDebounceClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var ready []*fakeDebounceTimer
	remaining := c.timers[:0]
	for _, t := range c.timers {
		if (!c.ignoreStop && t.stopped) || t.fired {
			continue
		}
		if !t.deadline.After(c.now) {
			t.fired = true
			ready = append(ready, t)
		} else {
			remaining = append(remaining, t)
		}
	}
	c.timers = remaining
	c.mu.Unlock()

	sort.Slice(ready, func(i, j int) bool {
		if !ready[i].deadline.Equal(ready[j].deadline) {
			return ready[i].deadline.Before(ready[j].deadline)
		}
		return ready[i].id < ready[j].id
	})
	for _, t := range ready {
		t.fn()
	}
}

func (c *fakeDebounceClock) PendingCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, t := range c.timers {
		if !t.stopped && !t.fired {
			count++
		}
	}
	return count
}

func waitForSignal(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func waitForKey(t *testing.T, ch <-chan DebounceKey, desc string) DebounceKey {
	t.Helper()
	select {
	case k := <-ch:
		return k
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
		return DebounceKey{}
	}
}

func TestDebouncerConfigValidation(t *testing.T) {
	if _, err := NewDebouncer(context.Background(), DebouncerConfig{}); err == nil {
		t.Fatal("expected error when Dispatch is nil")
	}

	noop := func(context.Context, DebounceKey) error { return nil }
	if _, err := NewDebouncer(context.Background(), DebouncerConfig{
		Window:   -time.Second,
		Dispatch: noop,
	}); err == nil {
		t.Fatal("expected error when Window < 0")
	}

	if _, err := NewDebouncer(context.Background(), DebouncerConfig{
		MaxWait:  -time.Second,
		Dispatch: noop,
	}); err == nil {
		t.Fatal("expected error when MaxWait < 0")
	}

	d, err := NewDebouncer(nil, DebouncerConfig{
		Window:   0,
		Dispatch: noop,
		Clock:    newFakeDebounceClock(),
	})
	if err != nil {
		t.Fatalf("unexpected error for nil ctx and 0 window: %v", err)
	}
	d.Close()
}

func TestDebouncerBurstCoalescing(t *testing.T) {
	clock := newFakeDebounceClock()
	key := DebounceKey{Project: "review-panel", Role: "pr-watcher"}

	dispatched := make(chan DebounceKey, 8)
	d, err := NewDebouncer(context.Background(), DebouncerConfig{
		Window: 5 * time.Second,
		Clock:  clock,
		Dispatch: func(ctx context.Context, k DebounceKey) error {
			dispatched <- k
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}
	defer d.Close()

	// Burst of triggers within the 5s debounce window.
	if !d.Trigger(key) {
		t.Fatal("expected first Trigger to succeed")
	}
	clock.Advance(2 * time.Second)
	if !d.Trigger(key) {
		t.Fatal("expected second Trigger to succeed")
	}
	clock.Advance(3 * time.Second)
	// Only 3s have passed since the second trigger, so nothing should have fired yet.
	if got := len(dispatched); got != 0 {
		t.Fatalf("expected 0 dispatches before window settled, got %d", got)
	}
	if !d.Trigger(key) {
		t.Fatal("expected third Trigger to succeed")
	}

	// 4s after third trigger: still not fired.
	clock.Advance(4 * time.Second)
	if got := len(dispatched); got != 0 {
		t.Fatalf("expected 0 dispatches at 4s, got %d", got)
	}

	// 5s after third trigger: fires exactly once.
	clock.Advance(1 * time.Second)
	gotKey := waitForKey(t, dispatched, "coalesced dispatch")
	if gotKey != key {
		t.Fatalf("got key %+v, want %+v", gotKey, key)
	}
	d.Wait()

	if clock.PendingCount() != 0 {
		t.Fatalf("expected 0 pending timers after idle completion, got %d", clock.PendingCount())
	}
	if got := len(dispatched); got != 0 {
		t.Fatalf("expected no extra dispatches, got %d", got)
	}

	// A new trigger after completion starts a fresh cycle.
	if !d.Trigger(key) {
		t.Fatal("expected Trigger after idle to succeed")
	}
	clock.Advance(5 * time.Second)
	gotKey = waitForKey(t, dispatched, "second cycle dispatch")
	if gotKey != key {
		t.Fatalf("got key %+v, want %+v", gotKey, key)
	}
	d.Wait()
}

func TestDebouncerMaxWaitPreventsStarvation(t *testing.T) {
	clock := newFakeDebounceClock()
	key := DebounceKey{Project: "review-panel", Role: "pr-watcher"}

	dispatched := make(chan struct{}, 8)
	d, err := NewDebouncer(context.Background(), DebouncerConfig{
		Window:  5 * time.Second,
		MaxWait: 10 * time.Second,
		Clock:   clock,
		Dispatch: func(ctx context.Context, k DebounceKey) error {
			dispatched <- struct{}{}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}
	defer d.Close()

	// Continuous triggers every 3s (faster than Window=5s) must still flush at MaxWait=10s.
	d.Trigger(key)               // t=0, firstTrigger=0
	clock.Advance(3 * time.Second) // t=3
	d.Trigger(key)               // remaining=7s -> capped delay=5s
	clock.Advance(3 * time.Second) // t=6
	d.Trigger(key)               // remaining=4s -> capped delay=4s
	clock.Advance(3 * time.Second) // t=9
	if got := len(dispatched); got != 0 {
		t.Fatalf("expected no dispatch before MaxWait at t=9s, got %d", got)
	}

	clock.Advance(1 * time.Second) // t=10 -> MaxWait reached
	waitForSignal(t, dispatched, "MaxWait-bounded dispatch")
	d.Wait()

	// Next burst starts a fresh MaxWait window.
	d.Trigger(key) // t=10, firstTrigger=10
	clock.Advance(5 * time.Second)
	waitForSignal(t, dispatched, "post-flush fresh window dispatch")
	d.Wait()
}

func TestDebouncerStaleTimerGenIgnored(t *testing.T) {
	clock := newFakeDebounceClock()
	key := DebounceKey{Project: "review-panel", Role: "pr-watcher"}

	dispatched := make(chan struct{}, 4)
	d, err := NewDebouncer(context.Background(), DebouncerConfig{
		Window: 5 * time.Second,
		Clock:  clock,
		Dispatch: func(ctx context.Context, k DebounceKey) error {
			dispatched <- struct{}{}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}
	defer d.Close()

	d.Trigger(key)
	clock.mu.Lock()
	staleTimer := clock.allTimerLog[0]
	clock.mu.Unlock()

	// Reset the timer so staleTimer's gen is superseded.
	clock.Advance(2 * time.Second)
	d.Trigger(key)

	// Simulate a late callback from the stopped timer arriving after reset.
	staleTimer.fn()
	if got := len(dispatched); got != 0 {
		t.Fatalf("expected stale timer callback to be ignored, got %d dispatches", got)
	}

	// Only the current timer should fire when the reset window completes.
	clock.Advance(5 * time.Second)
	waitForSignal(t, dispatched, "current timer dispatch")
	d.Wait()
	if got := len(dispatched); got != 0 {
		t.Fatalf("expected exactly one dispatch, got %d extra", got)
	}
}

func TestDebouncerDirtyWhileRunning(t *testing.T) {
	clock := newFakeDebounceClock()
	key := DebounceKey{Project: "review-panel", Role: "issue-worker"}

	var calls atomic.Int32
	started := make(chan int32, 4)
	release := make(chan struct{})

	d, err := NewDebouncer(context.Background(), DebouncerConfig{
		Window: 5 * time.Second,
		Clock:  clock,
		Dispatch: func(ctx context.Context, k DebounceKey) error {
			n := calls.Add(1)
			started <- n
			if n == 1 {
				<-release
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}
	defer d.Close()

	// Drain armed notifications from first trigger.
	d.Trigger(key)
	waitForSignal(t, clock.armedCh, "initial timer arm")
	clock.Advance(5 * time.Second)

	if n := <-started; n != 1 {
		t.Fatalf("expected first call #1, got %d", n)
	}

	// Multiple triggers while call #1 is active should set dirty without arming a timer yet.
	for range 4 {
		if !d.Trigger(key) {
			t.Fatal("expected Trigger while running to succeed")
		}
	}
	if clock.PendingCount() != 0 {
		t.Fatalf("expected 0 pending timers while invocation is active, got %d", clock.PendingCount())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected still 1 active call, got %d", got)
	}

	// Completing call #1 should arm exactly one follow-up timer.
	close(release)
	waitForSignal(t, clock.armedCh, "follow-up timer arm")
	if clock.PendingCount() != 1 {
		t.Fatalf("expected 1 follow-up timer, got %d", clock.PendingCount())
	}

	// An additional trigger before the follow-up timer fires resets it and stays coalesced.
	clock.Advance(3 * time.Second)
	d.Trigger(key)
	waitForSignal(t, clock.armedCh, "follow-up timer reset")
	clock.Advance(2 * time.Second)
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected follow-up not to fire before reset window, got %d calls", got)
	}

	clock.Advance(3 * time.Second)
	if n := <-started; n != 2 {
		t.Fatalf("expected follow-up call #2, got %d", n)
	}
	d.Wait()

	if clock.PendingCount() != 0 {
		t.Fatalf("expected 0 pending timers after follow-up completion, got %d", clock.PendingCount())
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 total calls, got %d", got)
	}
}

func TestDebouncerLockBusySchedulesFollowUp(t *testing.T) {
	clock := newFakeDebounceClock()
	key := DebounceKey{Project: "review-panel", Role: "pr-reviewer"}

	var calls atomic.Int32
	var errCount atomic.Int32
	done := make(chan int32, 4)

	d, err := NewDebouncer(context.Background(), DebouncerConfig{
		Window: 4 * time.Second,
		Clock:  clock,
		Dispatch: func(ctx context.Context, k DebounceKey) error {
			n := calls.Add(1)
			defer func() { done <- n }()
			if n == 1 {
				return fmt.Errorf("role locked: %w", ErrLockBusy)
			}
			if n == 2 {
				return errors.New("non-lock failure")
			}
			return nil
		},
		OnError: func(k DebounceKey, err error) {
			errCount.Add(1)
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}
	defer d.Close()

	d.Trigger(key)
	waitForSignal(t, clock.armedCh, "initial timer arm")
	clock.Advance(4 * time.Second)
	if n := <-done; n != 1 {
		t.Fatalf("expected call #1, got %d", n)
	}

	// ErrLockBusy should not call OnError and should arm one follow-up timer.
	waitForSignal(t, clock.armedCh, "lock-busy retry timer arm")
	if got := errCount.Load(); got != 0 {
		t.Fatalf("expected OnError not called for ErrLockBusy, got %d", got)
	}
	if clock.PendingCount() != 1 {
		t.Fatalf("expected 1 retry timer after ErrLockBusy, got %d", clock.PendingCount())
	}

	// Call #2 returns a regular error: OnError fires once and no further retry is scheduled.
	clock.Advance(4 * time.Second)
	if n := <-done; n != 2 {
		t.Fatalf("expected call #2, got %d", n)
	}
	d.Wait()

	if got := errCount.Load(); got != 1 {
		t.Fatalf("expected OnError called once for non-lock error, got %d", got)
	}
	if clock.PendingCount() != 0 {
		t.Fatalf("expected 0 pending timers after non-lock error, got %d", clock.PendingCount())
	}
}

func TestDebouncerLockBusyZeroWindowUsesFloor(t *testing.T) {
	clock := newFakeDebounceClock()
	key := DebounceKey{Project: "review-panel", Role: "pr-reviewer"}

	var calls atomic.Int32
	done := make(chan int32, 4)

	d, err := NewDebouncer(context.Background(), DebouncerConfig{
		Window: 0,
		Clock:  clock,
		Dispatch: func(ctx context.Context, k DebounceKey) error {
			n := calls.Add(1)
			defer func() { done <- n }()
			if n == 1 {
				return ErrLockBusy
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}
	defer d.Close()

	d.Trigger(key)
	waitForSignal(t, clock.armedCh, "initial zero-delay timer arm")
	clock.Advance(0)
	if n := <-done; n != 1 {
		t.Fatalf("expected call #1, got %d", n)
	}

	waitForSignal(t, clock.armedCh, "lock-busy floored retry arm")
	if got := clock.LastDelay(); got != minLockBusyRetry {
		t.Fatalf("expected ErrLockBusy retry delay %s when Window==0, got %s", minLockBusyRetry, got)
	}

	// Advancing less than the floor must not fire the retry.
	clock.Advance(minLockBusyRetry / 2)
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected retry not to spin before floor, got %d calls", got)
	}

	clock.Advance(minLockBusyRetry / 2)
	if n := <-done; n != 2 {
		t.Fatalf("expected retry call #2, got %d", n)
	}
	d.Wait()
}

func TestDebouncerIsolationAcrossProjectsAndRoles(t *testing.T) {
	clock := newFakeDebounceClock()
	k1 := DebounceKey{Project: "proj-a", Role: "pr-watcher"}
	k2 := DebounceKey{Project: "proj-a", Role: "pr-reviewer"}
	k3 := DebounceKey{Project: "proj-b", Role: "pr-watcher"}

	k1Started := make(chan struct{})
	k1Release := make(chan struct{})
	completed := make(chan DebounceKey, 8)

	d, err := NewDebouncer(context.Background(), DebouncerConfig{
		Window: 5 * time.Second,
		Clock:  clock,
		Dispatch: func(ctx context.Context, k DebounceKey) error {
			if k == k1 {
				close(k1Started)
				<-k1Release
			}
			completed <- k
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}
	defer d.Close()

	// Trigger k1 at t=0, then k2 and k3 at t=2s.
	d.Trigger(k1)
	clock.Advance(2 * time.Second)
	d.Trigger(k2)
	d.Trigger(k3)

	// At t=5s, only k1 should fire (k2 and k3 are still at 3s/5s).
	clock.Advance(3 * time.Second)
	waitForSignal(t, k1Started, "k1 start")
	if len(completed) != 0 {
		t.Fatalf("expected k2/k3 not to fire early, got %d completions", len(completed))
	}

	// At t=7s, while k1 is still blocked, k2 and k3 must both fire and complete independently.
	clock.Advance(2 * time.Second)
	got := map[DebounceKey]bool{}
	got[waitForKey(t, completed, "first independent key")] = true
	got[waitForKey(t, completed, "second independent key")] = true
	if !got[k2] || !got[k3] {
		t.Fatalf("expected k2 and k3 to complete independently, got %+v", got)
	}

	// Release k1 and verify clean completion.
	close(k1Release)
	if k := waitForKey(t, completed, "k1 completion"); k != k1 {
		t.Fatalf("expected k1 completion, got %+v", k)
	}
	d.Wait()
	if clock.PendingCount() != 0 {
		t.Fatalf("expected 0 pending timers, got %d", clock.PendingCount())
	}
}

func TestDebouncerContextCancellationStopsPendingTimers(t *testing.T) {
	clock := newFakeDebounceClock()
	ctx, cancel := context.WithCancel(context.Background())

	var calls atomic.Int32
	d, err := NewDebouncer(ctx, DebouncerConfig{
		Window: 5 * time.Second,
		Clock:  clock,
		Dispatch: func(ctx context.Context, k DebounceKey) error {
			calls.Add(1)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}

	d.Trigger(DebounceKey{Project: "p1", Role: "pr-watcher"})
	d.Trigger(DebounceKey{Project: "p2", Role: "pr-reviewer"})
	if clock.PendingCount() != 2 {
		t.Fatalf("expected 2 pending timers before cancel, got %d", clock.PendingCount())
	}

	cancel()
	d.Wait()

	if clock.PendingCount() != 0 {
		t.Fatalf("expected 0 pending timers after cancel, got %d", clock.PendingCount())
	}
	if d.Trigger(DebounceKey{Project: "p3", Role: "issue-worker"}) {
		t.Fatal("expected Trigger after cancel to return false")
	}

	clock.Advance(10 * time.Second)
	d.Wait()
	if got := calls.Load(); got != 0 {
		t.Fatalf("expected 0 dispatches after cancel, got %d", got)
	}
}

func TestDebouncerContextCancellationSkipsDirtyFollowUp(t *testing.T) {
	clock := newFakeDebounceClock()
	ctx, cancel := context.WithCancel(context.Background())
	key := DebounceKey{Project: "review-panel", Role: "pr-watcher"}

	var calls atomic.Int32
	started := make(chan struct{})
	sawCancel := make(chan error, 1)

	d, err := NewDebouncer(ctx, DebouncerConfig{
		Window: 5 * time.Second,
		Clock:  clock,
		Dispatch: func(dispatchCtx context.Context, k DebounceKey) error {
			calls.Add(1)
			close(started)
			<-dispatchCtx.Done()
			sawCancel <- dispatchCtx.Err()
			return dispatchCtx.Err()
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}

	d.Trigger(key)
	clock.Advance(5 * time.Second)
	waitForSignal(t, started, "in-flight dispatch start")

	// Mark lane dirty while running, then cancel context.
	if !d.Trigger(key) {
		t.Fatal("expected dirty Trigger while running to succeed")
	}
	cancel()
	d.Wait()

	select {
	case err := <-sawCancel:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled in dispatch, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for dispatch cancellation")
	}

	if clock.PendingCount() != 0 {
		t.Fatalf("expected 0 pending follow-up timers after cancel, got %d", clock.PendingCount())
	}
	clock.Advance(10 * time.Second)
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 call (no follow-up after cancel), got %d", got)
	}
}

func TestDebouncerCloseIdempotentAndNoGoroutineLeak(t *testing.T) {
	runtime.GC()
	baseline := runtime.NumGoroutine()

	for i := range 25 {
		d, err := NewDebouncer(context.Background(), DebouncerConfig{
			Window: time.Hour,
			Dispatch: func(ctx context.Context, k DebounceKey) error {
				return nil
			},
		})
		if err != nil {
			t.Fatalf("NewDebouncer[%d]: %v", i, err)
		}
		d.Trigger(DebounceKey{Project: "review-panel", Role: "pr-watcher"})
		d.Trigger(DebounceKey{Project: "review-panel", Role: "pr-reviewer"})
		d.Close()
		d.Close() // idempotent
	}

	// Give runtime a brief moment to settle any finished timer/AfterFunc goroutines.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+4 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("possible goroutine leak: baseline=%d, current=%d", baseline, runtime.NumGoroutine())
}

func TestDebouncerConcurrentTriggersWaitAndClose(t *testing.T) {
	clock := newFakeDebounceClock()
	var calls atomic.Int32

	d, err := NewDebouncer(context.Background(), DebouncerConfig{
		Window: 10 * time.Millisecond,
		Clock:  clock,
		Dispatch: func(ctx context.Context, k DebounceKey) error {
			calls.Add(1)
			time.Sleep(time.Millisecond)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewDebouncer: %v", err)
	}

	keys := []DebounceKey{
		{Project: "p1", Role: "issue-worker"},
		{Project: "p1", Role: "pr-watcher"},
		{Project: "p2", Role: "pr-reviewer"},
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 50 {
				d.Trigger(keys[(id+i)%len(keys)])
				if i%10 == 0 {
					clock.Advance(10 * time.Millisecond)
				}
			}
		}(g)
	}

	// Call Wait() concurrently with active Trigger() and timer firing to verify
	// there is no WaitGroup reuse panic or race.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				d.Wait()
				time.Sleep(time.Millisecond)
			}
		}()
	}

	wg.Wait()
	clock.Advance(20 * time.Millisecond)
	d.Close()

	if clock.PendingCount() != 0 {
		t.Fatalf("expected 0 pending timers after Close, got %d", clock.PendingCount())
	}
	if calls.Load() == 0 {
		t.Fatal("expected at least one dispatch during concurrent load")
	}
}
