package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// Public feature planning and candidate development have different journals
// but must not spend a request on either side of an observed quota pause.
func TestPlanningCooldownSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	e, _ := planningFixture(t)
	root := filepath.Dir(e.state)
	e.agent = busyAgent{}
	if _, err := e.PlanFeatures(ctx, planningTaskText); err == nil {
		t.Fatal("accepted provider quota failure")
	}
	must(t, e.Close())
	reopened := attach(t, root, &scripted{mode: "forbid"})
	assertPlanningQueueEmpty(t, reopened)
	var ended int64
	var events []byte
	must(t, reopened.db.QueryRow(`SELECT ended,events FROM planning_attempts
 WHERE step='feature_planner' AND outcome='failed'`).Scan(&ended, &events))
	if !bytes.Contains(events, []byte(busyEvent)) {
		t.Fatal("missing failure evidence")
	}
	for _, tc := range []struct{ delta, expected int64 }{{59999, ended + 60000}, {60000, 0}} {
		next, err := retryAt(reopened.db, ended+tc.delta)
		must(t, err)
		if next != tc.expected {
			t.Fatal("wrong planning cooldown", next)
		}
	}
	must(t, reopened.Add(ctx, sample("One"), 0))
	s, err := reopened.claim(ctx)
	must(t, err)
	if err = reopened.startAttempt(ctx, s.Run, "plan", 1, true); !errors.Is(err, errDeferPlanning) {
		t.Fatal("worker bypassed planning cooldown", err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err = reopened.startPlanningAttempt(short, "feature_planner", planningCall{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("planning bypassed cooldown", err)
	}
	if count(t, reopened, "SELECT count(*) FROM attempts") != 0 || count(t, reopened, "SELECT count(*) FROM planning_attempts") != 1 {
		t.Fatal("waiting created extra attempts")
	}
}

type workerLimitDuringPlan struct {
	*planningRoles
	e      *Engine
	run    string
	cancel context.CancelFunc
}

func (a *workerLimitDuringPlan) Call(ctx context.Context, request, schema []byte) ([]byte, []byte, error) {
	answer, events, err := a.planningRoles.Call(ctx, request, schema)
	if err == nil && len(a.calls) == 1 {
		// This transaction also checks that no SQLite writer lock was held
		// across the request. Simulate another lane observing a quota error.
		err = mutateAttempts(ctx, a.e.db, a.run, func(tx *sql.Tx) error {
			reason := "quota error"
			return finishAttempt(tx, a.run, "plan", 1, "failed", &reason, []byte(busyEvent))
		})
		time.AfterFunc(100*time.Millisecond, a.cancel)
	}
	return answer, events, err
}

func TestPlanningAuditorWaitsForWorkerCooldown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e, a := planningFixture(t)
	must(t, e.Add(ctx, sample("Three"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	must(t, e.startAttempt(ctx, s.Run, "plan", 1, false))
	e.agent = &workerLimitDuringPlan{a, e, s.Run, cancel}
	if _, err = e.PlanFeatures(ctx, planningTaskText); !errors.Is(err, context.Canceled) {
		t.Fatal("auditor did not wait", err)
	}
	if !slices.Equal(a.calls, []string{"feature_planner"}) || count(t, e, "SELECT count(*) FROM planning_attempts WHERE step='plan_auditor'") != 0 ||
		count(t, e, "SELECT count(*) FROM feature_plans") != 0 {
		t.Fatal("auditor started despite a committed 429")
	}
}

type planningFault struct {
	*planningRoles
	cancel context.CancelFunc
}

func (a *planningFault) Call(ctx context.Context, request, schema []byte) ([]byte, []byte, error) {
	answer, events, err := a.planningRoles.Call(ctx, request, schema)
	switch {
	case a.fault == "unbound_planner" && len(a.calls) == 1:
		return answer, []byte("private-unbound-events"), nil
	case a.fault == "canceled_audit" && len(a.calls) == 2:
		a.cancel()
		return []byte("private-partial-response"), []byte("private-partial-events"), context.Canceled
	case a.fault == "limited_audit" && len(a.calls) == 2:
		return nil, []byte(busyEvent), errors.New("private-adapter-error")
	}
	return answer, events, err
}

func TestPlanningFailureEvidenceCannotAuthorizeImport(t *testing.T) {
	for _, tc := range []struct{ fault, step, outcome string }{
		{"invalid_draft", "feature_planner", "failed"},
		{"unbound_planner", "feature_planner", "failed"},
		{"same_thread", "plan_auditor", "failed"},
		{"unbound_answer", "plan_auditor", "failed"},
		{"limited_audit", "plan_auditor", "failed"},
		{"canceled_audit", "plan_auditor", "interrupted"},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			e, a := planningFixture(t)
			a.fault = tc.fault
			if a.fault == "invalid_draft" {
				a.features[1].Files[0] = "private-forbidden.go"
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.agent = &planningFault{a, cancel}
			p, err := e.PlanFeatures(ctx, planningTaskText)
			if err == nil || p.ID != "" || p.Approved {
				t.Fatal("failed operation produced an importable plan")
			}
			if tc.step == "feature_planner" && len(a.calls) != 1 {
				t.Fatal("sent invalid draft for review")
			}
			var detail, events []byte
			var ended int64
			must(t, e.db.QueryRow(`SELECT detail,events,ended FROM planning_attempts
 WHERE step=? AND outcome=? AND ended>=started`, tc.step, tc.outcome).Scan(&detail, &events, &ended))
			var failure planningFailure
			must(t, json.Unmarshal(detail, &failure))
			r := failure.Record
			if r.Request != planningTaskText || r.Finished != ended || len(events) == 0 || failure.Reason == "" || len(r.Planner.Answer) == 0 ||
				tc.step == "plan_auditor" && (len(r.Planner.Events) == 0 || len(r.Auditor.Request) == 0) {
				t.Fatal("missing private request, response, trace or predecessor")
			}
			if tc.fault == "canceled_audit" && string(r.Auditor.Answer) != "private-partial-response" {
				t.Fatal("lost interrupted response")
			}
			if tc.fault == "limited_audit" {
				next, err := retryAt(e.db, ended)
				must(t, err)
				if next != ended+cooldown.Milliseconds() {
					t.Fatal("auditor failure did not pause model calls")
				}
			}
			if count(t, e, "SELECT count(*) FROM feature_plans") != 0 || e.EnqueuePlan(context.Background(), hash(encode(r)), 0) == nil {
				t.Fatal("failure journal authorized import")
			}
			assertPlanningQueueEmpty(t, e)
		})
	}
}

func TestPlanningEnqueueRechecksBaseAfterWriterWait(t *testing.T) {
	e, _ := planningFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, err := e.PlanFeatures(ctx, planningTaskText)
	must(t, err)
	tx, err := e.db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	before := e.db.Stats().WaitCount
	done := make(chan error, 1)
	go func() { done <- e.EnqueuePlan(ctx, p.ID, 2) }()
	for e.db.Stats().WaitCount == before {
		select {
		case err := <-done:
			t.Fatal("enqueue did not wait for the writer slot", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	// The checkout advances after the caller arrived and before it may write.
	git(t, e.repo.Dir, "commit", "--allow-empty", "-qm", "advance while enqueue waits")
	must(t, tx.Commit())
	if err := <-done; !errors.Is(err, errPlan) {
		t.Fatal("trusted the pre-wait Git baseline", err)
	}
	assertPlanningQueueEmpty(t, e)
	if count(t, e, "SELECT count(*) FROM feature_plans WHERE accepted IS NOT NULL") != 0 {
		t.Fatal("consumed stale plan")
	}
}

func TestPlanningDoesNotBypassRunJournal(t *testing.T) {
	e, _ := planningFixture(t)
	ctx := context.Background()
	if e.startAttempt(ctx, "", "plan", 1, false) == nil {
		t.Fatal("unsealed worker attempt")
	}
	if _, err := e.startPlanningAttempt(ctx, "unrecognized", planningCall{}); err == nil {
		t.Fatal("unknown unpaced role")
	}
	if count(t, e, "SELECT count(*) FROM attempts") != 0 || count(t, e, "SELECT count(*) FROM planning_attempts") != 0 {
		t.Fatal("invalid lane recorded an attempt")
	}
}
