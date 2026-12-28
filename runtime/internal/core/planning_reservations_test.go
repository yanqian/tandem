package core

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestPlanningConcurrentTestReservations(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	e, a := planningFixture(t)
	a.features = a.features[:1]
	a.approveAll()
	first, err := e.PlanFeatures(ctx, planningTaskText)
	must(t, err)
	// Two independent previews, different feature IDs, same HEAD and
	// explicitly selected new regression path.
	a.features[0].ID = "Other"
	a.approveAll()
	second, err := e.PlanFeatures(ctx, planningTaskText)
	must(t, err)
	if first.ID == second.ID || first.Repository.Revision != second.Repository.Revision || !first.Approved || !second.Approved {
		t.Fatal("expected two approved previews at the same baseline")
	}
	next := attach(t, filepath.Dir(e.state), &scripted{mode: "forbid"})
	start := make(chan struct{})
	done := make(chan error, 2)
	confirm := func(engine *Engine, id string) {
		<-start
		done <- engine.EnqueuePlan(ctx, id, 0)
	}
	go confirm(e, first.ID)
	go confirm(next, second.ID)
	close(start)
	won, lost := <-done, <-done
	if won != nil {
		won, lost = lost, won
	}
	if won != nil || !errors.Is(lost, ErrTestPathReserved) || count(t, e, "SELECT count(*) FROM jobs") != 1 || count(t, e, "SELECT count(*) FROM confirmations") != 1 || count(t, e, "SELECT count(*) FROM feature_plans WHERE accepted IS NOT NULL") != 1 {
		t.Fatal("competing confirmations did not yield a single owner", won, lost)
	}
	c := sample("Manual")
	c.Files = []string{"app.go", "One_test.go"}
	if err := next.Add(ctx, c, 0); !errors.Is(err, ErrTestPathReserved) {
		t.Fatal("manual insertion bypassed plan reservation", err)
	}
}

func TestPlanningTestReservationThroughoutUnfinishedWork(t *testing.T) {
	ctx := context.Background()
	e, _ := planningFixture(t)
	p, err := e.PlanFeatures(ctx, planningTaskText)
	must(t, err)
	owner := sample("Manual")
	owner.Files = []string{"app.go", "Two_test.go"}
	must(t, e.Add(ctx, owner, 10))
	assertRefused := func(state string) {
		t.Helper()
		if err := e.EnqueuePlan(ctx, p.ID, 20); !errors.Is(err, ErrTestPathReserved) {
			t.Fatalf("lost %s reservation: %v", state, err)
		}
		var got string
		must(t, e.db.QueryRow("SELECT state FROM jobs WHERE id='Manual'").Scan(&got))
		if got != state || count(t, e, "SELECT count(*) FROM jobs") != 1 || count(t, e, "SELECT count(*) FROM confirmations") != 1 || count(t, e, "SELECT count(*) FROM feature_plans WHERE accepted IS NOT NULL") != 0 {
			t.Fatal("partial batch or damaged reservation", state)
		}
	}
	assertRefused("queued")
	s, err := e.claim(ctx)
	must(t, err)
	assertRefused("active")
	must(t, e.block(s.Run, "test interruption"))
	assertRefused("blocked")
}

func TestPlanningTestReservationsPreserveContinuousAdds(t *testing.T) {
	ctx := context.Background()
	e, a := planningFixture(t)
	// An omitted list does not reserve every writable file. Two explicit
	// batches can still share source when the new test files are distinct.
	must(t, e.Add(ctx, sample("Legacy"), 0))
	a.features = a.features[:1]
	for _, id := range []string{"One", "Two"} {
		a.features[0].ID = id
		a.features[0].Files = []string{"app.go", id + "_test.go"}
		a.approveAll()
		p, err := e.PlanFeatures(ctx, planningTaskText)
		must(t, err)
		must(t, e.EnqueuePlan(ctx, p.ID, 0))
	}
	next := sample("Three", "Two")
	next.Files = []string{"app.go", "Three_test.go"}
	must(t, e.Add(ctx, next, 0))
	must(t, e.Add(ctx, sample("Another"), 0))
	if count(t, e, "SELECT count(*) FROM jobs") != 5 {
		t.Fatal("unrelated work was not retained")
	}
	// A changed list must not erase a sealed reservation.
	_, err := e.db.Exec("UPDATE jobs SET contract=? WHERE id='Three'", encode(sample("Three", "Two")))
	must(t, err)
	next.ID = "Changed"
	if e.Add(ctx, next, 0) == nil {
		t.Fatal("trusted altered reservation")
	}
}
