package core

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestWallDeadlineEvenIfMonotonicClockPaused(t *testing.T) {
	// Jump the wall clock while the monotonic deadline remains far away.
	initial := time.Now()
	var jump atomic.Bool
	now := func() time.Time {
		if jump.Load() {
			return initial.Add(time.Hour)
		}
		return initial
	}
	for _, wait := range []bool{true, false} {
		jump.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		raw, trace, err := boundedAction(ctx, func(sub context.Context) ([]byte, []byte, error) {
			jump.Store(true)
			if wait {
				<-sub.Done()
				if ctx.Err() != nil {
					t.Fatal("missed post-suspend cancellation")
				}
			}
			return []byte("late answer"), []byte("private log"), nil
		}, time.Minute, now)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || len(raw) == 0 || len(trace) == 0 {
			t.Fatalf("discarded expiry or original evidence %v", err)
		}
	}
}
func TestScopedAssertion(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"normal", "reject", "acquire-error", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			e := attach(t, fixture(t), &scripted{mode: mode})
			starts, ends := 0, 0
			e.KeepAwake = mode != "disabled"
			e.acquireAwake = func() (func() error, error) {
				if count(t, e, "SELECT count(*) FROM jobs WHERE state='active'") != 1 {
					t.Fatal("assertion before claim")
				}
				starts++
				if mode == "acquire-error" {
					return nil, errors.New("power assertion refused")
				}
				return func() error { ends++; return nil }, nil
			}
			must(t, e.Work(ctx, true))
			if starts != 0 {
				t.Fatal("assertion for empty queue")
			}
			must(t, e.Add(ctx, sample("One"), 0))
			err := e.Work(ctx, true)
			switch mode {
			case "normal":
				must(t, err)
				if starts != 1 || ends != 1 {
					t.Fatal(starts, ends)
				}
			case "reject":
				if err == nil || starts != 1 || ends != 1 {
					t.Fatal(err, starts, ends)
				}
			case "disabled":
				must(t, err)
				if starts != 0 || ends != 0 {
					t.Fatal("default should not change power settings")
				}
			case "acquire-error":
				if err == nil || starts != 1 || ends != 0 || count(t, e, "SELECT count(*) FROM attempts") != 0 {
					t.Fatal("started despite unavailable opt-in guard")
				}
				e.KeepAwake = false
				must(t, e.Work(ctx, true))
				if count(t, e, "SELECT count(*) FROM resumptions WHERE outcome='ok' AND finished IS NOT NULL") != 1 {
					t.Fatal("missing reconciliation")
				}
			}
		})
	}
}

func TestRecoveryIntervalAfterFailedReconciliation(t *testing.T) {
	ctx := context.Background()
	root := fixture(t)
	e := attach(t, root, &scripted{})
	must(t, e.Add(ctx, sample("One"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	must(t, e.beginRecovery(s.Run))
	// Simulate death during recovery. The next worker must close this interval
	// at detection and open a distinct window before it starts a new attempt.
	must(t, e.Close())
	restarted := attach(t, root, &scripted{})
	must(t, restarted.Work(ctx, true))
	if count(t, restarted, "SELECT count(*) FROM resumptions WHERE outcome='interrupted' AND finished>=resumed") != 1 {
		t.Fatal("lost interrupted recovery")
	}
	if count(t, restarted, "SELECT count(*) FROM resumptions WHERE outcome='ok' AND finished=(SELECT min(started) FROM attempts)") != 1 {
		t.Fatal("recovery includes new model work")
	}
}
