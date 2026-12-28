package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tandem.local/runtime/internal/gocheck"
)

// These doubles check the engine's transitions. No subscription or model
// result is inferred from them. Git, SQLite and the worker process are real.
type scripted struct {
	pause    chan struct{}
	resume   chan struct{}
	mode     string
	rejected bool
	calls    []string
}

func (*scripted) Check(context.Context) error { return nil }

func (f *scripted) CompileProbe(context.Context, string) (string, error) {
	if f.mode == "forbid" {
		panic("unexpected compilation during evidence replay")
	}
	return gocheck.ProbeCompileCommand, nil
}

const exampleProbe = `package main
import "testing"
func TestTandemProbe(t *testing.T) {
 t.Run("A", func(t *testing.T){t.Log("private-witness")})
}`

func (f *scripted) Call(ctx context.Context, request, _ []byte) ([]byte, []byte, error) {
	var v struct {
		Role     string
		Contract Contract
	}
	if err := json.Unmarshal(request, &v); err != nil {
		return nil, nil, err
	}
	f.calls = append(f.calls, v.Role)
	if f.mode == "forbid" {
		panic("unexpected role restart")
	}
	if f.mode == "timeout" && !f.rejected {
		f.rejected = true
		return nil, nil, context.DeadlineExceeded
	}
	if f.mode == "badJSON" && !f.rejected {
		f.rejected = true
		return []byte("{"), nil, nil
	}
	var a obj
	switch v.Role {
	case "plan":
		if bytes.Contains(request, []byte("package main\\nfunc Version")) {
			return nil, nil, errors.New("planner saw code")
		}
		if f.pause != nil {
			close(f.pause)
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-f.resume:
			}
			f.pause = nil
		}
		a = obj{"probe": exampleProbe}
	case "code":
		if bytes.Contains(request, []byte("private-witness")) {
			return nil, nil, errors.New("plan leaked")
		}
		id := v.Contract.ID
		a = obj{"files": []obj{
			{"path": "app.go", "content": fmt.Sprintf("package main\nfunc Version()string{return %q}", id)},
			{"path": id + "_test.go", "content": fmt.Sprintf("package main\nimport \"testing\"\nfunc Test%s(t *testing.T){ if Version()==\"\" {t.Fatal()} }", id)},
		}}
	case "review", "reassess":
		if !bytes.Contains(request, []byte("private-witness")) || !bytes.Contains(request, []byte("actual full")) {
			return nil, nil, errors.New("missing proof")
		}
		verdict, extra := "PASS", ""
		switch f.mode {
		case "reject":
			verdict = "REJECT"
		case "insufficient":
			verdict = "INCONCLUSIVE"
		case "gap":
			if v.Role == "review" {
				verdict = "INCONCLUSIVE"
				extra = strings.Replace(exampleProbe, "private-witness", "new probe", 1)
			}
		}
		a = obj{"finding": finding{Kind: "none"}, "code": "PASS", "tests": "PASS", "rationale": "reviewed test", "criteria": []obj{{"id": "A", "decision": verdict, "evidence": "TestTandemProbe/A checked version"}}, "supplement": extra}
	default:
		return nil, nil, errors.New("unknown request")
	}
	return encode(a), []byte("trace-" + v.Role), nil
}
func (f *scripted) Run(_ context.Context, _ map[string]string, probe string) (string, error) {
	if f.mode == "forbid" {
		panic("unexpected test restart")
	}
	if probe == "" {
		f.calls = append(f.calls, "full")
		if f.mode == "fail" {
			return "FAIL", errors.New("confirmed failure")
		}
		return "actual full\nPASS\n", nil
	}
	f.calls = append(f.calls, "probe")
	if f.mode == "unobserved" {
		return "PASS\n", nil
	}
	return "=== RUN   TestTandemProbe/A\n    --- PASS: TestTandemProbe/A (0.00s)\nPASS\n", nil
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@localhost", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@localhost"}
	// git rev-parse emits the object ID on stdout. Apple's git shim can
	// emit unrelated xcrun cache diagnostics on stderr inside a sandbox.
	b, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("%v %s %s", err, b, exit.Stderr)
		}
		t.Fatalf("%v %s", err, b)
	}
	return strings.TrimSpace(string(b))
}
func fixture(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	repo := filepath.Join(root, "repo")
	must(t, os.Mkdir(repo, 0700))
	must(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.org/test\n\ngo 1.23\n"), 0600))
	must(t, os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\nfunc Version() string{return \"old\"}\n"), 0600))
	git(t, repo, "init", "-q")
	git(t, repo, "add", "go.mod", "app.go")
	git(t, repo, "commit", "-qm", "baseline")
	must(t, Init(repo, filepath.Join(root, "state"), "fixture", []string{"app.go", "One_test.go", "Two_test.go", "Three_test.go"}))
	return root
}
func attach(t *testing.T, root string, f *scripted) *Engine {
	t.Helper()
	e, err := Open(filepath.Join(root, "repo"), filepath.Join(root, "state"))
	must(t, err)
	t.Cleanup(func() { e.Close() })
	e.agent = f
	e.tests = f
	return e
}
func sample(id string, deps ...string) Contract {
	return Contract{ID: id, Goal: "version", Interface: "function", Constraints: "keep all tests", Criteria: []Criterion{{"A", "version changes"}}, Depends: deps}
}
func count(t *testing.T, e *Engine, query string) int {
	t.Helper()
	var n int
	must(t, e.db.QueryRow(query).Scan(&n))
	return n
}
func TestQueueWhileRunning(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	root := fixture(t)
	f := &scripted{pause: make(chan struct{}), resume: make(chan struct{})}
	e := attach(t, root, f)
	second := attach(t, root, &scripted{mode: "forbid"})
	must(t, e.Add(ctx, sample("One"), 0))
	if err := e.Add(ctx, sample("Two", "Missing"), 1); err == nil {
		t.Fatal("accepted missing dependency")
	}
	done := make(chan error, 1)
	go func() { done <- e.Work(ctx, true) }()
	select {
	case <-f.pause:
	case err := <-done:
		t.Fatalf("stopped before planning: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := second.Work(ctx, true); err == nil {
		t.Fatal("second worker acquired live project")
	}
	must(t, second.Add(ctx, sample("Two", "One"), 0))
	must(t, second.Add(ctx, sample("Three", "Two"), 100))
	must(t, second.Prioritize("Two", 2))
	if err := second.Prioritize("One", 2); err == nil {
		t.Fatal("changed active job")
	}
	before, err := second.Status()
	must(t, err)
	close(f.resume)
	must(t, <-done)
	must(t, e.Work(ctx, true))
	must(t, e.Work(ctx, true))
	must(t, e.Work(ctx, true))
	must(t, e.Verify(ctx))
	after, err := e.Status()
	must(t, err)
	if len(after) != 3 || len(f.calls) != 15 {
		t.Fatalf("%+v %v", after, f.calls)
	}
	for i, row := range after {
		if row.State != "delivered" || row.Confirmed != before[i].Confirmed || row.Delivered < row.Confirmed || row.Attempts != 6 {
			t.Fatal(row)
		}
		if i > 0 && git(t, e.repo.Dir, "rev-parse", row.Revision+"^") != after[i-1].Revision {
			t.Fatal("wrong dependency base")
		}
	}
	if before[0].Run != after[0].Run {
		t.Fatal("append invalidated active job")
	}
}
func TestProcessDeathAfterGit(t *testing.T) {
	ctx := context.Background()
	if root := os.Getenv("TANDEM_RECOVERY_TEST_ROOT"); root != "" {
		e := attach(t, root, &scripted{})
		e.afterPublish = func() { os.Exit(86) }
		t.Fatal(e.Work(ctx, true))
	}
	root := fixture(t)
	e := attach(t, root, &scripted{mode: "forbid"})
	must(t, e.Add(ctx, sample("One"), 0))
	head := git(t, e.repo.Dir, "rev-parse", "HEAD")
	command := exec.Command(os.Args[0], "-test.run=^TestProcessDeathAfterGit$")
	command.Env = append(os.Environ(), "TANDEM_RECOVERY_TEST_ROOT="+root)
	out, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 86 {
		t.Fatalf("child: %v %s", err, out)
	}
	ref := "refs/tandem/delivered"
	revision := git(t, e.repo.Dir, "rev-parse", ref)
	if count(t, e, "SELECT count(*) FROM receipts") != 0 || git(t, e.repo.Dir, "rev-parse", revision+"^") != head {
		t.Fatal("wrong interruption point")
	}
	// Tamper and restore one precondition at a time. No new work is authorized.
	for _, table := range []string{"results", "intents", "attempts"} {
		column := map[string]string{"results": "value", "intents": "body", "attempts": "events"}[table]
		var original []byte
		must(t, e.db.QueryRow("SELECT "+column+" FROM "+table+" WHERE rowid=1").Scan(&original))
		_, err = e.db.Exec("UPDATE "+table+" SET "+column+"=? WHERE rowid=1", []byte("tampered"))
		must(t, err)
		if e.Work(ctx, true) == nil || count(t, e, "SELECT count(*) FROM receipts") != 0 {
			t.Fatalf("trusted changed %s", table)
		}
		_, err = e.db.Exec("UPDATE "+table+" SET "+column+"=? WHERE rowid=1", original)
		must(t, err)
	}
	policy := filepath.Join(e.state, "config.yaml")
	original, err := os.ReadFile(policy)
	must(t, err)
	must(t, os.WriteFile(policy, append(original, '\n'), 0600))
	if e.Work(ctx, true) == nil {
		t.Fatal("accepted changed policy")
	}
	must(t, os.WriteFile(policy, original, 0600))
	git(t, e.repo.Dir, "update-ref", ref, head, revision)
	if e.Work(ctx, true) == nil || git(t, e.repo.Dir, "rev-parse", ref) != head {
		t.Fatal("overwrote divergence")
	}
	git(t, e.repo.Dir, "update-ref", ref, revision, head)
	must(t, e.Work(ctx, true))
	must(t, e.Work(ctx, true))
	must(t, e.Verify(ctx))
	if count(t, e, "SELECT count(*) FROM receipts") != 1 || count(t, e, "SELECT count(*) FROM attempts") != 6 || git(t, e.repo.Dir, "rev-list", "--count", head+".."+ref) != "1" || git(t, e.repo.Dir, "rev-parse", "HEAD") != head {
		t.Fatal("duplicate work or delivery")
	}
	_, err = e.db.Exec("UPDATE receipts SET seal='altered'")
	must(t, err)
	if e.Verify(ctx) == nil {
		t.Fatal("trusted edited receipt")
	}
}
func TestOutcomes(t *testing.T) {
	for _, mode := range []string{"gap", "badJSON", "timeout", "reject", "fail", "unobserved", "insufficient"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			f := &scripted{mode: mode}
			e := attach(t, fixture(t), f)
			must(t, e.Add(ctx, sample("One"), 0))
			err := e.Work(ctx, true)
			state, sErr := e.Status()
			must(t, sErr)
			switch mode {
			case "gap":
				must(t, err)
				if strings.Join(f.calls, ",") != "plan,code,full,probe,review,probe,reassess" || state[0].State != "delivered" {
					t.Fatalf("unexpected repeat %v", f.calls)
				}
			case "timeout", "badJSON":
				must(t, err)
				if state[0].Attempts != 7 || state[0].State != "delivered" || count(t, e, "SELECT count(*) FROM attempts WHERE outcome='failed'") != 1 {
					t.Fatal(state)
				}
			default:
				if err == nil || state[0].State != "blocked" || count(t, e, "SELECT count(*) FROM receipts") != 0 {
					t.Fatalf("accepted %s", mode)
				}
				tip, err := e.repo.Tip(ctx)
				must(t, err)
				if tip != "" {
					t.Fatal("unexpected published ref")
				}
			}
		})
	}
}
