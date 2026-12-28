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

	"tandem.local/runtime/internal/gocheck"
)

// Use the original blind fault injector with an actual absent input root.
// This run enters at preflight, with no coding or receipt path.
func TestCollectionBlindReplay(t *testing.T) {
	ctx := context.Background()
	f := &scripted{}
	e := attach(t, fixture(t), f)
	must(t, e.Add(ctx, sample("One"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	base, err := e.repo.Files(ctx, s.Base)
	must(t, err)
	missing := &missingCollector{checks: f, fallback: gocheck.Runner{Project: filepath.Join(e.state, "absent"), State: e.state}}
	e.tests = missing
	probe, err := checkedProbe(exampleProbe, s.Contract)
	must(t, err)
	var seal string
	for _, readOnly := range []bool{false, true} {
		r := run{e: e, s: s, prev: hash(encode(s)), readonly: readOnly}
		private, err := r.preflight(ctx, probe)
		must(t, err)
		a, err := r.assess(ctx, 0, base, base, private, nil, nil)
		must(t, err)
		if !a.collectionGap || a.decision.Verdict != "INCONCLUSIVE" || a.failed || missing.log == "" ||
			count(t, e, "SELECT count(*) FROM attempts WHERE step='private' AND outcome='failed'") != 2 ||
			count(t, e, "SELECT count(*) FROM results WHERE step='collection'") != 1 || len(f.calls) != 1 || f.calls[0] != "full" {
			t.Fatal("incorrect missing-evidence verdict", a, f.calls)
		}
		if readOnly && seal != r.prev {
			t.Fatal("result binding changed during replay")
		}
		seal = r.prev
		f.mode = "forbid"
	}
}

// Each unavailable call exercises the genuine HTTP input check. Other
// stages use controlled checks, and publication still uses real Git.
type collectionFixture struct {
	*scripted
	missing *missingCollector
	calls   int
	mode    string
	stop    context.CancelFunc
}

func (f *collectionFixture) Run(ctx context.Context, files map[string]string, probe string) (string, error) {
	if probe == "" {
		if f.mode == "failed_full" {
			return "actual full\n--- FAIL: TestRequired (0.01s)\nFAIL\n", gocheck.ErrTestFailure
		}
		return f.scripted.Run(ctx, files, probe)
	}
	f.calls++
	switch f.mode {
	case "temporary":
		if f.calls > 1 {
			return f.scripted.Run(ctx, files, probe)
		}
	case "interrupt":
		if f.calls == 2 {
			f.stop()
			return "", context.Canceled
		}
	case "plain_missing":
		return "", &os.PathError{Op: "stat", Path: "/private/unknown/go.mod", Err: os.ErrNotExist}
	case "permission":
		return "", os.ErrPermission
	case "compile":
		return "", gocheck.ErrProbeCompile
	case "timeout":
		return "", context.DeadlineExceeded
	case "mixed":
		if f.calls == 2 {
			return "", context.DeadlineExceeded
		}
	case "partial":
		_, err := f.missing.Run(ctx, files, probe)
		return "partial transcript", err
	}
	return f.missing.Run(ctx, files, probe)
}

func collectionEngine(t *testing.T, mode string) (*Engine, *collectionFixture) {
	t.Helper()
	f := &collectionFixture{scripted: &scripted{}, mode: mode}
	e := attach(t, fixture(t), f.scripted)
	f.missing = &missingCollector{checks: f.scripted, fallback: gocheck.Runner{Project: filepath.Join(e.state, "missing-test-input"), State: e.state}}
	e.tests = f
	must(t, e.Add(context.Background(), sample("One"), 0))
	return e, f
}

func TestCollectionUnavailableBlocksAndReplays(t *testing.T) {
	ctx := context.Background()
	e, f := collectionEngine(t, "absent")
	if e.Work(ctx, true) == nil || f.calls != 2 || strings.Join(f.scripted.calls, ",") != "plan,code,full" {
		t.Fatal("expected exactly two private failures and no reviewer")
	}
	s, err := e.Status()
	must(t, err)
	if s[0].State != "blocked" || s[0].Issue != collectionIssue || s[0].Step != "collection" || s[0].Attempts != 7 ||
		count(t, e, "SELECT count(*) FROM receipts") != 0 || count(t, e, "SELECT count(*) FROM intents") != 0 ||
		count(t, e, "SELECT count(*) FROM results WHERE step IN ('private','review')") != 0 {
		t.Fatal(s)
	}
	report, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if report.State != "blocked" || report.FullAttempts != 1 || report.Candidates != 1 || report.ModelAttempts != 2 || report.Verdict == nil ||
		report.Under300s != nil || report.CandidateTimings[0].Decision != "INCONCLUSIVE" || report.CandidateTimings[0].Retries != 1 ||
		report.Attempts[6].Decision != "INCONCLUSIVE" || bytes.Contains(encode(report), []byte("missing-test-input")) {
		t.Fatal(report)
	}
	f.scripted.mode = "forbid"
	q, err := ReadRecovery(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if q.Class != collectorMissing || q.Action != "" {
		t.Fatal(q)
	}
	if _, err := e.Recover(ctx, "One", retryStep); err == nil {
		t.Fatal("gave a third collector attempt")
	}
	if _, err := e.Recover(ctx, "One", replaceAgent); err == nil {
		t.Fatal("asked an agent to override absent evidence")
	}
	var original []byte
	must(t, e.db.QueryRow("SELECT value FROM results WHERE step='collection'").Scan(&original))
	_, err = e.db.Exec("UPDATE results SET value=? WHERE step='collection'", bytes.Replace(original, []byte("INCONCLUSIVE"), []byte("PASS"), 1))
	must(t, err)
	if _, err = e.Recovery(ctx, "One"); err == nil {
		t.Fatal("accepted modified decision")
	}
	if _, err = ReadTiming(ctx, e.repo.Dir, e.state, "One"); err != ErrTimeline {
		t.Fatal("reported modified decision", err)
	}
	_, err = e.db.Exec("UPDATE results SET value=? WHERE step='collection'", original)
	must(t, err)
	_, err = e.db.Exec("UPDATE attempts SET detail='changed' WHERE step='private' AND number=1")
	must(t, err)
	if _, err = e.Recovery(ctx, "One"); err == nil {
		t.Fatal("ignored changed failure evidence")
	}
}

func TestCollectionTransientRecovery(t *testing.T) {
	ctx := context.Background()
	e, f := collectionEngine(t, "temporary")
	must(t, e.Work(ctx, true))
	f.scripted.mode = "forbid"
	must(t, e.Verify(ctx))
	x, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if f.calls != 2 || strings.Join(f.scripted.calls, ",") != "plan,code,full,probe,review" || x.State != "delivered" ||
		x.Candidates != 1 || x.FullAttempts != 1 || x.CandidateTimings[0].Decision != "PASS" || x.Attempts[4].Outcome != "failed" ||
		x.Attempts[5].Outcome != "ok" || count(t, e, "SELECT count(*) FROM results WHERE step='collection'") != 0 {
		t.Fatal(x)
	}
	_, err = e.db.Exec("DELETE FROM attempts WHERE step='private' AND number=1")
	must(t, err)
	if e.Verify(ctx) == nil {
		t.Fatal("receipt accepted missing collector history")
	}
}

func TestCollectionInterruptionDoesNotRefreeze(t *testing.T) {
	ctx := context.Background()
	e, f := collectionEngine(t, "interrupt")
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	f.stop = cancel
	if err := e.Work(child, true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	before, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if before.State != "active" || before.Verdict != nil || f.calls != 2 {
		t.Fatal(before)
	}
	if e.Work(ctx, true) == nil {
		t.Fatal("missing evidence permitted delivery")
	}
	after, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if after.State != "blocked" || *before.Run != *after.Run || before.Confirmed != after.Confirmed || *before.Claimed != *after.Claimed ||
		*before.CandidateFrozen != *after.CandidateFrozen || after.FullAttempts != 1 || after.Candidates != 1 || after.Verdict == nil ||
		after.CandidateTimings[0].Decision != "INCONCLUSIVE" || f.calls != 3 ||
		count(t, e, "SELECT count(*) FROM attempts WHERE step='private' AND outcome='failed'") != 2 {
		t.Fatal(after)
	}
}

func TestCollectionOtherErrorsStayErrors(t *testing.T) {
	for _, mode := range []string{"plain_missing", "permission", "compile", "timeout", "mixed", "partial", "failed_full", "missing_module"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			e, f := collectionEngine(t, mode)
			if mode == "missing_module" {
				must(t, os.Mkdir(f.missing.fallback.Project, 0700))
			}
			if e.Work(ctx, true) == nil {
				t.Fatal("delivered without observations")
			}
			report, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
			must(t, err)
			want := 1
			if mode == "mixed" {
				want = 2
			}
			if f.calls != want || report.Verdict != nil || report.State != "blocked" ||
				count(t, e, "SELECT count(*) FROM results WHERE step='collection'") != 0 ||
				(mode == "failed_full" && !report.Attempts[3].TestFailed) {
				t.Fatal("misclassified failure", f.calls, report)
			}
			q, err := e.Recovery(ctx, "One")
			must(t, err)
			if (q.Action == retryStep) != (mode == "timeout" || mode == "mixed") {
				t.Fatal("lost M12 retry semantics", q)
			}
		})
	}
}

func TestCollectionTimingVersion(t *testing.T) {
	ctx := context.Background()
	e, _ := collectionEngine(t, "absent")
	_, err := e.claim(ctx)
	must(t, err)
	var raw []byte
	var s snapshot
	must(t, e.db.QueryRow("SELECT snapshot FROM jobs").Scan(&raw))
	must(t, json.Unmarshal(raw, &s))
	for _, v := range []int{2, -1, 0, 1} {
		s.ObligationVersion = v
		_, err = e.db.Exec("UPDATE jobs SET snapshot=?", encode(s))
		must(t, err)
		_, err = ReadTiming(ctx, e.repo.Dir, e.state, "One")
		if (v == 0 || v == 1) != (err == nil) {
			t.Fatal(v, err)
		}
	}
}

// Here the runner and Git see the very same temporary project, just as in
// Open. Move the checkout only after a successful Full result is journaled.
type movedCheckout struct {
	*scripted
	runner    gocheck.Runner
	onMissing func() error
	private   int
}

func (m *movedCheckout) Run(ctx context.Context, files map[string]string, probe string) (string, error) {
	if probe == "" {
		return m.scripted.Run(ctx, files, probe)
	}
	m.private++
	if m.private != 1 {
		return m.scripted.Run(ctx, files, probe)
	}
	root := m.runner.Project
	if err := os.Rename(root, root+".offline"); err != nil {
		return "", err
	}
	log, err := m.runner.Run(ctx, files, probe)
	if m.onMissing != nil {
		if restoreErr := m.onMissing(); restoreErr != nil {
			return "", restoreErr
		}
	}
	return log, err
}

func TestCollectionMovedCheckout(t *testing.T) {
	for _, mode := range []string{"offline", "restored", "dirty", "changed_receipt"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			script := &scripted{}
			e := attach(t, fixture(t), script)
			must(t, e.Add(ctx, sample("One"), 0))
			must(t, e.Work(ctx, true))
			must(t, e.Add(ctx, sample("Two", "One"), 0))
			script.calls = nil
			root := e.repo.Dir
			restore := func() error { return os.Rename(root+".offline", root) }
			m := &movedCheckout{scripted: script, runner: gocheck.Runner{Project: root, State: e.state}}
			e.tests = m
			switch mode {
			case "restored":
				m.onMissing = restore
			case "dirty":
				m.onMissing = func() error {
					if err := restore(); err != nil {
						return err
					}
					return os.WriteFile(filepath.Join(root, "app.go"), []byte("unexpected edit"), 0600)
				}
			case "changed_receipt":
				m.onMissing = func() error {
					_, err := e.db.Exec("UPDATE receipts SET seal='tampered'")
					return err
				}
			}
			workErr := e.Work(ctx, true)
			x, err := ReadTiming(ctx, root, e.state, "Two")
			must(t, err)
			if x.Candidates != 1 || x.FullAttempts != 1 || len(x.Attempts) < 6 || x.Attempts[4].Step != "private" || !x.Attempts[4].collectorMissing || x.Attempts[5].Step != "private" {
				t.Fatal(workErr, x)
			}
			if mode == "restored" {
				must(t, workErr)
				if m.private != 2 || x.State != "delivered" || x.CandidateTimings[0].Decision != "PASS" || strings.Join(script.calls, ",") != "plan,code,full,probe,review" {
					t.Fatal(x, script.calls)
				}
				must(t, e.Verify(ctx))
				return
			}
			if workErr == nil || m.private != 1 || x.State != "blocked" || strings.Join(script.calls, ",") != "plan,code,full" || count(t, e, "SELECT count(*) FROM intents") != 1 || count(t, e, "SELECT count(*) FROM receipts") != 1 {
				t.Fatal(workErr, x, script.calls)
			}
			if mode != "offline" {
				if x.Verdict != nil || x.Attempts[5].collectorMissing || count(t, e, "SELECT count(*) FROM results WHERE step='collection'") != 0 {
					t.Fatal("lost integrity failure", x)
				}
				return
			}
			if !x.Attempts[5].collectorMissing || x.CandidateTimings[0].Decision != "INCONCLUSIVE" || len(x.Attempts) != 7 || x.Attempts[6].Step != "collection" {
				t.Fatal("missing sealed absence decision", x)
			}
			must(t, restore())
			script.mode = "forbid"
			q, err := e.Recovery(ctx, "Two")
			must(t, err)
			if q.Class != collectorMissing || q.Action != "" {
				t.Fatal(q)
			}
		})
	}
}
