package core

import (
	"context"
	"strings"
	"testing"
)

// Synthetic timeline with one millisecond per attempt. Sealed negative
// observations have outcome ok so a later PASS must not hide them.
func repairTimeline(state string, steps ...string) Timing {
	id := strings.Repeat("b", 32)
	claim, now := int64(1010), int64(1200)
	x := Timing{State: state, Confirmed: 1000, Claimed: &claim, Observed: now, Run: &id}
	if state == "delivered" {
		x.Delivered = &now
	}
	numbers := map[string]int{}
	for i, label := range steps {
		step, note, _ := strings.Cut(label, ":")
		numbers[step]++
		end := claim + int64(i) + 1
		a := AttemptTime{Step: step, Number: numbers[step], Interval: Interval{Started: end - 1, Ended: &end, Outcome: "ok"}}
		switch note {
		case "failed", "interrupted":
			a.Outcome = note
		case "running":
			a.Outcome, a.Ended = "running", nil
		case "negative":
			a.TestFailed = true
		default:
			a.Decision = note
		}
		x.Attempts = append(x.Attempts, a)
	}
	return x
}
func TestTimingRepairRounds(t *testing.T) {
	steps := []string{
		"plan", "code", "full", "private", "review:INCONCLUSIVE", "supplement:negative", "reassess:REJECT",
		"repair.1:failed", "repair.1", "full.1", "private.1", "recheck.1.1", "review.1:INCONCLUSIVE", "supplement.1", "reassess.1:REJECT",
		"repair.2", "full.2:negative", "private.2", "recheck.2.1", "recheck.2.2", "review.2:REJECT",
		"repair.3", "full.3:interrupted", "full.3", "private.3", "recheck.3.1", "recheck.3.2", "review.3:PASS",
	}
	x := repairTimeline("delivered", steps...)
	must(t, x.calculate())
	if x.Candidates != 4 || len(x.CandidateTimings) != 4 || x.FullAttempts != 5 || x.Supplements != 2 || x.Rechecks != 5 || x.ModelAttempts != 12 ||
		x.Model != 12 || x.Verification != 16 || x.Other != 162 || x.Total != 200 || x.Under300s == nil || !*x.Under300s {
		t.Fatalf("%+v", x)
	}
	for i, c := range x.CandidateTimings {
		if c.ModelAttempts != []int{3, 4, 2, 2}[i] || c.Model != int64(c.ModelAttempts) || c.Verification != []int64{3, 4, 4, 5}[i] ||
			c.Retries != []int{0, 1, 0, 1}[i] || c.Decision != []string{"REJECT", "REJECT", "REJECT", "PASS"}[i] ||
			c.Number != i+1 || c.Frozen != []int64{1012, 1019, 1026, 1032}[i] || c.Verdict == nil || *c.Verdict != []int64{1017, 1025, 1031, 1038}[i] ||
			c.FullAttempts != []int{1, 1, 1, 2}[i] || c.Rechecks != []int{0, 1, 2, 2}[i] || c.Supplements != []int{1, 1, 0, 0}[i] {
			t.Fatalf("candidate %d: %+v", i+1, c)
		}
	}
	if *x.CandidateFrozen != 1032 || *x.Verdict != 1038 {
		t.Fatal("stale final timestamps")
	}
	for n := range steps {
		active := repairTimeline("active", steps[:n+1]...)
		must(t, active.calculate())
		if active.Under300s != nil || n == 8 && (active.Verdict != nil || active.Candidates != 2) {
			t.Fatalf("attempt %d: %+v", n, active)
		}
	}
	steps[len(steps)-1] = "review.3:REJECT"
	blocked := repairTimeline("blocked", steps...)
	must(t, blocked.calculate())
	if blocked.Under300s != nil || blocked.Candidates != 4 || blocked.Verdict == nil {
		t.Fatalf("lost rejected work: %+v", blocked)
	}
	extra := repairTimeline("active", append(steps, "repair.4:running")...)
	if extra.calculate() != ErrTimeline {
		t.Error("accepted a fourth repair")
	}
}
func TestTimingRepairOrder(t *testing.T) {
	for _, tail := range []string{
		"full private review:PASS repair.1",
		"full private review:INCONCLUSIVE repair.1",
		"full private review:REJECT supplement",
		"full private review:REJECT repair.2",
		"full private review:REJECT repair.1:failed full.1",
		"full private review:REJECT repair.1 full private.1",
		"full private review:REJECT repair.1 full.1 review.1:PASS",
		"full private review:REJECT repair.1 full.1 private.1 recheck.1.1",
		"full private review:INCONCLUSIVE supplement reassess:REJECT repair.1 full.1 private.1 review.1:PASS",
		"full private review:INCONCLUSIVE supplement reassess:REJECT repair.1 full.1 private.1 recheck.1.2",
	} {
		x := repairTimeline("active", append([]string{"plan", "code"}, strings.Fields(tail)...)...)
		if x.calculate() != ErrTimeline {
			t.Errorf("accepted malformed sequence %q", tail)
		}
	}
	for _, tail := range []string{
		"full:negative private review:PASS",
		"full private:negative review:PASS",
		"full private review:INCONCLUSIVE supplement:negative reassess:PASS",
		"full private review:INCONCLUSIVE supplement reassess:REJECT repair.1 full.1 private.1 recheck.1.1:negative review.1:PASS",
		"full private review:REJECT",
		"full private review:INCONCLUSIVE",
		"full private review:REJECT repair.1",
	} {
		x := repairTimeline("delivered", append([]string{"plan", "code"}, strings.Fields(tail)...)...)
		if x.calculate() != ErrTimeline || x.Under300s != nil {
			t.Errorf("reported invalid delivery %q", tail)
		}
	}
}
func TestTimingDecisionLabelsOnly(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{mode: "gap"})
	must(t, e.Add(ctx, sample("One"), 0))
	must(t, e.Work(ctx, true))
	got, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if got.Attempts[5].Decision != "INCONCLUSIVE" || got.Attempts[7].Decision != "PASS" ||
		strings.Contains(string(encode(got)), "private-witness") || strings.Contains(string(encode(got)), "actual full") {
		t.Fatal("timing should expose decision labels only")
	}
	var original []byte
	must(t, e.db.QueryRow("SELECT value FROM results WHERE step='supplement'").Scan(&original))
	_, err = e.db.Exec("UPDATE results SET value=? WHERE step='supplement'", []byte(negative+"private-marker\nFAIL\n"))
	must(t, err)
	if _, err = ReadTiming(ctx, e.repo.Dir, e.state, "One"); err != ErrTimeline {
		t.Fatal("reported delivery despite a failed assertion", err)
	}
	_, err = e.db.Exec("UPDATE results SET value=? WHERE step='supplement'", original)
	must(t, err)
	for _, bad := range []string{"REJECT", "private-witness"} {
		_, err := e.db.Exec("UPDATE results SET value=? WHERE step='reassess'", encode(obj{"verdict": bad}))
		must(t, err)
		if _, err := ReadTiming(ctx, e.repo.Dir, e.state, "One"); err != ErrTimeline {
			t.Fatalf("accepted invalid terminal decision: %v", err)
		}
	}
}
