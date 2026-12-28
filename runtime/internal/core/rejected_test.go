package core

import (
	"context"
	"errors"
	"testing"
)

// Simulate a worker that died after persisting a REJECT but before blocking.
// No new attempt is allowed in the resumed worker. Readers must never see a
// terminal job with a recovery window that is still open, even during cleanup.
func TestRecoveredRejectionIsAtomic(t *testing.T) {
	ctx := context.Background()
	root := fixture(t)
	e := attach(t, root, &scripted{mode: "reject"})
	must(t, e.Add(ctx, sample("One"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	r := run{e: e, s: s}
	_, err = r.pipeline(ctx)
	var rejected rejection
	if !errors.As(err, &rejected) {
		t.Fatalf("did not persist rejection: %v", err)
	}
	must(t, e.Close())
	restored := attach(t, root, &scripted{mode: "forbid"})
	restored.KeepAwake = true
	checked := false
	restored.acquireAwake = func() (func() error, error) {
		return func() error {
			checked = true
			got, err := ReadTiming(ctx, restored.repo.Dir, restored.state, s.Contract.ID)
			if err != nil || got.State != "blocked" || got.Delivered != nil || got.Under300s != nil ||
				len(got.Resumptions) != 1 || got.Resumptions[0].Outcome != "failed" || got.Resumptions[0].Ended == nil {
				t.Errorf("blocked state and recovery were not committed together: %+v %v", got, err)
			}
			return nil
		}, nil
	}
	if err = restored.Work(ctx, true); !errors.As(err, &rejected) || !checked {
		t.Fatal(err)
	}
	if count(t, restored, "SELECT count(*) FROM attempts") != 6 || count(t, restored, "SELECT count(*) FROM receipts") != 0 {
		t.Fatal("lost rejection on recovery")
	}
}
