package core

import (
	"strings"
	"testing"
)

func correctionTimeline(state, tail string) Timing {
	x := repairTimeline(state, strings.Fields("plan code "+tail)...)
	x.derivedReview = true
	return x
}

func TestTimingProbeCorrection(t *testing.T) {
	const steps = "full private:negative diagnose:failed diagnose:AMEND confirm:interrupted confirm:AMEND corrected:interrupted corrected review:PASS"
	x := correctionTimeline("delivered", steps)
	must(t, x.calculate())
	if x.Candidates != 1 || x.FullAttempts != 1 || x.ProbeCorrections != 1 ||
		x.ModelAttempts != 7 || x.Model != 7 || x.Verification != 4 || x.Other != 179 ||
		!x.Attempts[3].TestFailed || x.Attempts[9].TestFailed {
		t.Fatalf("missing observation, retry, or timing: %+v", x)
	}
	c := x.CandidateTimings[0]
	if c.ProbeCorrections != 1 || c.Retries != 3 || c.Model != 6 || c.Verification != 4 || c.Decision != "PASS" {
		t.Fatalf("wrong candidate accounting: %+v", c)
	}
	for n := range strings.Fields(steps) {
		active := correctionTimeline("active", strings.Join(strings.Fields(steps)[:n+1], " "))
		must(t, active.calculate())
		if active.Under300s != nil {
			t.Fatal("reported an incomplete attempt as delivered")
		}
	}
	legacy := correctionTimeline("delivered", steps)
	legacy.derivedReview = false
	if legacy.calculate() != ErrTimeline {
		t.Fatal("accepted a correction in an older protocol")
	}
}

func TestTimingCorrectionOrder(t *testing.T) {
	const failure = "full private:negative "
	const amend = "diagnose:AMEND confirm:AMEND corrected"
	const repair = "review:REJECT repair.1 full.1 private.1:negative "
	const pending = "full private review:INCONCLUSIVE supplement reassess:REJECT repair.1 full.1 private.1:negative diagnose.1:AMEND confirm.1:AMEND corrected.1 "
	for _, steps := range []string{
		"full private diagnose:AMEND",
		"full:negative private:negative diagnose:AMEND",
		failure + "diagnose:KEEP " + repair + "diagnose.1:AMEND confirm.1:AMEND corrected.1 review.1:PASS",
		failure + "diagnose:invalid",
		failure + "review:PASS supplement",
		failure + "diagnose:UNRESOLVED review:PASS",
		failure + "diagnose:KEEP confirm:AMEND",
		failure + "diagnose:AMEND corrected",
		failure + "diagnose:AMEND confirm:KEEP corrected",
		failure + "diagnose:AMEND confirm:UNRESOLVED review:REJECT",
		failure + "diagnose:AMEND confirm:AMEND review:PASS",
		failure + amend + ":failed review:PASS",
		failure + amend + " " + repair + "diagnose.1:AMEND",
		failure + amend + ":negative " + repair + "diagnose.1:AMEND",
		pending + "review.1:PASS",
	} {
		x := correctionTimeline("active", steps)
		if x.calculate() != ErrTimeline {
			t.Errorf("accepted invalid order %q", steps)
		}
	}
	for _, steps := range []string{
		failure + "diagnose:KEEP review:PASS",
		failure + amend + ":negative review:PASS",
		failure + amend + " review:INCONCLUSIVE supplement:negative reassess:PASS",
		pending + "recheck.1.1:negative review.1:PASS",
		"full:negative private review:PASS",
	} {
		x := correctionTimeline("delivered", steps)
		if x.calculate() != ErrTimeline || x.Under300s != nil {
			t.Errorf("accepted failed mandatory check in %q", steps)
		}
		blocked := correctionTimeline("blocked", steps)
		must(t, blocked.calculate())
		if blocked.CandidateTimings[blocked.Candidates-1].Decision != "INCONCLUSIVE" ||
			blocked.Attempts[len(blocked.Attempts)-1].Decision != "INCONCLUSIVE" {
			t.Errorf("reported contradictory PASS in %q", steps)
		}
	}
	for _, steps := range []string{
		failure + amend + ":negative review:REJECT repair.1 full.1 private.1 review.1:PASS",
		failure + repair + "diagnose.1:AMEND confirm.1:AMEND corrected.1 review.1:PASS",
		pending + "recheck.1.1 review.1:PASS",
	} {
		x := correctionTimeline("delivered", steps)
		must(t, x.calculate())
		if x.Candidates != 2 || x.FullAttempts != 2 || x.ProbeCorrections != 1 {
			t.Errorf("wrong correction accounting in %q", steps)
		}
	}
}
