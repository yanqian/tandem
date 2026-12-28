package core

import (
	"context"
	"strings"
	"testing"
)

func TestTimingBoundaries(t *testing.T) {
	for _, ms := range []int64{299999, 300000, 611377} {
		run := strings.Repeat("0", 32)
		claim, delivered := int64(1030), 1000+ms
		x := Timing{State: "delivered", Run: &run, Confirmed: 1000, Claimed: &claim, Delivered: &delivered, Observed: 1000000}
		add := func(step string, number int, outcome string, start, end int64) {
			a := AttemptTime{Step: step, Number: number, Interval: Interval{Started: start, Ended: &end, Outcome: outcome}}
			if step == "review" {
				a.Decision = "INCONCLUSIVE"
			} else if step == "reassess" {
				a.Decision = "PASS"
			}
			x.Attempts = append(x.Attempts, a)
		}
		add("plan", 1, "ok", 1030, 1040)
		add("code", 1, "failed", 1050, 1100)
		add("code", 2, "interrupted", 1100, 1130)
		add("code", 3, "ok", 1140, 1200)
		add("full", 1, "ok", 1200, 1240)
		add("private", 1, "ok", 1240, 1270)
		add("review", 1, "ok", 1270, 1280)
		add("supplement", 1, "ok", 1280, 1290)
		add("reassess", 1, "ok", 1290, 1300)
		finish := int64(1140)
		x.Resumptions = []Interval{{Started: 1125, Ended: &finish, Outcome: "ok"}}
		must(t, x.calculate())
		if x.Total != ms || *x.Under300s != (ms < 300000) || x.Model != 170 || x.Verification != 80 || x.Queue != 30 || x.Other != ms-280 || x.Resumption != 15 || x.ModelAttempts != 6 || x.Supplements != 1 || x.FullAttempts != 1 || x.Candidates != 1 || *x.CandidateFrozen != 1200 || *x.Verdict != 1300 {
			t.Fatalf("%+v", x)
		}
	}
}

func TestTimingReadOnly(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{mode: "gap"})
	must(t, e.Add(ctx, sample("One"), 0))
	read := func() *Timing {
		t.Helper()
		x, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
		must(t, err)
		return x
	}
	if x := read(); x.State != "queued" || x.Total != x.Queue || x.Claimed != nil || x.Under300s != nil || x.Delivered != nil || x.Run != nil {
		t.Fatal(x)
	}
	must(t, e.Work(ctx, true))
	x := read()
	if x.State != "delivered" || len(x.Attempts) != 8 || x.Attempts[1].Step != "preflight" || x.Verdict == nil || x.Supplements != 1 || x.Benchmark != "unverified" || x.Total != *x.Delivered-x.Confirmed {
		t.Fatal(x)
	}
	must(t, e.Verify(ctx))
	tx, err := e.db.Begin()
	must(t, err)
	_, err = tx.Exec("UPDATE jobs SET state='active'")
	must(t, err)
	// Uncommitted corruption must be invisible to the independent reader.
	if read().State != "delivered" {
		t.Fatal("dirty read")
	}
	must(t, tx.Rollback())
	for _, q := range []string{
		"INSERT INTO resumptions(run,resumed,outcome) SELECT run,claimed,'running' FROM jobs",
		"UPDATE resumptions SET outcome='ok',finished=(SELECT delivered+1 FROM receipts)",
		"UPDATE resumptions SET finished=(SELECT delivered FROM receipts); UPDATE attempts SET started=ended+1 WHERE step='code'",
		"UPDATE attempts SET started=ended,outcome='private-marker' WHERE step='code'",
		"UPDATE attempts SET outcome='ok' WHERE step='code'; UPDATE jobs SET state='active'",
		"UPDATE jobs SET state='delivered',claimed=confirmed-1",
		"UPDATE jobs SET claimed=confirmed; UPDATE receipts SET delivered=0",
	} {
		_, err := e.db.Exec(q)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = ReadTiming(ctx, e.repo.Dir, e.state, "One"); err != ErrTimeline {
			t.Fatal("accepted malformed timeline", q, err)
		}
	}
}

func TestTimingUnfinished(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{mode: "forbid"})
	must(t, e.Add(ctx, sample("One"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	_, err = e.db.Exec("INSERT INTO attempts(run,step,number,started,outcome,detail) SELECT run,'plan',1,claimed,'running','private-marker' FROM jobs")
	must(t, err)
	x, err := ReadTiming(ctx, e.repo.Dir, e.state, s.Contract.ID)
	must(t, err)
	if x.Delivered != nil || x.Under300s != nil || x.Model != x.Observed-*x.Claimed || x.Attempts[0].Ended != nil || strings.Contains(string(encode(x)), "private-marker") {
		t.Fatal(x)
	}
	_, err = e.db.Exec("UPDATE attempts SET ended=started,outcome='failed'; UPDATE jobs SET state='blocked',issue='private-marker'")
	must(t, err)
	x, err = ReadTiming(ctx, e.repo.Dir, e.state, s.Contract.ID)
	must(t, err)
	if x.State != "blocked" || x.Total != x.Observed-x.Confirmed || x.Under300s != nil || strings.Contains(string(encode(x)), "private-marker") {
		t.Fatal(x)
	}
	_, err = e.db.Exec("UPDATE attempts SET step='private-marker'")
	must(t, err)
	if _, err = ReadTiming(ctx, e.repo.Dir, e.state, s.Contract.ID); err != ErrTimeline {
		t.Fatal("accepted non-public step", err)
	}
}

func TestTimingRestart(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{})
	must(t, e.Add(ctx, sample("One"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	must(t, e.beginRecovery(s.Run))
	active, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if len(active.Resumptions) != 1 || active.Resumptions[0].Ended != nil || active.Resumption != active.Observed-active.Resumptions[0].Started {
		t.Fatal(active)
	}
	must(t, e.Work(ctx, true))
	x, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if len(x.Resumptions) != 2 || x.Resumptions[0].Outcome != "interrupted" || x.Resumptions[1].Outcome != "ok" || *x.Resumptions[1].Ended != x.Attempts[0].Started || x.Resumption != x.Attempts[0].Started-x.Resumptions[0].Started || x.Total != x.Model+x.Queue+x.Verification+x.Other || x.Confirmed != active.Confirmed {
		t.Fatal(x)
	}
}
