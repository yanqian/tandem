package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tandem.local/runtime/internal/gocheck"
)

// These actors exercise the journal and real Git publication without making
// subscription calls. Distinct canaries stand for raw failures and probes.
type unavailableRole struct {
	subscription
	step     string
	failures int
}

func (a *unavailableRole) Call(ctx context.Context, request, schema []byte) ([]byte, []byte, error) {
	var v struct{ Role string }
	if err := json.Unmarshal(request, &v); err != nil {
		return nil, nil, err
	}
	if v.Role == a.step {
		a.failures++
		return []byte("{private-invalid-answer"), []byte("private-raw-transcript"), nil
	}
	return a.subscription.Call(ctx, request, schema)
}

func blockedRole(t *testing.T, e *Engine, step string) {
	t.Helper()
	a := &unavailableRole{subscription: e.agent, step: step}
	e.agent = a
	defer func() { e.agent = a.subscription }()
	ctx := context.Background()
	must(t, e.Add(ctx, sample("One"), 0))
	if err := e.Work(ctx, true); err == nil || a.failures != 2 {
		t.Fatalf("expected exhaustion at %s: %v, calls %d", step, err, a.failures)
	}
}

func TestRecoveryReplaceOnlyReviewer(t *testing.T) {
	ctx := context.Background()
	root := fixture(t)
	f := &scripted{}
	e := attach(t, root, f)
	blockedRole(t, e, "review")
	f.mode = "forbid"
	before, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if before.State != "blocked" || before.FullAttempts != 1 || before.Candidates != 1 || before.Verdict != nil {
		t.Fatal(before)
	}
	report, err := ReadRecovery(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if report.Authorized || report.Class != "agent_response" || report.Action != replaceAgent || report.Retained != 5 || report.Attempt != 2 || report.Step != "review" || report.Run != *before.Run || bytes.Contains(encode(report), []byte("private-")) {
		t.Fatal(report)
	}
	for _, wrong := range []string{"", "force", retryStep} {
		if _, err = e.Recover(ctx, "One", wrong); err == nil {
			t.Fatal("invalid authorization", wrong)
		}
	}
	if count(t, e, "SELECT count(*) FROM recovery_grants") != 0 || count(t, e, "SELECT count(*) FROM jobs WHERE state='blocked'") != 1 {
		t.Fatal("query changed state")
	}
	unlock, err := e.lock()
	must(t, err)
	if _, err = e.Recover(ctx, "One", replaceAgent); err == nil {
		t.Fatal("authorized while worker held project lock")
	}
	must(t, unlock.Close())
	authorized, err := e.Recover(ctx, "One", replaceAgent)
	must(t, err)
	if !authorized.Authorized || authorized.State != "active" || authorized.Confirmed != before.Confirmed || authorized.Claimed != *before.Claimed {
		t.Fatal(authorized)
	}
	if _, err = e.Recover(ctx, "One", replaceAgent); err == nil {
		t.Fatal("duplicate grant")
	}
	if count(t, e, "SELECT count(*) FROM attempts") != len(before.Attempts) {
		t.Fatal("authorization ran work")
	}
	must(t, e.Close())

	// The replacement may itself be interrupted. The single grant survives.
	next := &scripted{}
	resumed := attach(t, root, next)
	paused := &pauseBeforeReview{next, make(chan struct{})}
	resumed.agent = paused
	child, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- resumed.Work(child, true) }()
	select {
	case <-paused.entered:
	case err := <-done:
		t.Fatal(err)
	case <-child.Done():
		t.Fatal(child.Err())
	}
	if _, err := resumed.Recovery(ctx, "One"); err == nil {
		t.Fatal("classified live worker as interrupted")
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	interrupted, err := ReadRecovery(ctx, resumed.repo.Dir, resumed.state, "One")
	must(t, err)
	if interrupted.Class != "interrupted" || interrupted.Action != "resume" || interrupted.Step != "review" || interrupted.Attempt != 3 {
		t.Fatal(interrupted)
	}
	resumed.agent = next
	must(t, resumed.Work(ctx, true))
	next.mode = "forbid"
	must(t, resumed.Verify(ctx))
	after, err := ReadTiming(ctx, resumed.repo.Dir, resumed.state, "One")
	must(t, err)
	if strings.Join(next.calls, ",") != "review" || after.State != "delivered" || *after.Run != *before.Run || *after.Claimed != *before.Claimed ||
		after.Confirmed != before.Confirmed || *after.CandidateFrozen != *before.CandidateFrozen || after.Total != *after.Delivered-before.Confirmed ||
		after.Candidates != 1 || after.FullAttempts != 1 || len(after.Recoveries) != 1 || after.Recoveries[0].Attempt != 2 ||
		len(after.Resumptions) != 2 || len(after.Attempts) != len(before.Attempts)+2 || after.Attempts[7].Outcome != "interrupted" ||
		after.Attempts[8].Number != 4 || after.Attempts[8].Decision != "PASS" || bytes.Contains(encode(after), []byte("private-")) {
		t.Fatal(after, next.calls)
	}
	if _, err = resumed.Recover(ctx, "One", replaceAgent); err == nil {
		t.Fatal("reopened delivered run")
	}
	_, err = resumed.db.Exec("DELETE FROM recovery_grants")
	must(t, err)
	if resumed.Verify(ctx) == nil {
		t.Fatal("receipt survived missing authorization")
	}
}

type interruptedCheck struct{ *scripted }

func (f interruptedCheck) Run(ctx context.Context, files map[string]string, probe string) (string, error) {
	if probe != "" {
		return "private-setup", context.DeadlineExceeded
	}
	return f.scripted.Run(ctx, files, probe)
}

func TestRecoveryRetriesMissingCheck(t *testing.T) {
	ctx := context.Background()
	f := &scripted{}
	e := attach(t, fixture(t), f)
	e.tests = interruptedCheck{f}
	must(t, e.Add(ctx, sample("One"), 0))
	if e.Work(ctx, true) == nil {
		t.Fatal("delivered with missing check")
	}
	q, err := e.Recovery(ctx, "One")
	must(t, err)
	if q.Class != "check_timeout" || q.Action != retryStep || q.Step != "private" || q.Retained != 4 {
		t.Fatal(q)
	}
	if _, err = e.Recover(ctx, "One", replaceAgent); err == nil {
		t.Fatal("role replacement authorized a check")
	}
	_, err = e.Recover(ctx, "One", retryStep)
	must(t, err)
	e.tests = f
	must(t, e.Work(ctx, true))
	must(t, e.Verify(ctx))
	if strings.Join(f.calls, ",") != "plan,code,full,probe,review" || count(t, e, "SELECT count(*) FROM attempts WHERE step='private'") != 2 ||
		count(t, e, "SELECT count(*) FROM receipts") != 1 {
		t.Fatal(f.calls)
	}
}

func TestRecoveryRefusesSemanticBlocks(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ mode, class string }{
		{"reject", "independent_rejection"}, {"insufficient", "inconclusive"}, {"fail", "check_incomplete"},
		{"compiler", "private_compilation"}, {"budget", "repair_budget_exhausted"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := &scripted{mode: tc.mode}
			var e *Engine
			if tc.mode == "budget" {
				e, _ = flow(t, fixture(t), maxRepairs)
			} else {
				e = attach(t, fixture(t), f)
			}
			if tc.mode == "compiler" {
				e.tests = failedTimingCompiler{f}
			}
			must(t, e.Add(ctx, sample("One"), 0))
			if e.Work(ctx, true) == nil {
				t.Fatal("expected blocked run")
			}
			before := count(t, e, "SELECT count(*) FROM attempts")
			q, err := e.Recovery(ctx, "One")
			must(t, err)
			if q.Class != tc.class || q.Action != "" {
				t.Fatal(q)
			}
			for _, action := range []string{retryStep, replaceAgent} {
				if _, err := e.Recover(ctx, "One", action); err == nil {
					t.Fatal("reopened semantic decision")
				}
			}
			if count(t, e, "SELECT count(*) FROM attempts") != before || count(t, e, "SELECT count(*) FROM jobs WHERE state='blocked'") != 1 ||
				count(t, e, "SELECT count(*) FROM recovery_grants") != 0 {
				t.Fatal("blocked run changed")
			}
		})
	}
}

func TestRecoveryExhaustion(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{})
	blockedRole(t, e, "plan")
	_, err := e.Recover(ctx, "One", replaceAgent)
	must(t, err)
	a := &unavailableRole{subscription: e.agent, step: "plan"}
	e.agent = a
	if e.Work(ctx, true) == nil || a.failures != 1 {
		t.Fatal("replacement budget not bounded")
	}
	q, err := e.Recovery(ctx, "One")
	must(t, err)
	if q.Class != "recovery_exhausted" || q.Action != "" || q.Attempt != 3 {
		t.Fatal(q)
	}
	if _, err = e.Recover(ctx, "One", replaceAgent); err == nil {
		t.Fatal("granted additional chance")
	}
}

func TestRecoveryRefusesChangedInputs(t *testing.T) {
	ctx := context.Background()
	f := &scripted{}
	e := attach(t, fixture(t), f)
	blockedRole(t, e, "review")
	f.mode = "forbid"
	refuse := func() {
		t.Helper()
		if _, err := e.Recover(ctx, "One", replaceAgent); err == nil || count(t, e, "SELECT count(*) FROM recovery_grants") != 0 ||
			count(t, e, "SELECT count(*) FROM jobs WHERE state='blocked'") != 1 {
			t.Fatal("authorized after changed evidence")
		}
	}
	policy := filepath.Join(e.state, "config.yaml")
	original, err := os.ReadFile(policy)
	must(t, err)
	must(t, os.WriteFile(policy, append(original, '\n'), 0600))
	refuse()
	must(t, os.WriteFile(policy, original, 0600))
	runtimeID := e.runtimeID
	e.runtimeID = "changed"
	refuse()
	e.runtimeID = runtimeID
	head, err := e.repo.Head(ctx)
	must(t, err)
	git(t, e.repo.Dir, "update-ref", "refs/tandem/delivered", head)
	refuse()
	git(t, e.repo.Dir, "update-ref", "-d", "refs/tandem/delivered", head)
	for _, row := range []struct{ table, field, where string }{
		{"results", "value", "step='private'"}, {"attempts", "events", "step='review' AND number=2"}, {"jobs", "contract", "id='One'"},
	} {
		var saved []byte
		must(t, e.db.QueryRow("SELECT "+row.field+" FROM "+row.table+" WHERE "+row.where).Scan(&saved))
		update := "UPDATE " + row.table + " SET " + row.field + "=? WHERE " + row.where
		_, err = e.db.Exec(update, []byte("changed"))
		must(t, err)
		refuse()
		_, err = e.db.Exec(update, saved)
		must(t, err)
	}
	_, err = e.db.Exec("DELETE FROM results WHERE step='private'")
	must(t, err)
	refuse()
}

type freshRepair struct {
	*repairFlow
	seen bool
}

func (a *freshRepair) Call(ctx context.Context, request, schema []byte) ([]byte, []byte, error) {
	var v struct {
		Role, Instructions string
		Materials          map[string]json.RawMessage
	}
	must(a.t, json.Unmarshal(request, &v))
	if v.Role != "repair.1" {
		return a.repairFlow.Call(ctx, request, schema)
	}
	if a.seen || !strings.Contains(v.Instructions, "fresh replacement") || len(v.Materials) != 4 {
		a.t.Fatal("replacement did not start clean")
	}
	for _, k := range []string{"candidate", "counterexamples", "base", "allowed"} {
		if len(v.Materials[k]) == 0 {
			a.t.Fatalf("missing public material %s", k)
		}
	}
	for _, secret := range []string{"private-", "hidden-", "TestTandemProbe", "trace-", "actual full", "coding_history", "original_instructions"} {
		if bytes.Contains(request, []byte(secret)) {
			a.t.Fatalf("replacement received %q", secret)
		}
	}
	a.seen = true
	return encode(proposal{[]change{{"app.go", "package main\nfunc Version() string { return \"fixed\" }"}}}), []byte("fresh session"), nil
}

func TestRecoveryReplacementRepairKeepsCounterexample(t *testing.T) {
	ctx := context.Background()
	e, f := flow(t, fixture(t), 0)
	f.gap = true
	blockedRole(t, e, "repair.1")
	q, err := e.Recover(ctx, "One", replaceAgent)
	must(t, err)
	if q.Step != "repair.1" || q.Attempt != 2 || q.Retained != 8 {
		t.Fatal(q)
	}
	a := &freshRepair{repairFlow: f}
	e.agent = a
	must(t, e.Work(ctx, true))
	f.refuse = true
	must(t, e.Verify(ctx))
	x, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if !a.seen || strings.Join(f.probes, ",") != "full,private,extra,full,private,extra" || x.Candidates != 2 ||
		x.FullAttempts != 2 || x.Rechecks != 1 || x.Supplements != 1 || x.CandidateTimings[0].Decision != "REJECT" ||
		x.CandidateTimings[1].Retries != 2 || x.CandidateTimings[1].Decision != "PASS" || !x.Attempts[6].TestFailed {
		t.Fatal(f.probes, x)
	}
}

func TestRecoveryClassification(t *testing.T) {
	for _, tc := range []struct {
		step                     string
		err                      error
		transcript, events, want string
	}{
		{"review", context.DeadlineExceeded, "", "", "agent_timeout"},
		{"code", errors.New("private timeout"), "", busyEvent, "rate_limited"},
		{"plan", errors.New("429"), busyEvent, "", "agent_execution"},
		{"preflight", context.DeadlineExceeded, "", "", "private_compilation"},
		{"private", context.DeadlineExceeded, "--- FAIL: TestTandemProbe/A", "", "check_incomplete"},
		{"full", context.DeadlineExceeded, "setup", "", "check_timeout"},
	} {
		if got := failureClass(tc.step, false, tc.err, []byte(tc.transcript), []byte(tc.events)); got != tc.want {
			t.Errorf("step %s got %s want %s", tc.step, got, tc.want)
		}
	}
}

func TestRecoveryLegacyReadOnlyNoSchemaUpgrade(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{})
	blockedRole(t, e, "code")
	_, err := e.db.Exec("DROP TABLE recovery_grants")
	must(t, err)
	q, err := ReadRecovery(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if q.Step != "code" || q.Action != replaceAgent ||
		count(t, e, "SELECT count(*) FROM sqlite_master WHERE name='recovery_grants'") != 0 {
		t.Fatal(q)
	}
}

func TestRecoveryInspectsPublicationWithoutReplaying(t *testing.T) {
	ctx := context.Background()
	f := &scripted{}
	e := attach(t, fixture(t), f)
	must(t, e.Add(ctx, sample("One"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	check := func(class string, retained int) {
		t.Helper()
		q, err := ReadRecovery(ctx, e.repo.Dir, e.state, "One")
		must(t, err)
		if q.Class != class || q.Action != "resume" || q.Retained != retained || count(t, e, "SELECT count(*) FROM receipts") != 0 ||
			count(t, e, "SELECT count(*) FROM resumptions") != 0 {
			t.Fatal(q)
		}
		if _, err := e.Recover(ctx, "One", retryStep); err == nil {
			t.Fatal("authorized replacement of an active operation")
		}
	}
	check("resume_pending", 0)
	b, err := e.prepare(ctx, s)
	must(t, err)
	f.mode = "forbid"
	check("delivery_pending", 6)
	must(t, e.repo.Publish(ctx, b.Git, s.Tip, s.Head))
	check("receipt_pending", 6)
	must(t, e.Work(ctx, true))
	must(t, e.Verify(ctx))
	if count(t, e, "SELECT count(*) FROM receipts") != 1 || count(t, e, "SELECT count(*) FROM attempts") != 6 {
		t.Fatal("duplicate attempt or delivery")
	}
}

func TestRecoveryRechecksDependencyAfterAuthorization(t *testing.T) {
	ctx := context.Background()
	root := fixture(t)
	f := &scripted{}
	e := attach(t, root, f)
	must(t, e.Add(ctx, sample("One"), 0))
	must(t, e.Work(ctx, true))
	e.agent = &unavailableRole{subscription: f, step: "review"}
	must(t, e.Add(ctx, sample("Two", "One"), 0))
	if e.Work(ctx, true) == nil {
		t.Fatal("expected missing review")
	}
	q, err := ReadRecovery(ctx, e.repo.Dir, e.state, "Two")
	must(t, err)
	if q.Action != replaceAgent {
		t.Fatal(q)
	}
	_, err = e.Recover(ctx, "Two", replaceAgent)
	must(t, err)
	other := attach(t, root, &scripted{mode: "forbid"})
	other.tests = &regressionDouble{scripted: &scripted{}, at: 1, fail: gocheck.ErrTestFailure, log: "--- FAIL: TestIndependent (0.00s)\nFAIL\n"}
	if other.RegressionWorker(ctx, true) == nil {
		t.Fatal("missing upstream failure")
	}
	e.agent = f
	f.mode = "forbid"
	if e.Work(ctx, true) == nil || count(t, e, "SELECT count(*) FROM receipts") != 1 {
		t.Fatal("resumed against affected dependency")
	}
}
