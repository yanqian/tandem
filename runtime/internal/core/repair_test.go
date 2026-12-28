package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"tandem.local/runtime/internal/gocheck"
)

// Test-only actors. The planner, checks and reviewer all carry different
// canaries. No coding turn, including a retry, is allowed to observe them.
type repairFlow struct {
	*scripted
	t                                                                *testing.T
	rejectThrough                                                    int
	badJSON, gap, onlyTests, falseApproval, stale, refuse, badSource bool
	stop                                                             context.CancelFunc
	requests                                                         []string
	probes                                                           []string
}

func flow(t *testing.T, root string, reject int) (*Engine, *repairFlow) {
	f := &repairFlow{scripted: &scripted{}, t: t, rejectThrough: reject}
	e := attach(t, root, f.scripted)
	e.tests = f
	e.agent = f
	return e, f
}

func (f *repairFlow) Call(ctx context.Context, request, spec []byte) ([]byte, []byte, error) {
	t := f.t
	var req struct {
		Role      string
		Contract  Contract
		Materials struct {
			Candidate       map[string]string
			CodingHistory   []codingTurn `json:"coding_history"`
			Counterexamples []counterexample
		}
	}
	must(t, json.Unmarshal(request, &req))
	step := req.Role
	f.requests = append(f.requests, step)
	if f.refuse {
		t.Fatalf("model replayed: %s", step)
	}
	if req.Contract.ID != "One" || step == "code" || step == "plan" {
		return f.scripted.Call(ctx, request, spec)
	}
	m := req.Materials
	kind, _, _ := strings.Cut(step, ".")
	round := 0
	if kind != step {
		if _, err := fmt.Sscanf(step, kind+".%d", &round); err != nil {
			t.Fatal(err)
		}
	}
	if kind == "repair" {
		for _, secret := range []string{"private-witness", "actual full", "hidden-review", "TestTandemProbe", "hidden-gap", "trace-", "independent_result", "private-check"} {
			if bytes.Contains(request, []byte(secret)) {
				t.Fatalf("disclosed %q", secret)
			}
		}
		if len(m.Counterexamples) != round || len(m.Candidate) == 0 || m.Counterexamples[round-1].Expected != "version changes" {
			t.Fatal("missing feedback")
		}
		if round < 3 {
			if len(m.CodingHistory) != round || len(m.CodingHistory[0].Answer.Files) != 2 || !bytes.Contains(request, []byte("original_instructions")) {
				t.Fatal("lost original coding context")
			}
			if round == 2 && (m.CodingHistory[1].Feedback == nil || len(m.CodingHistory[1].Answer.Files) != 1) {
				t.Fatal("lost previous repair")
			}
		} else if round != 3 || m.CodingHistory != nil || bytes.Contains(request, []byte("original_instructions")) || bytes.Contains(request, []byte("version-1")) {
			t.Fatal("last attempt must start clean")
		}
		if f.stop != nil {
			f.stop()
			f.stop = nil
			return nil, nil, context.Canceled
		}
		if f.badJSON {
			f.badJSON = false
			return []byte("{"), nil, nil
		}
		file := change{"app.go", fmt.Sprintf("package main\nfunc Version()string{return \"version-%d\"}", round)}
		if f.onlyTests {
			file = change{"One_test.go", strings.Replace(m.Candidate["One_test.go"], `Version() == ""`, `Version() != "One"`, 1)}
		}
		if f.stale {
			file.Content = m.Candidate[file.Path]
		}
		return encode(proposal{[]change{file}}), []byte("trace-repair"), nil
	}
	if kind != "review" && kind != "reassess" {
		t.Fatalf("unexpected step %s", step)
	}
	if round > 0 && (!bytes.Contains(request, []byte("prior_rejections")) || f.gap && !bytes.Contains(request, []byte("regressions"))) {
		t.Fatal("missing previous issues or observations")
	}
	verdict, tests, code, extra, criterion := "PASS", "PASS", "PASS", "", "PASS"
	issue := finding{Kind: "none"}
	switch {
	case f.gap && kind == "review" && round == 0:
		verdict, criterion = "INCONCLUSIVE", "INCONCLUSIVE"
		extra = strings.Replace(exampleProbe, "private-witness", "hidden-gap", 1)
	case round <= f.rejectThrough:
		verdict = "REJECT"
		if f.onlyTests {
			tests = "REJECT"
			issue = finding{Kind: "weak_assertion", Criterion: "A", File: "One_test.go", Source: `if Version() == "" {`}
		} else {
			code, criterion = "REJECT", "REJECT"
			issue = finding{Kind: "wrong_value", Criterion: "A", File: "app.go", Source: strings.TrimSpace(strings.Split(strings.TrimSpace(m.Candidate["app.go"]), "\n")[2])}
		}
		if f.badSource {
			issue.Source = "hidden-review"
		}
	}
	j := obj{"verdict": verdict, "tests": tests, "code": code, "finding": issue, "supplement": extra, "rationale": "hidden-review", "criteria": []obj{{"id": "A", "decision": criterion, "evidence": "TestTandemProbe/A hidden-review"}}}
	return encode(j), []byte("trace-review"), nil
}

func (f *repairFlow) Run(ctx context.Context, files map[string]string, probe string) (string, error) {
	if f.refuse {
		f.t.Fatal("check replayed")
	}
	stage := "full"
	if probe != "" {
		stage = "private"
	}
	if strings.Contains(probe, "hidden-gap") {
		stage = "extra"
	}
	f.probes = append(f.probes, stage)
	if stage == "extra" && len(f.probes) == 3 || f.falseApproval && stage == "private" {
		return "=== RUN   TestTandemProbe/A\nprivate-check\n--- FAIL: TestTandemProbe/A (0.01s)\nFAIL\n", gocheck.ErrTestFailure
	}
	return f.scripted.Run(ctx, files, probe)
}

func TestRepairWithSupplementAndRetry(t *testing.T) {
	ctx := context.Background()
	e, f := flow(t, fixture(t), 0)
	f.gap, f.badJSON = true, true
	must(t, e.Add(ctx, sample("One"), 0))
	must(t, e.Work(ctx, true))
	must(t, e.Verify(ctx))
	if strings.Join(f.requests, ",") != "plan,code,review,reassess,repair.1,repair.1,review.1" || strings.Join(f.probes, ",") != "full,private,extra,full,private,extra" {
		t.Fatal(f.requests, f.probes)
	}
	report, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if report.Candidates != 2 || report.FullAttempts != 2 || report.Supplements != 1 || report.Rechecks != 1 ||
		report.CandidateTimings[0].Decision != "REJECT" || report.CandidateTimings[1].Decision != "PASS" || report.CandidateTimings[1].Retries != 1 || !report.Attempts[5].TestFailed {
		t.Fatalf("%+v", report)
	}
	if bytes.Contains(encode(report), []byte("hidden-")) || bytes.Contains(encode(report), []byte("private-check")) {
		t.Fatal("timing leaked raw evidence")
	}
	if !strings.Contains(git(t, e.repo.Dir, "show", "refs/tandem/delivered:app.go"), "version-1") {
		t.Fatal("stale candidate")
	}
	f.refuse = true
	_, err = e.db.Exec("UPDATE results SET value=? WHERE step='reassess'", []byte("changed rejection"))
	must(t, err)
	if e.Verify(ctx) == nil {
		t.Fatal("approved after historical rejection changed")
	}
}

func TestRepairBudget(t *testing.T) {
	for _, through := range []int{2, 3} {
		t.Run(fmt.Sprint(through), func(t *testing.T) {
			ctx := context.Background()
			e, f := flow(t, fixture(t), through)
			must(t, e.Add(ctx, sample("One"), 0))
			must(t, e.Add(ctx, sample("Two"), 0))
			err := e.Work(ctx, true)
			status, sErr := e.Status()
			must(t, sErr)
			if len(f.requests) != 9 || len(f.probes) != 8 || f.requests[7] != "repair.3" || f.requests[8] != "review.3" || status[0].Attempts != 17 {
				t.Fatal(status, f.requests, f.probes)
			}
			if through == 2 {
				must(t, err)
				if status[0].State != "delivered" || !strings.Contains(git(t, e.repo.Dir, "show", "refs/tandem/delivered:app.go"), "version-3") {
					t.Fatal(status)
				}
			} else {
				if err == nil || status[0].State != "blocked" || !strings.Contains(status[0].Issue, "three repairs") || count(t, e, "SELECT count(*) FROM receipts") != 0 {
					t.Fatal(status)
				}
				must(t, e.Work(ctx, true))
				next, err := e.Status()
				must(t, err)
				if next[0].State != "blocked" || next[1].State != "delivered" {
					t.Fatal(next)
				}
			}
			must(t, e.Verify(ctx))
		})
	}
}

func TestResumeRepair(t *testing.T) {
	ctx := context.Background()
	root := fixture(t)
	e, f := flow(t, root, 0)
	must(t, e.Add(ctx, sample("One"), 0))
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	f.stop = cancel
	if err := e.Work(child, true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	before, err := e.Status()
	must(t, err)
	must(t, e.Close())
	fresh, newActor := flow(t, root, 0)
	must(t, fresh.Work(ctx, true))
	after, err := fresh.Status()
	must(t, err)
	if before[0].Run != after[0].Run || before[0].Confirmed != after[0].Confirmed ||
		strings.Join(newActor.requests, ",") != "repair.1,review.1" || strings.Join(newActor.probes, ",") != "full,private" ||
		count(t, fresh, "SELECT count(*) FROM attempts WHERE outcome='interrupted' AND step='repair.1'") != 1 {
		t.Fatal(before, after, newActor.requests)
	}
	must(t, fresh.Verify(ctx))
}

func TestRepairFailClosed(t *testing.T) {
	for _, mode := range []string{"stale", "falseApproval", "badSource", "testOnly"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			e, f := flow(t, fixture(t), 0)
			switch mode {
			case "stale":
				f.stale = true
			case "falseApproval":
				f.falseApproval = true
				f.rejectThrough = -1
			case "badSource":
				f.badSource = true
			case "testOnly":
				f.onlyTests = true
			}
			must(t, e.Add(ctx, sample("One"), 0))
			err := e.Work(ctx, true)
			status, readErr := e.Status()
			must(t, readErr)
			if mode == "testOnly" {
				must(t, err)
				must(t, e.Verify(ctx))
				if !strings.Contains(git(t, e.repo.Dir, "show", "refs/tandem/delivered:One_test.go"), `!= "One"`) {
					t.Fatal("did not strengthen test")
				}
				return
			}
			if err == nil || status[0].State != "blocked" || count(t, e, "SELECT count(*) FROM receipts") != 0 || len(f.probes) != 2 {
				t.Fatal(status, f.probes)
			}
			if mode != "stale" && len(f.requests) != 3 {
				t.Fatal(f.requests)
			}
		})
	}
}

func TestRevisedScope(t *testing.T) {
	base := map[string]string{"app.go": "package main\n", "old_test.go": "package main\n"}
	prior := maps.Clone(base)
	prior["app.go"] = "package main\n\nfunc F() {}\n"
	prior["one_test.go"] = "package main\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F() }\n"
	paths := []string{"app.go", "one_test.go", "old_test.go"}
	for _, edits := range [][]change{nil, {{"app.go", "package main\nfunc F(){}"}}, {{"other.go", "package main"}}, {{"old_test.go", prior["one_test.go"]}}, {{"one_test.go", "package main"}}, {{"app.go", base["app.go"]}}, {{"app.go", "package main\nfunc G(){}"}, {"app.go", "package main\nfunc H(){}"}}} {
		if _, err := revised(proposal{edits}, base, prior, paths, nil); err == nil {
			t.Fatalf("accepted %v", edits)
		}
	}
	p := proposal{[]change{{"app.go", "package main\nfunc F(){println(1)}"}}}
	next, err := revised(p, base, prior, paths, nil)
	must(t, err)
	if next["one_test.go"] != prior["one_test.go"] || next["app.go"] == prior["app.go"] {
		t.Fatal("bad patch")
	}
	if _, err := revised(p, base, prior, paths, map[string]bool{hash(encode(next)): true}); err == nil {
		t.Fatal("cycled to previous rejection")
	}
}
