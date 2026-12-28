package core

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tandem.local/runtime/internal/gocheck"
)

// Exercise the real scheduler, receipt replay, Git and SQLite. Doubles replace
// subscription traffic and allow failures at precise points in a suite.
type regressionDouble struct {
	*scripted
	probes        []string
	files         []string
	at            int
	fail          error
	log           string
	ready, resume chan struct{}
}

func (d *regressionDouble) Run(ctx context.Context, files map[string]string, probe string) (string, error) {
	d.probes = append(d.probes, probe)
	d.files = append(d.files, files["app.go"])
	if len(d.probes) == d.at {
		if d.ready != nil {
			close(d.ready)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-d.resume:
			}
		}
		return d.log, d.fail
	}
	return d.scripted.Run(ctx, files, probe)
}

func regressionView(t *testing.T, e *Engine) *RegressionReport {
	t.Helper()
	v, err := e.RegressionStatus(context.Background())
	must(t, err)
	for _, secret := range []string{"private-witness", "TestTandemProbe", "private-check", "hidden-gap", "trace-", "actual full", "secret-observation"} {
		if bytes.Contains(encode(v), []byte(secret)) {
			t.Fatal("disclosed private evidence")
		}
	}
	return v
}
func regressionDeliver(t *testing.T, e *Engine, c Contract) string {
	t.Helper()
	ctx := context.Background()
	must(t, e.Add(ctx, c, 0))
	must(t, e.Work(ctx, true))
	var rev string
	must(t, e.db.QueryRow("SELECT revision FROM receipts JOIN jobs USING(run) WHERE id=?", c.ID).Scan(&rev))
	return rev
}

func TestRegressionIdleWithoutGo(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{})
	path := os.Getenv("PATH")
	// The CLI may be tested in a restricted environment that contains no Go.
	t.Setenv("PATH", t.TempDir())
	must(t, e.RegressionWorker(ctx, true))
	t.Setenv("PATH", path)
	rev := regressionDeliver(t, e, sample("One"))
	t.Setenv("PATH", t.TempDir())
	if err := e.RegressionWorker(ctx, true); !errors.Is(err, exec.ErrNotFound) {
		t.Fatal("missing toolchain when work is due", err)
	}
	t.Setenv("PATH", path)
	if e.ReleaseCheck(ctx, rev) == nil || count(t, e, "SELECT count(*) FROM regression_attempts") != 0 {
		t.Fatal("missing toolchain produced evidence")
	}
	must(t, e.RegressionWorker(ctx, true))
	must(t, e.ReleaseCheck(ctx, rev))
}

func TestRegressionExactReleaseAndTamper(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, f := flow(t, fixture(t), 0)
	f.gap = true
	one := regressionDeliver(t, e, sample("One"))
	f.refuse = true
	d := &regressionDouble{scripted: &scripted{}}
	e.tests = d
	if e.ReleaseCheck(ctx, one) == nil {
		t.Fatal("candidate Full authorized release")
	}
	must(t, e.RegressionWorker(ctx, true))
	must(t, e.ReleaseCheck(ctx, one))
	must(t, e.RegressionWorker(ctx, true))
	if len(d.probes) != 3 || d.probes[0] != "" || !strings.Contains(d.probes[1], "private-witness") || !strings.Contains(d.probes[2], "hidden-gap") {
		t.Fatal("missing final probe or supplement, or replayed a completed regression")
	}
	for _, body := range d.files {
		if !strings.Contains(body, "version-1") {
			t.Fatal("regressed a rejected candidate")
		}
	}
	for _, alias := range []string{"HEAD", "refs/tandem/delivered", one[:8], ""} {
		if e.ReleaseCheck(ctx, alias) == nil {
			t.Fatal("release accepted alias", alias)
		}
	}
	if v := regressionView(t, e); v.Commits[0].Checks != 3 || v.Commits[0].State != "passed" {
		t.Fatal(v)
	}
	binary := e.runtimeID
	e.runtimeID = "changed"
	if e.ReleaseCheck(ctx, one) == nil || regressionView(t, e).Commits[0].State != "stale" {
		t.Fatal("old runtime authorized release")
	}
	e.runtimeID = binary
	var terminal []byte
	must(t, e.db.QueryRow("SELECT body FROM regression_attempts WHERE seq=2").Scan(&terminal))
	_, err := e.db.Exec("UPDATE regression_attempts SET body=? WHERE seq=2", bytes.ReplaceAll(terminal, []byte("actual full"), []byte("invented")))
	must(t, err)
	if _, err = e.RegressionStatus(ctx); err == nil || e.ReleaseCheck(ctx, one) == nil || e.RegressionWorker(ctx, true) == nil {
		t.Fatal("changed proof trusted or silently rerun")
	}
	_, err = e.db.Exec("UPDATE regression_attempts SET body=? WHERE seq=2", terminal)
	must(t, err)
	must(t, e.ReleaseCheck(ctx, one))
	_, err = e.db.Exec("DELETE FROM regression_attempts WHERE seq=2")
	must(t, err)
	if e.ReleaseCheck(ctx, one) == nil || e.RegressionWorker(ctx, true) == nil {
		t.Fatal("lost journal tail")
	}
}

func TestRegressionApprovedRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, f := correctionFixture(t, "ok")
	must(t, e.Work(ctx, true))
	f.refuse = true
	d := &regressionDouble{scripted: &scripted{}}
	e.tests = d
	must(t, e.RegressionWorker(ctx, true))
	if len(d.probes) != 2 || !strings.Contains(d.probes[1], revisedAssertion) || strings.Contains(d.probes[1], originalAssertion) {
		t.Fatal("superseded assertion replayed")
	}
}

func TestRegressionImpactAndExplicitRepair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := fixture(t)
	path := filepath.Join(root, "state", "config.yaml")
	raw, err := os.ReadFile(path)
	must(t, err)
	must(t, os.WriteFile(path, bytes.Replace(raw, []byte("Three_test.go"), []byte("Three_test.go\n    - Fix_test.go"), 1), 0600))
	e := attach(t, root, &scripted{})
	one := regressionDeliver(t, e, sample("One"))
	two := regressionDeliver(t, e, sample("Two", "One"))
	three := regressionDeliver(t, e, sample("Three"))
	must(t, e.Add(ctx, sample("Next", "Two"), 50))
	worker := attach(t, root, &scripted{mode: "forbid"})
	d := &regressionDouble{scripted: &scripted{}, at: 7, fail: gocheck.ErrTestFailure,
		log: "=== RUN   TestTandemProbe/A\nprivate-check\n--- FAIL: TestTandemProbe/A (0.01s)\nFAIL\n"}
	worker.tests = d
	must(t, worker.RegressionWorker(ctx, true))
	must(t, worker.RegressionWorker(ctx, true))
	if worker.RegressionWorker(ctx, true) == nil {
		t.Fatal("missing private failure")
	}
	v := regressionView(t, worker)
	if !slices.Equal(v.Affected, []string{"One", "Two", "Three"}) || !slices.Equal(v.Commits[2].Failed, []string{"One"}) || v.Commits[2].FullFailed {
		t.Fatal(v)
	}
	if len(d.probes) != 9 || !strings.Contains(d.files[0], "One") || !strings.Contains(d.files[3], "Two") || !strings.Contains(d.files[6], "Three") {
		t.Fatal("wrong exact commit or suite count")
	}
	must(t, worker.ReleaseCheck(ctx, one))
	must(t, worker.ReleaseCheck(ctx, two))
	if worker.ReleaseCheck(ctx, three) == nil {
		t.Fatal("released failed commit")
	}
	q, err := ReadQueue(ctx, e.repo.Dir, e.state)
	must(t, err)
	if len(q.Ready) != 0 || q.Waiting != 1 || !slices.Equal(q.Jobs[3].WaitingOn, []string{"Two"}) {
		t.Fatal(q)
	}
	fix := regressionDeliver(t, e, sample("Fix"))
	must(t, worker.RegressionWorker(ctx, true))
	if worker.ReleaseCheck(ctx, fix) == nil || worker.ResolveRegression(ctx, three, two) == nil || worker.ResolveRegression(ctx, two, fix) == nil {
		t.Fatal("silent or invalid resolution")
	}
	must(t, worker.ResolveRegression(ctx, three, fix))
	must(t, worker.ReleaseCheck(ctx, fix))
	if worker.ReleaseCheck(ctx, three) == nil {
		t.Fatal("resolution retroactively released a bad commit")
	}
	v = regressionView(t, worker)
	if len(v.Affected) != 0 || v.Commits[2].State != "failed" || v.Commits[2].FixedBy != fix {
		t.Fatal(v)
	}
	q, err = ReadQueue(ctx, e.repo.Dir, e.state)
	must(t, err)
	if !slices.Equal(q.Ready, []string{"Next"}) {
		t.Fatal(q)
	}
}

func TestRegressionInterruptedAndInconclusive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := fixture(t)
	e := attach(t, root, &scripted{})
	rev := regressionDeliver(t, e, sample("One"))
	_, _, err := e.startRegression(ctx)
	must(t, err)
	must(t, e.Close()) // restart with an open journal, no terminal event
	restarted := attach(t, root, &scripted{mode: "forbid"})
	if regressionView(t, restarted).Commits[0].State != "running" {
		t.Fatal("lost open execution")
	}
	d := &regressionDouble{scripted: &scripted{}, at: 1, fail: errors.New("secret-observation"), log: "private-check\nFAIL\n"}
	restarted.tests = d
	if restarted.RegressionWorker(ctx, true) == nil {
		t.Fatal("runner failure passed")
	}
	v := regressionView(t, restarted)
	if len(v.Affected) > 0 || v.Commits[0].Attempts != 2 || v.Commits[0].State != "inconclusive" || restarted.ReleaseCheck(ctx, rev) == nil {
		t.Fatal(v)
	}
	d.at, d.fail, d.log = 4, gocheck.ErrTestFailure, "truncated\nFAIL\n"
	if restarted.RegressionWorker(ctx, true) == nil || regressionView(t, restarted).Commits[0].State != "inconclusive" {
		t.Fatal("incomplete private evidence blamed on implementation")
	}
	must(t, restarted.RegressionWorker(ctx, true))
	must(t, restarted.ReleaseCheck(ctx, rev))
	if count(t, restarted, "SELECT count(*) FROM regression_attempts") != 8 {
		t.Fatal("lost failed attempt or reran delivery")
	}
}

func TestRegressionConcurrencyAndInFlightDependency(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	root := fixture(t)
	e := attach(t, root, &scripted{})
	one := regressionDeliver(t, e, sample("One"))
	worker := attach(t, root, &scripted{mode: "forbid"})
	d := &regressionDouble{scripted: &scripted{}, ready: make(chan struct{}), resume: make(chan struct{}), at: 1, log: "assertion\nFAIL\n", fail: gocheck.ErrTestFailure}
	worker.tests = d
	done := make(chan error, 1)
	go func() { done <- worker.RegressionWorker(ctx, true) }()
	select {
	case <-d.ready:
	case err := <-done:
		t.Fatal("unexpected early termination", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if e.RegressionWorker(ctx, true) == nil {
		t.Fatal("two regression workers")
	}
	two := regressionDeliver(t, e, sample("Two"))
	f := &scripted{pause: make(chan struct{}), resume: make(chan struct{})}
	e.agent, e.tests = f, f
	must(t, e.Add(ctx, sample("Three", "One"), 1))
	development := make(chan error, 1)
	go func() { development <- e.Work(ctx, true) }()
	select {
	case <-f.pause:
	case err := <-development:
		t.Fatal("unexpected early termination", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(d.resume)
	if <-done == nil {
		t.Fatal("failed Full passed")
	}
	close(f.resume)
	if <-development == nil {
		t.Fatal("dependency failure did not block in-flight publication")
	}
	tip, err := e.repo.Tip(ctx)
	must(t, err)
	v := regressionView(t, e)
	if tip != two || v.Commits[0].Revision != one || !v.Commits[0].FullFailed || !slices.Equal(v.Affected, []string{"One"}) || count(t, e, "SELECT count(*) FROM receipts") != 2 ||
		count(t, e, "SELECT count(*) FROM jobs WHERE id='Three' AND state='blocked'") != 1 {
		t.Fatal(tip, v)
	}
	must(t, e.Verify(ctx))
}

func TestRegressionLegacyReadOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{})
	rev := regressionDeliver(t, e, sample("One"))
	// Reproduce a pre-M13 schema in this disposable journal.
	_, err := e.db.Exec("DROP TABLE regression_attempts; DROP TABLE regression_head")
	must(t, err)
	v, err := ReadRegressionStatus(ctx, e.repo.Dir, e.state)
	must(t, err)
	q, err := ReadQueue(ctx, e.repo.Dir, e.state)
	must(t, err)
	if q.Delivered != 1 || len(v.Commits) != 1 || v.Commits[0].Revision != rev || v.Commits[0].State != "pending" ||
		count(t, e, "SELECT count(*) FROM sqlite_master WHERE name LIKE 'regression_%'") != 0 {
		t.Fatal("legacy read changed schema or granted release", v)
	}
}

// A failed Full is observed and journalled first. Kill the process from the
// *next* independently scheduled check, before any terminal event exists.
type regressionCrash struct{ *scripted }

func (regressionCrash) Run(_ context.Context, _ map[string]string, probe string) (string, error) {
	if probe != "" {
		os.Exit(87)
	}
	return "private-check\nFAIL\n", gocheck.ErrTestFailure
}

func TestRegressionFailureSurvivesDeath(t *testing.T) {
	ctx := context.Background()
	if root := os.Getenv("TANDEM_REGRESSION_DEATH_FIXTURE"); root != "" {
		e := attach(t, root, &scripted{mode: "forbid"})
		e.tests = regressionCrash{&scripted{}}
		t.Fatal(e.RegressionWorker(ctx, true))
	}
	t.Parallel()
	root := fixture(t)
	e := attach(t, root, &scripted{})
	rev := regressionDeliver(t, e, sample("One"))
	cmd := exec.Command(os.Args[0], "-test.run=^TestRegressionFailureSurvivesDeath$")
	cmd.Env = append(os.Environ(), "TANDEM_REGRESSION_DEATH_FIXTURE="+root)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 87 {
		t.Fatalf("child: %v %s", err, out)
	}
	if v := regressionView(t, e); v.Commits[0].Ended != 0 || !slices.Equal(v.Affected, []string{"One"}) {
		t.Fatal("failure missing before restart", v)
	}
	restarted := attach(t, root, &scripted{mode: "forbid"})
	must(t, restarted.RegressionWorker(ctx, true))
	v := regressionView(t, restarted)
	if v.Commits[0].State != "failed" || v.Commits[0].Ended == 0 || v.Commits[0].Attempts != 1 || restarted.ReleaseCheck(ctx, rev) == nil {
		t.Fatal("restart erased or replayed failure", v)
	}
}
