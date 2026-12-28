package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const planningTaskText = "Expose a version number and let users export that version."

// Only subscription traffic is simulated. Exercise the actual policy,
// confirmation seals, SQLite transactions, and read-only queue projection.
type planningRoles struct {
	t        *testing.T
	features []Contract
	audit    obj
	fault    string
	calls    []string
	started  int64
}

func (*planningRoles) Check(context.Context) error { return nil }

func (a *planningRoles) Call(ctx context.Context, request, schema []byte) ([]byte, []byte, error) {
	a.t.Helper()
	var p struct{ Role string }
	must(a.t, json.Unmarshal(request, &p))
	if !json.Valid(schema) || !bytes.Contains(request, []byte(planningTaskText)) || bytes.Contains(request, []byte("private-event-marker")) {
		a.t.Fatal("missing public request, invalid schema, or private adapter event leaked into a role")
	}
	if !bytes.Contains(request, []byte("explicitly replaces an interface")) || !bytes.Contains(request, []byte("conflict with protected tests")) {
		a.t.Fatal("planner and auditor must distinguish requested interface changes from protected tests")
	}
	a.calls = append(a.calls, p.Role)
	thread := "019afe9c-89a0-721f-a3c9-111111111111"
	var answer []byte
	switch p.Role {
	case "feature_planner":
		a.started = time.Now().UnixMilli()
		time.Sleep(2 * time.Millisecond)
		impact := []planImpact{}
		for _, c := range a.features {
			impact = append(impact, planImpact{c.ID, "Version is defined by app.go", []string{"R1"}})
		}
		answer = encode(obj{"features": a.features, "impact": impact})
	case "plan_auditor":
		if a.fault != "same_thread" {
			thread = "019afe9c-89a0-721f-a3c9-222222222222"
		}
		for _, c := range a.features {
			if !bytes.Contains(request, []byte(c.Goal)) {
				a.t.Fatal("reviewer did not receive all proposed contracts")
			}
		}
		answer = encode(a.audit)
	default:
		a.t.Fatalf("unexpected role %q", p.Role)
	}
	// Mirror the captured subscription JSONL shape in codex/client_test.go.
	// An optional adapter warning is private and never part of the proposal.
	bound := answer
	if p.Role == "plan_auditor" && a.fault == "unbound_answer" {
		bound = []byte(`{"coverage":"REJECT"}`)
	}
	events := bytes.Join([][]byte{
		encode(obj{"type": "thread.started", "thread_id": thread}),
		[]byte(`{"type":"turn.started"}`),
		[]byte(`{"type":"item.completed","item":{"id":"item_0","type":"error","severity":"warning","message":"private-event-marker"}}`),
		encode(obj{"type": "item.completed", "item": obj{"id": "item_1", "type": "agent_message", "phase": "final_answer", "text": string(bound)}}),
		[]byte(`{"type":"turn.completed"}`),
		nil,
	}, []byte("\n"))
	if p.Role == "plan_auditor" && a.fault == "missing_events" {
		events = nil
	}
	return answer, events, ctx.Err()
}

func planningFixture(t *testing.T) (*Engine, *planningRoles) {
	t.Helper()
	e := attach(t, fixture(t), &scripted{mode: "forbid"})
	one, two := sample("One"), sample("Two", "One")
	one.Depends = []string{}
	one.Goal = "Expose a version number"
	two.Goal = "Export the current version"
	one.Files = []string{"app.go", "One_test.go"}
	two.Files = []string{"app.go", "Two_test.go"}
	one.Criteria[0].Requirement = "Version returns a positive number"
	two.Criteria[0].Requirement = "Export includes the exact version number"
	a := &planningRoles{t: t, features: []Contract{one, two}}
	a.approveAll()
	e.agent = a
	return e, a
}

func (a *planningRoles) approveAll() {
	items := []obj{}
	for _, c := range a.features {
		items = append(items, obj{"id": c.ID, "decision": "PASS", "evidence": []string{"R1"}, "reason": "Covers the requested behavior and has a distinct regression test."})
	}
	a.audit = obj{"coverage": "PASS", "items": items}
}

func assertPlanningQueueEmpty(t *testing.T, e *Engine) {
	t.Helper()
	if count(t, e, "SELECT count(*) FROM jobs") != 0 || count(t, e, "SELECT count(*) FROM confirmations") != 0 {
		t.Fatal("unexpected jobs or confirmations")
	}
}

func rejectPlanning(t *testing.T, e *Engine) {
	t.Helper()
	ctx := context.Background()
	p, _ := e.PlanFeatures(ctx, planningTaskText)
	if p.Approved {
		t.Fatal("invalid plan did not fail closed")
	}
	if p.ID != "" && e.EnqueuePlan(ctx, p.ID, 0) == nil {
		t.Fatal("an unapproved batch was importable")
	}
	assertPlanningQueueEmpty(t, e)
}

func TestPlanningExplicitApprovalAndOrderedQueue(t *testing.T) {
	ctx := context.Background()
	e, a := planningFixture(t)
	start := time.Now().UnixMilli()
	p, err := e.PlanFeatures(ctx, planningTaskText)
	must(t, err)
	if !p.Approved || p.ID == "" || p.Started < start || p.Started > a.started || p.Elapsed <= 0 || !bytes.Equal(encode(p.Features), encode(a.features)) ||
		!slices.Equal(a.calls, []string{"feature_planner", "plan_auditor"}) || bytes.Contains(encode(p), []byte("private-event-marker")) {
		t.Fatal("plan did not bind both independent roles to the expected public scope")
	}
	assertPlanningQueueEmpty(t, e)

	// Caller-side edits cannot modify the approved batch. Import from a
	// freshly opened engine, without making another model call.
	p.Features[0].Files[0] = "unauthorized.go"
	p.Features[1].Depends = nil
	root := filepath.Dir(e.state)
	must(t, e.Close())
	next := attach(t, root, &scripted{mode: "forbid"})
	time.Sleep(3 * time.Millisecond)
	must(t, next.EnqueuePlan(ctx, p.ID, 7))
	if next.EnqueuePlan(ctx, p.ID, 99) == nil {
		t.Fatal("batch imported twice")
	}
	q, err := ReadQueue(ctx, next.repo.Dir, next.state)
	must(t, err)
	if q.Total != 2 || q.Queued != 2 || q.Waiting != 1 || !slices.Equal(q.Ready, []string{"One"}) ||
		!slices.Equal(q.Jobs[1].WaitingOn, []string{"One"}) || count(t, next, "SELECT count(*) FROM confirmations") != 2 {
		t.Fatal(q)
	}
	for i, c := range a.features {
		job := q.Jobs[i]
		if job.ID != c.ID || job.Priority != 7 || job.Confirmed != q.Jobs[0].Confirmed || job.Confirmed != p.Started {
			t.Fatalf("changed order, priority or original clock: %+v", job)
		}
		var raw []byte
		must(t, next.db.QueryRow("SELECT contract FROM jobs WHERE id=?", job.ID).Scan(&raw))
		if !bytes.Equal(raw, encode(c)) {
			t.Fatal("import changed a reviewed contract")
		}
		must(t, verifyConfirmation(next.db, job.ID, job.Confirmed, next.fingerprint, raw))
	}
	var accepted int64
	must(t, next.db.QueryRow("SELECT accepted FROM feature_plans WHERE id=?", p.ID).Scan(&accepted))
	if accepted < p.Started+p.Elapsed {
		t.Fatal("batch accepted before the audit finished")
	}
	claimed, err := next.claim(ctx)
	must(t, err)
	if claimed.Contract.ID != "One" || claimed.Confirmed != p.Started || claimed.Run == "" {
		t.Fatal("scheduler did not claim the first approved contract")
	}
}

func TestPlanningAtomicImport(t *testing.T) {
	ctx := context.Background()
	t.Run("conflicting_second_id", func(t *testing.T) {
		e, _ := planningFixture(t)
		p, err := e.PlanFeatures(ctx, planningTaskText)
		must(t, err)
		existing := sample("Two")
		must(t, e.Add(ctx, existing, 11))
		if e.EnqueuePlan(ctx, p.ID, 7) == nil {
			t.Fatal("imported a conflicting batch")
		}
		q, err := ReadQueue(ctx, e.repo.Dir, e.state)
		must(t, err)
		if q.Total != 1 || q.Jobs[0].ID != "Two" || q.Jobs[0].Priority != 11 || count(t, e, "SELECT count(*) FROM confirmations") != 1 {
			t.Fatal(q)
		}
		must(t, verifyConfirmation(e.db, "Two", q.Jobs[0].Confirmed, e.fingerprint, encode(existing)))
	})
	t.Run("second_confirmation_aborted", func(t *testing.T) {
		e, _ := planningFixture(t)
		p, err := e.PlanFeatures(ctx, planningTaskText)
		must(t, err)
		_, err = e.db.Exec(`CREATE TRIGGER fail_second_confirmation BEFORE INSERT ON confirmations
 WHEN NEW.id='Two' BEGIN SELECT RAISE(ABORT,'simulated persistence failure'); END`)
		must(t, err)
		if e.EnqueuePlan(ctx, p.ID, 7) == nil {
			t.Fatal("accepted a partial batch")
		}
		assertPlanningQueueEmpty(t, e)
		_, err = e.db.Exec("DROP TRIGGER fail_second_confirmation")
		must(t, err)
		must(t, e.EnqueuePlan(ctx, p.ID, 7))
		if count(t, e, "SELECT count(*) FROM confirmations") != 2 || count(t, e, "SELECT count(*) FROM jobs") != 2 {
			t.Fatal("rolled-back import consumed the plan")
		}
	})
	t.Run("changed_policy_after_restart", func(t *testing.T) {
		e, _ := planningFixture(t)
		p, err := e.PlanFeatures(ctx, planningTaskText)
		must(t, err)
		path := filepath.Join(e.state, "config.yaml")
		data, err := os.ReadFile(path)
		must(t, err)
		must(t, os.WriteFile(path, append(data, '\n'), 0600))
		reopened := attach(t, filepath.Dir(e.state), &scripted{mode: "forbid"})
		if reopened.EnqueuePlan(ctx, p.ID, 7) == nil {
			t.Fatal("imported under a different policy")
		}
		assertPlanningQueueEmpty(t, reopened)
	})
}

func TestPlanningRequiresCompleteAuthorizedContracts(t *testing.T) {
	for name, mutate := range map[string]func([]Contract){
		"omitted_files":                    func(c []Contract) { c[0].Files = nil },
		"forward_dependency":               func(c []Contract) { c[0], c[1] = c[1], c[0] },
		"no_test_scope":                    func(c []Contract) { c[0].Files = []string{"app.go"} },
		"unauthorized_file":                func(c []Contract) { c[1].Files[0] = "other.go" },
		"shared_test":                      func(c []Contract) { c[1].Files[1] = "One_test.go" },
		"shared_source_without_dependency": func(c []Contract) { c[1].Depends = []string{} },
		"null_dependencies":                func(c []Contract) { c[0].Depends = nil },
		"unknown_dependency":               func(c []Contract) { c[1].Depends = []string{"One", "Missing"} },
		"cycle":                            func(c []Contract) { c[0].Depends = []string{"Two"} },
		"self_dependency":                  func(c []Contract) { c[0].Depends = []string{"One"} },
		"duplicate_dependency":             func(c []Contract) { c[1].Depends = []string{"One", "One"} },
		"duplicate_id":                     func(c []Contract) { c[1].ID = "One" },
		"missing_acceptance":               func(c []Contract) { c[1].Criteria = []Criterion{} },
		"blank_acceptance":                 func(c []Contract) { c[0].Criteria[0].Requirement = "  " },
		"duplicate_acceptance":             func(c []Contract) { c[0].Criteria = append(c[0].Criteria, c[0].Criteria[0]) },
	} {
		t.Run(name, func(t *testing.T) {
			e, a := planningFixture(t)
			mutate(a.features)
			a.approveAll()
			rejectPlanning(t, e)
		})
	}
	t.Run("outside_batch_even_if_registered", func(t *testing.T) {
		ctx := context.Background()
		e, a := planningFixture(t)
		must(t, e.Add(ctx, sample("Three"), 0))
		a.features[1].Depends = append(a.features[1].Depends, "Three")
		p, _ := e.PlanFeatures(ctx, planningTaskText)
		if p.Approved || (p.ID != "" && e.EnqueuePlan(ctx, p.ID, 0) == nil) ||
			count(t, e, "SELECT count(*) FROM jobs") != 1 || count(t, e, "SELECT count(*) FROM confirmations") != 1 {
			t.Fatal("accepted external dependency or modified existing queue")
		}
	})
}

func TestPlanningBatchLimits(t *testing.T) {
	e, a := planningFixture(t)
	a.features = []Contract{}
	a.approveAll()
	rejectPlanning(t, e)

	// Authorize enough unique test files to isolate the batch-size boundary
	// from file scope and overlap rules. Every shared-file edge is declared.
	allow := []string{"app.go"}
	var ids []string
	for i := 1; i <= 13; i++ {
		id := fmt.Sprintf("Feature%d", i)
		c := sample(id)
		c.Goal = fmt.Sprintf("Support format %d", i)
		c.Depends = append([]string{}, ids...)
		c.Files = []string{"app.go", id + "_test.go"}
		ids = append(ids, id)
		allow = append(allow, c.Files[1])
		a.features = append(a.features, c)
	}
	state := filepath.Join(filepath.Dir(e.state), "large-state")
	must(t, Init(e.repo.Dir, state, "fixture", allow))
	large, err := Open(e.repo.Dir, state)
	must(t, err)
	defer large.Close()
	large.agent, large.tests = a, &scripted{mode: "forbid"}
	a.approveAll()
	rejectPlanning(t, large)
	a.features = a.features[:12]
	a.approveAll()
	p, err := large.PlanFeatures(context.Background(), planningTaskText)
	must(t, err)
	if !p.Approved || len(p.Features) != 12 {
		t.Fatal("rejected valid maximum size")
	}
	assertPlanningQueueEmpty(t, large)
}

func TestPlanningRequiresIndependentCompleteAudit(t *testing.T) {
	for _, fault := range []string{"missing_item", "duplicate_item", "extra_item", "unknown_item", "coverage", "reject", "uncertain", "blank_reason", "same_thread", "missing_events", "unbound_answer"} {
		t.Run(fault, func(t *testing.T) {
			e, a := planningFixture(t)
			items := a.audit["items"].([]obj)
			switch fault {
			case "missing_item":
				a.audit["items"] = items[:1]
			case "duplicate_item":
				items[1]["id"] = "One"
			case "extra_item":
				a.audit["items"] = append(items, obj{"id": "Extra", "decision": "PASS", "reason": "unsupported"})
			case "unknown_item":
				items[1]["id"] = "Extra"
			case "coverage":
				a.audit["coverage"] = "REJECT"
			case "reject":
				items[1]["decision"] = "REJECT"
			case "uncertain":
				items[0]["decision"] = "INCONCLUSIVE"
			case "blank_reason":
				items[0]["reason"] = " "
			default:
				a.fault = fault
			}
			rejectPlanning(t, e)
			if !slices.Equal(a.calls, []string{"feature_planner", "plan_auditor"}) {
				t.Fatal("did not exercise the independent audit", a.calls)
			}
		})
	}
}

func TestPlanningRejectsInvalidRequestBeforeModel(t *testing.T) {
	e, a := planningFixture(t)
	for _, input := range []string{" ", string([]byte{0xff}), strings.Repeat("x", 32769)} {
		if _, err := e.PlanFeatures(context.Background(), input); err == nil {
			t.Fatal("accepted an invalid request")
		}
	}
	if len(a.calls) != 0 || count(t, e, "SELECT count(*) FROM feature_plans") != 0 {
		t.Fatal("invalid request reached the model or store")
	}
}

func TestPlanningEnqueueChecksStoredEvidence(t *testing.T) {
	ctx := context.Background()
	e, _ := planningFixture(t)
	p, err := e.PlanFeatures(ctx, planningTaskText)
	must(t, err)
	runtimeID := e.runtimeID
	e.runtimeID = "different"
	if e.EnqueuePlan(ctx, p.ID, 3) == nil {
		t.Fatal("accepted stale runtime")
	}
	e.runtimeID = runtimeID
	// Appending whitespace keeps the JSON valid, but invalidates the exact
	// material that the operator reviewed and chose by its plan ID.
	_, err = e.db.Exec("UPDATE feature_plans SET body=CAST(body || ' ' AS BLOB) WHERE id=?", p.ID)
	must(t, err)
	if e.EnqueuePlan(ctx, p.ID, 3) == nil || count(t, e, "SELECT count(*) FROM feature_plans WHERE accepted IS NOT NULL") != 0 {
		t.Fatal("imported a modified plan")
	}
	assertPlanningQueueEmpty(t, e)
}

func TestPlanningChecksBaselineAtBothBoundaries(t *testing.T) {
	ctx := context.Background()
	e, _ := planningFixture(t)
	p, err := e.PlanFeatures(ctx, planningTaskText)
	must(t, err)
	// Another delivery or source change can consume a reserved test path.
	must(t, os.WriteFile(filepath.Join(e.repo.Dir, "One_test.go"), []byte("package main\n"), 0600))
	git(t, e.repo.Dir, "add", "One_test.go")
	git(t, e.repo.Dir, "commit", "-qm", "existing baseline test")
	if e.EnqueuePlan(ctx, p.ID, 7) == nil {
		t.Fatal("imported against a changed baseline")
	}
	rejectPlanning(t, e)
}
