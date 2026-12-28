package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type pauseBeforeReview struct {
	*scripted
	entered chan struct{}
}

func (f *pauseBeforeReview) Call(ctx context.Context, payload, schema []byte) ([]byte, []byte, error) {
	if strings.Contains(string(payload), `"role":"review"`) {
		close(f.entered)
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	return f.scripted.Call(ctx, payload, schema)
}

func TestCancelAndResumeOnlyReview(t *testing.T) {
	root := fixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	actor := &scripted{}
	e := attach(t, root, actor)
	paused := &pauseBeforeReview{actor, make(chan struct{})}
	e.agent = paused
	must(t, e.Add(ctx, sample("One"), 0))
	first, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- e.Work(first, false) }()
	select {
	case <-paused.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case err := <-done:
		t.Fatal(err)
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	before, err := e.Status()
	must(t, err)
	if before[0].State != "active" || count(t, e, "SELECT count(*) FROM attempts WHERE outcome='interrupted'") != 1 {
		t.Fatal(before)
	}
	must(t, e.Close())
	next := &scripted{}
	fresh := attach(t, root, next)
	must(t, fresh.Work(ctx, true))
	must(t, fresh.Verify(ctx))
	after, err := fresh.Status()
	must(t, err)
	if strings.Join(next.calls, ",") != "review" || before[0].Run != after[0].Run || before[0].Confirmed != after[0].Confirmed || after[0].State != "delivered" || after[0].Attempts != 6 {
		t.Fatal(after, next.calls)
	}
}
func TestReadyPriorityAndFIFO(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{})
	must(t, e.Add(ctx, sample("One"), 10))
	must(t, e.Add(ctx, sample("Two"), 0))
	must(t, e.Add(ctx, sample("Three"), 10))
	must(t, e.Prioritize("Two", 20))
	must(t, e.Work(ctx, true))
	must(t, e.Work(ctx, true))
	rows, err := e.Status()
	must(t, err)
	if rows[2].State != "queued" || rows[1].Revision == "" || git(t, e.repo.Dir, "rev-parse", rows[0].Revision+"^") != rows[1].Revision {
		t.Fatal(rows)
	}
}
