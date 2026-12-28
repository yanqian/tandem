package core

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/mattn/go-sqlite3"
	"tandem.local/runtime/internal/gitstore"
)

// Exercise the producer identity, Git object checks, real receipts and exact
// regression gate. This fixture has no subscription or nested sandbox.
type stationScript struct{ *scripted }

func (f stationScript) Call(ctx context.Context, request, schema []byte) ([]byte, []byte, error) {
	raw, events, err := f.scripted.Call(ctx, request, schema)
	return bytes.ReplaceAll(raw, []byte(`"path":"`), []byte(`"path":"runtime/cmd/tandem/`)), events, err
}

func TestStationRelease(t *testing.T) {
	ctx := context.Background()
	root := fixture(t)
	t.Setenv("HOME", root)
	project, state, err := Locations(filepath.Join(root, "repo"))
	must(t, err)
	repo := gitstore.Repo{Dir: project, Workspace: true}
	base, err := repo.Head(ctx)
	must(t, err)
	const pkg = "runtime/cmd/tandem"
	must(t, InitProject(project, state, "fixture", []string{pkg + "/app.go", pkg + "/One_test.go"}, pkg, "check", base, true))
	e, err := Open(project, state)
	must(t, err)
	defer e.Close()
	f := stationScript{&scripted{}}
	e.agent, e.tests = f, f
	producer, err := os.Executable()
	must(t, err)
	revision := regressionDeliver(t, e, sample("One"))
	calls := 0
	check := func(version, commit string) error {
		return WithSelfHostEvidence(ctx, project, base, e.fingerprint, version, commit, func(files map[string]string, receipt, regression string) error {
			calls++
			var terminal, delivered string
			must(t, e.db.QueryRow("SELECT seal FROM regression_attempts ORDER BY seq DESC LIMIT 1").Scan(&terminal))
			must(t, e.db.QueryRow("SELECT seal FROM receipts WHERE revision=?", revision).Scan(&delivered))
			if !strings.Contains(files[pkg+"/app.go"], "One") || len(receipt) != 64 || len(regression) != 64 || regression != terminal || receipt != delivered {
				t.Fatal("wrong build input")
			}
			lock, err := e.lock()
			if err == nil {
				lock.Close()
				t.Fatal("worker admitted during selection")
			}
			// Concurrent queue admission must not slip in between release
			// evidence replay and publication of the selector.
			u := url.URL{Scheme: "file", Path: filepath.Join(state, "state.db")}
			writer, err := sql.Open("sqlite3", u.String()+"?mode=rw&_busy_timeout=0")
			must(t, err)
			defer writer.Close()
			_, err = writer.Exec("UPDATE jobs SET priority=priority")
			var code sqlite3.Error
			if !errors.As(err, &code) || code.Code != sqlite3.ErrBusy {
				t.Fatalf("unexpected concurrent writer outcome: %v", err)
			}
			return nil
		})
	}
	if check(producer, revision) == nil {
		t.Fatal("candidate Full authorized an upgrade")
	}
	must(t, e.RegressionWorker(ctx, true))
	f.mode = "forbid"
	must(t, check(producer, revision))
	if check(filepath.Join(project, "app.go"), revision) == nil || check(producer, base) == nil {
		t.Fatal("wrong binary or commit")
	}
	guard, err := e.lock()
	must(t, err)
	retire := func() error {
		return WithStationDetach(ctx, project, base, e.fingerprint, func(string) error { return nil })
	}
	if check(producer, revision) == nil || retire() == nil {
		t.Fatal("worker already active")
	}
	must(t, releaseWorkerLock(guard))
	background, err := os.Open(filepath.Join(project, ".git", "objects"))
	must(t, err)
	must(t, lockRegressionWorker(background))
	if check(producer, revision) == nil || retire() == nil {
		t.Fatal("background worker active")
	}
	must(t, releaseWorkerLock(background))
	apply := func(q string) { _, err := e.db.Exec(q); must(t, err) }
	apply("INSERT INTO feature_plans(id,body) VALUES('pending','{}')")
	if check(producer, revision) == nil {
		t.Fatal("pending feature draft")
	}
	must(t, retire())
	if count(t, e, "SELECT count(*) FROM feature_plans WHERE accepted IS NULL") != 1 {
		t.Fatal("retirement changed draft")
	}
	apply("DELETE FROM feature_plans WHERE id='pending'")
	apply("INSERT INTO planning_attempts(step,started,input,outcome) VALUES('plan',1,'fixture','running')")
	if check(producer, revision) == nil || retire() == nil {
		t.Fatal("planner executing")
	}
	apply("DELETE FROM planning_attempts WHERE input='fixture'")
	must(t, e.Add(ctx, sample("Two"), 0))
	if check(producer, revision) == nil {
		t.Fatal("queued job")
	}
	apply("UPDATE jobs SET run='reserved',snapshot='{}' WHERE id='Two'")
	if check(producer, revision) == nil {
		t.Fatal("reserved early plan")
	}
	for _, state := range []string{"active", "blocked"} {
		apply("UPDATE jobs SET state='" + state + "' WHERE id='Two'")
		if check(producer, revision) == nil || (retire() == nil) != (state == "blocked") {
			t.Fatal(state)
		}
	}
	if calls != 1 {
		t.Fatal("unverified snapshot reached build callback")
	}
}

func TestStationLockEndsWithWorker(t *testing.T) {
	dir := t.TempDir()
	owner, err := os.Open(dir)
	must(t, err)
	must(t, lockRegressionWorker(owner))
	// Model a concurrent child that has forked but has not yet exec'd.
	duplicate, err := syscall.Dup(int(owner.Fd()))
	must(t, err)
	syscall.CloseOnExec(duplicate)
	defer syscall.Close(duplicate)
	next, err := os.Open(dir)
	must(t, err)
	defer next.Close()
	if lockRegressionWorker(next) == nil {
		t.Fatal("second worker admitted before release")
	}
	must(t, releaseWorkerLock(owner))
	must(t, lockRegressionWorker(next))
}
