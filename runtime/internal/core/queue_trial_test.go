package core

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// Run the same workload against an earlier worker with go test -overlay.
// No test relies on the operating system finishing under a fixed speed target.
type delayedRoles struct{}

func (delayedRoles) Check(context.Context) error { return nil }
func (delayedRoles) Call(ctx context.Context, req, spec []byte) ([]byte, []byte, error) {
	var in struct{ Role string }
	if err := json.Unmarshal(req, &in); err != nil {
		return nil, nil, err
	}
	delay := map[string]time.Duration{"plan": 550, "code": 180, "review": 75}[in.Role]
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-time.After(delay * time.Millisecond):
	}
	return new(scripted).Call(ctx, req, spec)
}

func TestContinuousDeliveryControl(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	e := attach(t, fixture(t), &scripted{})
	e.agent = delayedRoles{}
	ids := []string{"One", "Two", "Three"}
	for _, id := range ids {
		must(t, e.Add(ctx, sample(id), 0))
	}
	done := make(chan error, 1)
	run, stop := context.WithCancel(ctx)
	defer stop()
	go func() { done <- e.Work(run, false) }()
	for {
		rows, err := e.Status()
		must(t, err)
		if rows[2].State == "delivered" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("worker stopped before delivery: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	must(t, e.Verify(ctx))
	var start, prior, totalQueue, overlap int64
	for i, id := range ids {
		x, err := ReadTiming(ctx, e.repo.Dir, e.state, id)
		must(t, err)
		if i == 0 {
			start = x.Confirmed
		}
		if x.State != "delivered" || *x.Claimed < prior || x.ModelAttempts != 3 || x.FullAttempts != 1 || x.Candidates != 1 || len(x.Attempts) != 6 {
			t.Fatal(x)
		}
		for n, name := range []string{"plan", "preflight", "code", "full", "private", "review"} {
			a := x.Attempts[n]
			if a.Step != name || a.Outcome != "ok" || a.Started < x.Confirmed || (n > 0 && a.Started < *x.Claimed) {
				t.Fatal(a)
			}
		}
		prior = *x.Delivered
		totalQueue += x.Queue
		overlap += max(int64(0), min(*x.Claimed, *x.Attempts[0].Ended)-x.Attempts[0].Started)
		t.Logf("%s queue=%d total=%d", id, x.Queue, x.Total)
	}
	t.Logf("window_ms=%d sum_queue_ms=%d overlap_ms=%d", prior-start, totalQueue, overlap)
}
