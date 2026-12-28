package core

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"tandem.local/runtime/internal/codex"
)

// Captured top-level event from the M5 subscription trial.
const busyEvent = `{"type":"error","message":"Reconnecting... 1/5 (exceeded retry limit, last status: 429 Too Many Requests)"}`

type busyAgent struct{}

func (busyAgent) Check(context.Context) error { return nil }
func (busyAgent) Call(context.Context, []byte, []byte) ([]byte, []byte, error) {
	return nil, []byte(busyEvent + "\n"), errors.New("unexpected events")
}

func TestCapacityAfterRateLimit(t *testing.T) {
	for _, event := range []string{`{"type":"error","message":"429"}`, `{"type":"error","message":"Reconnecting... 1/5 (exceeded retry limit, last status: 503 Service Unavailable)"}`, `{"type":"item.completed","text":` + busyEvent + `}`} {
		if codex.RateLimited([]byte(event)) {
			t.Fatal(event)
		}
	}
	if !codex.RateLimited([]byte(`{"type":"thread.started","thread_id":"test"}` + "\n" + busyEvent + "\n")) {
		t.Fatal("missing quota signal")
	}
	root := fixture(t)
	e := attach(t, root, &scripted{})
	e.agent = busyAgent{}
	ctx := context.Background()
	must(t, e.Add(ctx, sample("One"), 0))
	must(t, e.Add(ctx, sample("Two"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	a := lookahead{engine: e}
	did, err := a.tryPlan(ctx, s.Run)
	must(t, err)
	if !did || count(t, e, "SELECT count(*) FROM attempts WHERE outcome='failed'") != 1 {
		t.Fatal("spent retry before claim")
	}
	must(t, e.Close())
	reopened := attach(t, root, &scripted{mode: "forbid"})
	var end int64
	must(t, reopened.db.QueryRow("SELECT ended FROM attempts").Scan(&end))
	next, err := retryAt(reopened.db, end+59999)
	must(t, err)
	if next != end+60000 {
		t.Fatal(next)
	}
	next, err = retryAt(reopened.db, end+60000)
	must(t, err)
	if next != 0 {
		t.Fatal(next)
	}
	short, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if !errors.Is(reopened.startAttempt(short, s.Run, "plan", 1, false), context.DeadlineExceeded) {
		t.Fatal("uncancellable wait")
	}
	if err := reopened.startAttempt(ctx, s.Run, "plan", 1, true); !errors.Is(err, errDeferPlanning) {
		t.Fatal(err)
	}
	if count(t, reopened, "SELECT count(*) FROM attempts") != 1 {
		t.Fatal("cooldown charged as another attempt")
	}
}

// Hold the project's sole connection until a competing plan has queued.
// The arrival of 429 must be visible to it, without a future-time error.
func TestAdmissionWaitsForCommittedRateLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e := attach(t, fixture(t), &scripted{mode: "forbid"})
	must(t, e.Add(ctx, sample("One"), 0))
	must(t, e.Add(ctx, sample("Two"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	reserved, err := e.reserve(ctx, s.Run)
	must(t, err)
	must(t, e.startAttempt(ctx, s.Run, "plan", 1, false))
	done := make(chan error, 1)
	must(t, mutateAttempts(ctx, e.db, s.Run, func(tx *sql.Tx) error {
		before := e.db.Stats().WaitCount
		go func() { done <- e.startAttempt(ctx, reserved.Run, "plan", 1, true) }()
		for e.db.Stats().WaitCount == before {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Millisecond):
			}
		}
		time.Sleep(4 * time.Millisecond)
		reason := "unexpected events"
		return finishAttempt(tx, s.Run, "plan", 1, "failed", &reason, []byte(busyEvent))
	}))
	if err := <-done; !errors.Is(err, errDeferPlanning) {
		t.Fatal(err)
	}
	if count(t, e, "SELECT count(*) FROM attempts") != 1 {
		t.Fatal("charged a suppressed call")
	}
}
