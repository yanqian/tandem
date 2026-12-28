package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func preflightTimeline(state, steps string) Timing {
	x := repairTimeline(state, strings.Fields(steps)...)
	x.derivedReview, x.preflightRequired = true, true
	return x
}

func TestTimingPreflight(t *testing.T) {
	x := preflightTimeline("delivered", "plan preflight:interrupted preflight:interrupted preflight code full private:negative diagnose:AMEND confirm:AMEND corrected review:PASS")
	must(t, x.calculate())
	if x.ProbePreflight != 3 || x.Verification != 6 || x.Model != 5 || x.ModelAttempts != 5 ||
		x.ProbeCorrections != 1 || x.ProbeImportRepairs != 0 || x.FullAttempts != 1 ||
		x.Candidates != 1 || x.Total != x.Queue+x.Model+x.Verification+x.Other {
		t.Fatalf("wrong preflight breakdown: %+v", x)
	}
	if c := x.CandidateTimings[0]; c.Verification != 3 || c.Model != 4 || c.Retries != 0 || c.ProbeCorrections != 1 {
		t.Fatalf("preflight charged to candidate: %+v", c)
	}
	active := preflightTimeline("active", "plan preflight:running")
	must(t, active.calculate())
	if active.ProbePreflight != active.Observed-active.Attempts[1].Started || active.Verification != active.ProbePreflight || active.Candidates != 0 {
		t.Fatal(active)
	}
	blocked := preflightTimeline("blocked", "plan preflight:interrupted preflight:failed")
	must(t, blocked.calculate())
	if blocked.Verification != 2 || blocked.ProbePreflight != 2 || blocked.ModelAttempts != 1 || blocked.Under300s != nil {
		t.Fatal(blocked)
	}
}

func TestTimingPreflightOrder(t *testing.T) {
	for _, steps := range []string{
		"preflight plan",
		"plan:failed preflight",
		"plan code",
		"plan preflight:interrupted code",
		"plan preflight:failed preflight",
		"plan preflight preflight",
		"plan preflight code full private review:REJECT preflight.1",
	} {
		x := preflightTimeline("active", steps)
		if x.calculate() != ErrTimeline {
			t.Fatalf("accepted %q", steps)
		}
	}
	early := preflightTimeline("queued", "plan preflight")
	early.Early, early.Claimed = true, nil
	if early.calculate() != ErrTimeline {
		t.Fatal("preflight before claim")
	}
	legacy := preflightTimeline("active", "plan preflight")
	legacy.preflightRequired = false
	if legacy.calculate() != ErrTimeline {
		t.Fatal("accepted preflight in a legacy run")
	}
}

func TestTimingPreflightJournal(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{})
	must(t, e.Add(ctx, sample("One"), 0))
	must(t, e.Work(ctx, true))
	read := func() (*Timing, error) { return ReadTiming(ctx, e.repo.Dir, e.state, "One") }
	x, err := read()
	must(t, err)
	if x.ProbePreflight != x.Attempts[1].Elapsed || x.ProbeImportRepairs != 0 ||
		x.Verification != x.ProbePreflight+x.CandidateTimings[0].Verification ||
		strings.Contains(string(encode(x)), "private-witness") {
		t.Fatal(x)
	}
	var s snapshot
	var raw []byte
	must(t, e.db.QueryRow("SELECT snapshot FROM jobs").Scan(&raw))
	must(t, json.Unmarshal(raw, &s))
	setVersion := func(version int) {
		t.Helper()
		s.PreflightVersion = version
		_, err := e.db.Exec("UPDATE jobs SET snapshot=?", encode(s))
		must(t, err)
	}
	for _, version := range []int{2, 0} {
		setVersion(version)
		if _, err = read(); err != ErrTimeline {
			t.Fatalf("accepted preflight with version %d: %v", version, err)
		}
	}
	setVersion(1)
	for _, q := range []string{
		"UPDATE results SET value='{}' WHERE step='preflight'",
		"DELETE FROM results WHERE step='preflight'",
		"DELETE FROM attempts WHERE step='preflight'",
	} {
		_, err = e.db.Exec(q)
		must(t, err)
		if _, err = read(); err != ErrTimeline {
			t.Fatalf("accepted invalid preflight after %s: %v", q, err)
		}
	}
	// Timing reads the historical step sequence without requiring a new
	// preflight. Integrity of seals is separately checked by receipt replay.
	setVersion(0)
	legacy, err := read()
	must(t, err)
	if legacy.ProbePreflight != 0 || legacy.ProbeImportRepairs != 0 || legacy.Verification != x.CandidateTimings[0].Verification {
		t.Fatal(legacy)
	}
}

type failedTimingCompiler struct{ *scripted }

func (failedTimingCompiler) CompileProbe(context.Context, string) (string, error) {
	return "", errors.New("private-compiler-error")
}

func TestTimingFailedPreflightHasNoResult(t *testing.T) {
	ctx := context.Background()
	f := &scripted{}
	e := attach(t, fixture(t), f)
	e.tests = failedTimingCompiler{f}
	must(t, e.Add(ctx, sample("One"), 0))
	if err := e.Work(ctx, true); err == nil {
		t.Fatal("accepted compilation failure")
	}
	x, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if x.State != "blocked" || len(x.Attempts) < 2 || x.Attempts[1].Step != "preflight" ||
		x.Attempts[1].Outcome != "failed" || x.ProbePreflight != x.Verification ||
		x.ModelAttempts != 1 || x.Candidates != 0 || x.Under300s != nil ||
		strings.Contains(string(encode(x)), "private-compiler-error") {
		t.Fatal(x)
	}
}
