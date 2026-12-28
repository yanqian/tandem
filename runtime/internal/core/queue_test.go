package core

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestReadQueueInFlight(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root := fixture(t)
	f := &scripted{pause: make(chan struct{}), resume: make(chan struct{})}
	e := attach(t, root, f)
	client := attach(t, root, &scripted{mode: "forbid"})
	read := func() *Queue {
		t.Helper()
		q, err := ReadQueue(ctx, e.repo.Dir, e.state)
		must(t, err)
		if bytes.Contains(encode(q), []byte("private-witness")) || bytes.Contains(encode(q), []byte("version changes")) {
			t.Fatal("evidence disclosed")
		}
		return q
	}
	if q := read(); q.Total != 0 || q.Ready == nil || q.Jobs == nil || q.Active != nil {
		t.Fatal(q)
	}
	must(t, e.Add(ctx, sample("One"), 0))
	done := make(chan error, 1)
	go func() { done <- e.Work(ctx, true) }()
	select {
	case <-f.pause:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case err := <-done:
		t.Fatal("premature worker exit", err)
	}
	must(t, client.Add(ctx, sample("Two"), 0))
	must(t, client.Add(ctx, sample("Three"), 0))
	must(t, client.Add(ctx, sample("Four", "One"), 100))
	q := read()
	if q.Total != 4 || q.Queued != 3 || q.Waiting != 1 || q.Active == nil || *q.Active != "One" || !slices.Equal(q.Ready, []string{"Two", "Three"}) || !slices.Equal(q.Jobs[3].WaitingOn, []string{"One"}) {
		t.Fatal(q)
	}
	active := q.Jobs[0]
	if active.Processing == nil || active.Queue+*active.Processing != active.Total || active.Total != q.Observed-active.Confirmed || q.MaxQueue != q.Observed-q.Jobs[1].Confirmed || q.Jobs[1].Processing != nil {
		t.Fatal(q)
	}
	must(t, client.Prioritize("Three", 1))
	if q := read(); !slices.Equal(q.Ready, []string{"Three", "Two"}) || q.Jobs[1].ID != "Two" {
		t.Fatal(q)
	}
	close(f.resume)
	must(t, <-done)
	q = read()
	first := q.Jobs[0]
	if !slices.Equal(q.Ready, []string{"Four", "Three", "Two"}) || q.Waiting != 0 || q.Delivered != 1 || q.Active != nil || first.Processing == nil || first.Delivered == nil || first.Total != *first.Delivered-first.Confirmed || first.Queue+*first.Processing != first.Total {
		t.Fatal(q)
	}
}

func TestQueueBlockedAndPolicyDrift(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{mode: "reject"})
	must(t, e.Add(ctx, sample("One"), 0))
	must(t, e.Add(ctx, sample("Two", "One"), 1))
	must(t, e.Add(ctx, sample("Three"), -1))
	if e.Work(ctx, true) == nil {
		t.Fatal("expected rejection")
	}
	tx, err := e.db.Begin()
	must(t, err)
	defer tx.Rollback()
	_, err = tx.Exec("UPDATE jobs SET priority=42 WHERE id='Three'")
	must(t, err)
	q, err := ReadQueue(ctx, e.repo.Dir, e.state)
	must(t, err)
	if q.Blocked != 1 || q.Queued != 2 || q.Waiting != 1 || q.Jobs[0].Processing != nil || q.Jobs[2].Priority != -1 || !slices.Equal(q.Ready, []string{"Three"}) {
		t.Fatal(q)
	}
	must(t, tx.Rollback())
	policy := filepath.Join(e.state, "config.yaml")
	raw, err := os.ReadFile(policy)
	must(t, err)
	must(t, os.WriteFile(policy, append(raw, '\n'), 0600))
	if q, err := ReadQueue(ctx, e.repo.Dir, e.state); q != nil || err == nil {
		t.Fatal("accepted stale queue scope")
	}
	must(t, os.WriteFile(policy, raw, 0600))
	_, err = e.db.Exec("UPDATE jobs SET state='delivered' WHERE id='One'")
	must(t, err)
	if q, err := ReadQueue(ctx, e.repo.Dir, e.state); q != nil || err == nil {
		t.Fatal("released dependencies without receipt")
	}
}
