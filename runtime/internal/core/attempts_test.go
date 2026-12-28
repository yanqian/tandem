package core

import (
	"context"
	"errors"
	"testing"
)

func TestAttemptHistoryIncludesFailures(t *testing.T) {
	ctx := context.Background()
	e, f := flow(t, fixture(t), 0)
	f.badJSON = true
	must(t, e.Add(ctx, sample("One"), 0))
	must(t, e.Work(ctx, true))
	f.refuse = true
	must(t, e.Verify(ctx))
	// Even if someone recalculates the local journal head, the intent and
	// receipt must continue to name the original set of attempts.
	_, err := e.db.Exec("UPDATE attempts SET events=x'012345' WHERE outcome='failed'")
	must(t, err)
	if e.Verify(ctx) == nil {
		t.Fatal("accepted modified recovery evidence")
	}
	status, err := e.Status()
	must(t, err)
	head, err := attemptDigest(e.db, status[0].Run)
	must(t, err)
	_, err = e.db.Exec("UPDATE attempt_heads SET seal=?", head)
	must(t, err)
	if e.Verify(ctx) == nil {
		t.Fatal("receipt accepted a different attempt journal")
	}
	_, err = e.db.Exec("DELETE FROM attempts WHERE outcome='failed'")
	must(t, err)
	if e.Verify(ctx) == nil {
		t.Fatal("accepted missing failure")
	}
}

func TestNoTruncatedRepairOnResume(t *testing.T) {
	ctx := context.Background()
	e, f := flow(t, fixture(t), 0)
	must(t, e.Add(ctx, sample("One"), 0))
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	f.stop = cancel
	if !errors.Is(e.Work(child, true), context.Canceled) {
		t.Fatal("expected interruption")
	}
	f.refuse = true
	if count(t, e, "SELECT count(*) FROM attempts WHERE outcome='interrupted'") != 1 {
		t.Fatal("missing interruption")
	}
	for _, stmt := range []string{
		"UPDATE attempts SET detail='lost context' WHERE outcome='interrupted'",
		"DELETE FROM attempts WHERE outcome='interrupted'",
		"DELETE FROM results WHERE step='review'; DELETE FROM attempts WHERE step='review'",
		"DELETE FROM attempt_heads",
	} {
		_, err := e.db.Exec(stmt)
		must(t, err)
		if e.Work(ctx, true) == nil || count(t, e, "SELECT count(*) FROM receipts") != 0 {
			t.Fatal("accepted incomplete attempt history")
		}
	}
}
