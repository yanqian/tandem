package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"tandem.local/runtime/internal/gocheck"
)

func TestDerivedReview(t *testing.T) {
	c := sample("One")
	current := snapshot{ReviewVersion: 1, RepairVersion: 1}
	evidence := obj{"id": "A", "decision": "PASS", "evidence": "TestTandemProbe/A verified exact output"}
	parts := obj{"code": "PASS", "tests": "PASS", "criteria": []obj{evidence}, "rationale": "checked", "supplement": "", "finding": finding{Kind: "none"}}
	for _, code := range []string{"PASS", "INCONCLUSIVE", "REJECT"} {
		for _, tests := range []string{"PASS", "INCONCLUSIVE", "REJECT"} {
			for _, criterion := range []string{"PASS", "INCONCLUSIVE", "REJECT"} {
				parts["code"], parts["tests"], evidence["decision"] = code, tests, criterion
				want := "PASS"
				if code == "INCONCLUSIVE" || tests == "INCONCLUSIVE" || criterion == "INCONCLUSIVE" {
					want = "INCONCLUSIVE"
				}
				if code == "REJECT" || tests == "REJECT" || criterion == "REJECT" {
					want = "REJECT"
				}
				j, err := decodeReview(encode(parts), c, current)
				if err != nil || j.Verdict != want {
					t.Fatal(j, err)
				}
			}
		}
	}
	parts["code"], parts["tests"], evidence["decision"] = "PASS", "PASS", "INCONCLUSIVE"
	for _, v := range []any{"PASS", "REJECT", "INCONCLUSIVE", "", nil} {
		parts["verdict"] = v
		if _, err := decodeReview(encode(parts), c, current); err == nil {
			t.Fatal("accepted model verdict", v)
		}
		_, err := decodeReview(encode(parts), c, snapshot{RepairVersion: 1})
		if (err == nil) != (v == "INCONCLUSIVE") {
			t.Fatal("legacy validation", v)
		}
	}
	delete(parts, "verdict")
	for _, rows := range [][]obj{{}, {evidence, evidence}, {{"id": "Z", "decision": "PASS", "evidence": "wrong"}}, {{"id": "A", "decision": "PASS", "evidence": "TestTandemProbe/B mismatched"}}} {
		parts["criteria"] = rows
		if _, err := decodeReview(encode(parts), c, current); err == nil {
			t.Fatal(rows)
		}
	}
}

const originalAssertion = `check(t, "term=a b", 0)`
const revisedAssertion = `check(t, "term=a%20b", 2, 4, 6)`

const faultyProbe = `package main
import "testing"
func TestTandemProbe(t *testing.T) {
 check:=func(t *testing.T,query string,total int,items ...int){
  t.Helper()
  if len(items)!=total {t.Fatal("private-witness")}
 }
 t.Run("A",func(t *testing.T){
  check(t,"term=z",1,9)
  check(t,"term=a b",0)
 })
}`

func failedAssertion(src string) string {
	before, _, _ := strings.Cut(src, originalAssertion)
	return fmt.Sprintf("=== RUN   TestTandemProbe/A\n    tandem_probe_test.go:%d: secret-observation\n--- FAIL: TestTandemProbe/A (0.01s)\nFAIL\n", 1+strings.Count(before, "\n"))
}

func TestOnlyLocatedLiteralCanChange(t *testing.T) {
	src, err := formatProbe(faultyProbe)
	must(t, err)
	c := sample("One")
	log := failedAssertion(src)
	a, ok := locateAssertion(src, log, c)
	if !ok || a.call != originalAssertion {
		t.Fatalf("site: %+v", a)
	}
	correct, err := a.revise(src, revisedAssertion)
	if err != nil || correct != strings.Replace(src, originalAssertion, revisedAssertion, 1) {
		t.Fatal(correct, err)
	}
	for _, s := range []string{originalAssertion, "", revisedAssertion + "; t.Skip()", revisedAssertion + "//skip", `check(t, "other", 2)`, `check(t, "term=a+b", 2)`, `check(t,"term=a%20b",f())`, `check(t,"term=a%20b",true)`, `check(t,"term=a%20b",010)`, `check(t,"term=a%20b")`, `check(t,"term=a%20b",x...)`, `check(other,"term=a%20b",2)`, `skip(t,"term=a%20b",2)`} {
		if _, err := a.revise(src, s); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
	for _, ambiguous := range []string{strings.Replace(src, originalAssertion, originalAssertion+"; check(t, \"term=z\", 0)", 1), strings.Replace(src, "term=a b", "term=a%20b", 1)} {
		if _, ok := locateAssertion(ambiguous, log, c); ok {
			t.Fatal("eligible ambiguous or well-formed call")
		}
	}
	for _, bad := range []string{log + log, log + "--- FAIL: TestTandemProbe/B (0.01s)\n", strings.ReplaceAll(log, "Probe/A", "Probe/B"), strings.Replace(log, "tandem_probe_test.go", "other.go", 1), strings.Replace(log, "RUN", "FAKE", 1), ""} {
		if _, ok := locateAssertion(src, bad, c); ok {
			t.Fatal(bad)
		}
	}
}

type correctionFlow struct {
	*repairFlow
	mode          string
	calls         []string
	stopAtConfirm context.CancelFunc
	frozen        string
}

func (f *correctionFlow) Call(ctx context.Context, req, spec []byte) ([]byte, []byte, error) {
	t := f.t
	var v struct {
		Role      string
		Materials map[string]json.RawMessage
	}
	must(t, json.Unmarshal(req, &v))
	f.calls = append(f.calls, v.Role)
	switch v.Role {
	case "plan":
		return encode(plan{Probe: faultyProbe}), nil, nil
	case "diagnose", "confirm":
		if len(v.Materials) != 3 || v.Materials["original_test"] == nil || v.Materials["criterion"] == nil || v.Materials["assertion"] == nil ||
			bytes.Contains(req, []byte("secret-observation")) || bytes.Contains(req, []byte("secret-derivation")) || bytes.Contains(req, []byte("app.go")) || bytes.Contains(req, []byte("term=a%20b")) {
			t.Fatal("a blind diagnosis got an answer or candidate")
		}
		x := probeChange{"AMEND", "A", revisedAssertion, "secret-derivation " + v.Role}
		if f.mode == "keep" || f.mode == "resample" && v.Role == "diagnose" {
			x.Action, x.Replacement = "KEEP", ""
		}
		if f.mode == "unsure" {
			x.Action, x.Replacement = "UNRESOLVED", ""
		}
		if v.Role == "confirm" {
			if f.stopAtConfirm != nil {
				f.stopAtConfirm()
				f.stopAtConfirm = nil
				return nil, nil, context.Canceled
			}
			if f.mode == "dispute" {
				x.Replacement = `check(t,"term=a%20b",3)`
			}
			if f.mode == "decline" {
				x.Action, x.Replacement = "KEEP", ""
			}
		}
		return encode(x), nil, nil
	case "code", "repair.1":
		if bytes.Contains(req, []byte("secret-")) || bytes.Contains(req, []byte("term=a")) {
			t.Fatal("private material exposed")
		}
		return f.repairFlow.Call(ctx, req, spec)
	}
	if bytes.Contains(spec, []byte(`"verdict"`)) {
		t.Fatal("schema solicits verdict")
	}
	data, events, err := f.repairFlow.Call(ctx, req, spec)
	if err != nil {
		return nil, nil, err
	}
	var m obj
	must(t, json.Unmarshal(data, &m))
	if v.Materials["amendment"] != nil {
		if !bytes.Contains(req, []byte("secret-observation")) || !bytes.Contains(req, []byte("secret-derivation confirm")) || !bytes.Contains(req, []byte("secret-derivation diagnose")) || !bytes.Contains(spec, []byte("probe_revision")) {
			t.Fatal("unreviewable amendment")
		}
		r := revisionReview{"PASS", "TestTandemProbe/A checked revised case and original failure"}
		switch f.mode {
		case "badCitation":
			r.Evidence = "TestTandemProbe/B wrong"
		case "doubt":
			r.Decision = "INCONCLUSIVE"
		case "verdict":
			m["verdict"] = "PASS"
		}
		if f.mode != "missing" {
			m["probe_revision"] = r
		}
	}
	return encode(m), events, nil
}

func (f *correctionFlow) Run(ctx context.Context, files map[string]string, probe string) (string, error) {
	if f.refuse {
		f.t.Fatal("ran tests during replay")
	}
	if probe == "" {
		f.calls = append(f.calls, "full")
		f.frozen = hash(encode(files))
		if f.mode == "full" {
			return "failed full\nFAIL\n", gocheck.ErrTestFailure
		}
	} else {
		if hash(encode(files)) != f.frozen {
			f.t.Fatal("changed candidate")
		}
		if strings.Contains(probe, originalAssertion) {
			f.calls = append(f.calls, "original")
			return failedAssertion(probe), gocheck.ErrTestFailure
		}
		if strings.Contains(probe, revisedAssertion) {
			f.calls = append(f.calls, "revised")
			if f.mode == "stillFails" {
				return failedAssertion(probe), gocheck.ErrTestFailure
			}
			if f.mode == "noCoverage" {
				return "PASS\n", nil
			}
			if f.mode == "runner" {
				return "", errors.New("runner failed")
			}
		} else if strings.Contains(probe, "hidden-gap") {
			f.calls = append(f.calls, "supplement")
			if f.mode == "failedExtra" || f.mode == "recheck" && strings.Contains(files["app.go"], "version-1") {
				return "failed supplement\nFAIL\n", gocheck.ErrTestFailure
			}
		} else {
			f.t.Fatal("changed original probe")
		}
	}
	return f.scripted.Run(ctx, files, probe)
}

func correctionFixture(t *testing.T, mode string) (*Engine, *correctionFlow) {
	e, flow := flow(t, fixture(t), -1)
	f := &correctionFlow{repairFlow: flow, mode: mode}
	e.agent, e.tests = f, f
	must(t, e.Add(context.Background(), sample("One"), 0))
	return e, f
}

func TestCorrectionRestartReplayAndTampering(t *testing.T) {
	ctx := context.Background()
	e, f := correctionFixture(t, "ok")
	stopped, stop := context.WithCancel(ctx)
	defer stop()
	f.stopAtConfirm = stop
	if err := e.Work(stopped, true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	must(t, e.Work(ctx, true))
	f.refuse = true
	must(t, e.Verify(ctx))
	if strings.Join(f.calls, ",") != "plan,code,full,original,diagnose,confirm,confirm,revised,review" {
		t.Fatal(f.calls)
	}
	times, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if times.ProbeCorrections != 1 || times.FullAttempts != 1 || times.Candidates != 1 || !times.Attempts[3].TestFailed || times.CandidateTimings[0].Decision != "PASS" || bytes.Contains(encode(times), []byte("secret-")) {
		t.Fatal(times)
	}
	for _, step := range []string{"private", "diagnose", "confirm", "corrected", "review"} {
		var raw []byte
		must(t, e.db.QueryRow("SELECT value FROM results WHERE step=?", step).Scan(&raw))
		_, err := e.db.Exec("UPDATE results SET value=? WHERE step=?", []byte("changed"), step)
		must(t, err)
		if e.Verify(ctx) == nil {
			t.Fatal("tampering passed", step)
		}
		_, err = e.db.Exec("UPDATE results SET value=? WHERE step=?", raw, step)
		must(t, err)
	}
	must(t, e.Verify(ctx))
}

func TestCorrectionDoesNotEraseFailures(t *testing.T) {
	for _, mode := range []string{"full", "keep", "unsure", "dispute", "decline", "stillFails", "noCoverage", "runner", "missing", "badCitation", "doubt", "verdict", "failedExtra"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			e, f := correctionFixture(t, mode)
			f.gap = mode == "failedExtra"
			if e.Work(ctx, true) == nil || count(t, e, "SELECT count(*) FROM receipts") != 0 {
				t.Fatal(mode, f.calls)
			}
			times, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
			must(t, err)
			if times.State != "blocked" || times.FullAttempts != 1 || times.Candidates != 1 {
				t.Fatal(times)
			}
			if mode == "full" && len(f.calls) != 5 || mode == "dispute" && strings.Contains(strings.Join(f.calls, ","), "revised") {
				t.Fatal(f.calls)
			}
		})
	}
}

func TestCorrectionSurvivesProductRepair(t *testing.T) {
	ctx := context.Background()
	e, f := correctionFixture(t, "repair")
	f.rejectThrough = 0
	must(t, e.Work(ctx, true))
	must(t, e.Verify(ctx))
	if strings.Join(f.calls, ",") != "plan,code,full,original,diagnose,confirm,revised,review,repair.1,full,revised,review.1" {
		t.Fatal(f.calls)
	}
	times, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if times.ProbeCorrections != 1 || times.FullAttempts != 2 || times.Candidates != 2 {
		t.Fatal(times)
	}
}

func TestProbeDecisionPersistsAfterRepair(t *testing.T) {
	for _, mode := range []string{"resample", "recheck"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			e, f := correctionFixture(t, mode)
			f.rejectThrough = 0
			f.gap = mode == "recheck"
			if e.Work(ctx, true) == nil || count(t, e, "SELECT count(*) FROM receipts") != 0 {
				t.Fatal(f.calls)
			}
			report, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
			must(t, err)
			if report.Candidates != 2 || report.FullAttempts != 2 || report.State != "blocked" || report.CandidateTimings[1].Decision != "INCONCLUSIVE" || strings.Count(strings.Join(f.calls, ","), "diagnose") != 1 {
				t.Fatal(f.calls, report)
			}
			if mode == "recheck" && (report.Rechecks != 1 || report.ProbeCorrections != 1) || mode == "resample" && report.ProbeCorrections != 0 {
				t.Fatal(f.calls)
			}
		})
	}
}

func TestActiveReviewVersionBound(t *testing.T) {
	ctx := context.Background()
	e, _ := correctionFixture(t, "ok")
	s, err := e.claim(ctx)
	must(t, err)
	if s.ReviewVersion != 1 {
		t.Fatal(s.ReviewVersion)
	}
	raw := encode(s)
	for _, bad := range [][]byte{bytes.Replace(raw, []byte(`"review_version":1`), []byte(`"review_version":0,"review_version":1`), 1), bytes.Replace(raw, []byte(`"review_version":1,`), nil, 1)} {
		_, err := e.db.Exec("UPDATE jobs SET snapshot=? WHERE run=?", bad, s.Run)
		must(t, err)
		if _, err = e.active(); err == nil {
			t.Fatal("accepted altered protocol")
		}
	}
}
