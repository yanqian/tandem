package core

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tandem.local/runtime/internal/gitstore"
)

func draftStation(t *testing.T) (*Engine, *planningRoles) {
	t.Helper()
	root := fixture(t)
	t.Setenv("HOME", root)
	project, state, err := Locations(filepath.Join(root, "repo"))
	must(t, err)
	const pkg = "runtime/cmd/tandem"
	must(t, os.MkdirAll(filepath.Join(project, pkg), 0700))
	must(t, os.Rename(filepath.Join(project, "app.go"), filepath.Join(project, pkg, "app.go")))
	git(t, project, "add", ".")
	git(t, project, "commit", "-qm", "station")
	repo := gitstore.Repo{Dir: project, Workspace: true}
	base, err := repo.Head(context.Background())
	must(t, err)
	allow := []string{pkg + "/app.go", pkg + "/One_test.go", pkg + "/Two_test.go"}
	must(t, InitProject(project, state, "fixture", allow, pkg, "check", base, true))
	e, err := Open(project, state)
	must(t, err)
	t.Cleanup(func() { e.Close() })
	c := sample("One")
	c.Files = allow[:2]
	c.Depends = []string{}
	a := &planningRoles{t: t, features: []Contract{c}}
	a.approveAll()
	e.agent = a
	return e, a
}

func TestStationAbandonDraft(t *testing.T) {
	ctx := context.Background()
	e, a := draftStation(t)
	user := func(id string) ([]StationDraft, error) {
		return StationPlans(ctx, e.repo.Dir, e.policy.Baseline, e.fingerprint, id)
	}
	pending, err := e.PlanFeatures(ctx, planningTaskText)
	must(t, err)
	stale, err := e.PlanFeatures(ctx, planningTaskText)
	must(t, err)
	a.audit["coverage"] = "REJECT"
	rejected, err := e.PlanFeatures(ctx, planningTaskText)
	must(t, err)
	if rejected.Approved || !pending.Approved || !stale.Approved {
		t.Fatal("planner response setup")
	}
	view, err := user("")
	must(t, err)
	if len(view) != 3 || bytes.Contains(encode(view), []byte("private-event-marker")) {
		t.Fatal(view)
	}
	if _, err = user(pending.ID[:8]); err == nil {
		t.Fatal("prefix accepted")
	}
	abandoned, err := user(pending.ID)
	must(t, err)
	if len(abandoned) != 1 || abandoned[0].Abandoned == 0 || abandoned[0].Seal == "" {
		t.Fatal(abandoned)
	}
	if _, err = user(pending.ID); err == nil {
		t.Fatal("duplicate abandon")
	}
	if e.EnqueuePlan(ctx, pending.ID, 0) == nil {
		t.Fatal("abandoned draft was accepted")
	}
	assertPlanningQueueEmpty(t, e)
	if _, err = e.db.Exec("UPDATE feature_plans SET accepted=1 WHERE id=?", pending.ID); err == nil {
		t.Fatal("legacy confirmation bypassed tombstone")
	}

	// Commit a different job so the formerly approved plan is now stale.
	f := stationScript{&scripted{}}
	e.agent, e.tests = f, f
	rev := regressionDeliver(t, e, sample("Two"))
	must(t, e.RegressionWorker(ctx, true))
	producer, err := os.Executable()
	must(t, err)
	check := func() error {
		return WithSelfHostEvidence(ctx, e.repo.Dir, e.policy.Baseline, e.fingerprint, producer, rev, func(_ map[string]string, receipt, regression string) error {
			var want string
			must(t, e.db.QueryRow("SELECT seal FROM regression_attempts ORDER BY seq DESC LIMIT 1").Scan(&want))
			if regression != want || receipt == regression {
				t.Fatal("wrong terminal event")
			}
			return nil
		})
	}
	if e.EnqueuePlan(ctx, stale.ID, 0) == nil || check() == nil {
		t.Fatal("stale draft prematurely consumed")
	}
	if _, err = user(stale.ID); err != nil || check() == nil {
		t.Fatal("rejected draft silently discarded", err)
	}
	_, err = user(rejected.ID)
	must(t, err)
	must(t, check())
	if count(t, e, "SELECT count(*) FROM feature_plans WHERE accepted IS NULL") != 3 || count(t, e, "SELECT count(*) FROM jobs") != 1 {
		t.Fatal("abandonment rewrote evidence or queued work")
	}
	_, err = e.db.Exec("UPDATE selfhost_abandoned SET seal='damaged' WHERE id=?", stale.ID)
	must(t, err)
	if check() == nil {
		t.Fatal("damaged abandonment authorized upgrade")
	}
}

type stoppedPlanner struct{ *scripted }

func (stoppedPlanner) Call(ctx context.Context, _, _ []byte) ([]byte, []byte, error) {
	os.Stdout.Write([]byte("!"))
	<-ctx.Done()
	return nil, nil, ctx.Err()
}

// A second actual process owns the shared kernel lock. The test kills only
// this child after it confirms the real planner call has been journaled.
func TestStationPlannerDeath(t *testing.T) {
	const key = "TANDEM_M20_CHILD_PROJECT"
	if project := os.Getenv(key); project != "" {
		_, state, err := Locations(project)
		must(t, err)
		e, err := Open(project, state)
		must(t, err)
		e.agent = stoppedPlanner{&scripted{}}
		_, err = e.PlanFeatures(context.Background(), planningTaskText)
		t.Fatal("planner should have been interrupted", err)
	}
	e, _ := draftStation(t)
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	bin, err := os.Executable()
	must(t, err)
	child := exec.CommandContext(ctx, bin, "-test.run=^TestStationPlannerDeath$")
	child.Env = append(os.Environ(), key+"="+e.repo.Dir)
	child.Stderr = os.Stderr
	stdout, err := child.StdoutPipe()
	must(t, err)
	must(t, child.Start())
	defer func() {
		if child.ProcessState == nil {
			child.Process.Kill()
			child.Wait()
		}
	}()
	var ready [1]byte
	if _, err = io.ReadFull(stdout, ready[:]); err != nil || ready[0] != '!' {
		t.Fatal("planner failed to start", err)
	}
	var proof string
	detach := func() error {
		return WithStationDetach(ctx, e.repo.Dir, e.policy.Baseline, e.fingerprint, func(s string) error { proof = s; return nil })
	}
	// No age, including an implausibly old timestamp, can release this lock.
	_, err = e.db.Exec("UPDATE planning_attempts SET started=1 WHERE outcome='running'")
	must(t, err)
	if detach() == nil {
		t.Fatal("detached live planner")
	}
	must(t, child.Process.Kill())
	if child.Wait() == nil {
		t.Fatal("expected interruption")
	}
	must(t, detach())
	if len(proof) != 64 || count(t, e, "SELECT count(*) FROM planning_attempts WHERE outcome='running' AND ended IS NULL") != 1 {
		t.Fatal("missing or rewritten evidence")
	}
	if err = lockedStation(ctx, e.repo.Dir, e.policy.Baseline, e.fingerprint, false, func(*Engine, *regressionHistory, *sql.Tx) error { return nil }); err == nil {
		t.Fatal("orphaned planner enabled upgrade")
	}
}

func TestStationDeadWorkerMustResume(t *testing.T) {
	e, _ := draftStation(t)
	ctx := context.Background()
	must(t, e.Add(ctx, sample("One"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	must(t, e.startAttempt(ctx, s.Run, "plan", 1, false))
	if WithStationDetach(ctx, e.repo.Dir, e.policy.Baseline, e.fingerprint, func(string) error { return nil }) == nil {
		t.Fatal("discarded an active run")
	}
	f := stationScript{&scripted{}}
	e.agent, e.tests = f, f
	must(t, e.Work(ctx, true))
	must(t, e.Verify(ctx))
	x, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if *x.Run != s.Run || x.Confirmed != s.Confirmed || x.Attempts[0].Outcome != "interrupted" || x.FullAttempts != 1 || !strings.HasPrefix(strings.Join(f.calls, ","), "plan,code,full,") {
		t.Fatal(x)
	}
}
