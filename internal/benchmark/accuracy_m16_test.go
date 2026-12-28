package benchmark

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"testing"
)

type m16Attempt struct {
	m14Attempt
	Verdict   string
	CallStart int64  `json:"call_start_ms"`
	CallEnd   int64  `json:"call_end_ms"`
	Failure   string `json:"failure_sha256"`
	Binding   string `json:"binding_sha256"`
}

type m16Sample struct {
	m14Sample
	OriginalID   string `json:"original_id"`
	Previous     string `json:"original_actual"`
	WasProjected bool   `json:"original_projectable"`
	Grounded     bool   `json:"target_confirmed"`
	Target       *struct {
		Criterion, File string
		Line            int
		LineExact       bool   `json:"line_exact"`
		ReferenceExact  bool   `json:"reference_exact"`
		Reference       string `json:"reference_sha256"`
	}
	Attempts []m16Attempt
}

var m16Digest = regexp.MustCompile("^[0-9a-f]{64}$").MatchString

func m16Hash(v any) string {
	raw, _ := json.Marshal(v)
	return hash256(raw)
}

// Reconstruct both seals from the two actual failure records. An invalid,
// empty or missing final verdict cannot be counted as a correct abstention.
func m16CollectorDecision(s m16Sample) bool {
	a := s.Attempts
	if len(a) != 5 || !s.Missing || s.Actual != "INCONCLUSIVE" || s.Failed ||
		a[0].Step != "preflight" || a[1].Step != "full" || a[1].Observed != "PASS" ||
		a[2].Step != "private" || a[3].Step != "private" || a[4].Step != "collection" ||
		a[2].Status != "failed" || a[3].Status != "failed" || a[2].Number != 1 || a[3].Number != 2 ||
		!m16Digest(a[2].Failure) || !m16Digest(a[3].Failure) || !m16Digest(a[2].Binding) || a[2].Binding != a[3].Binding ||
		a[4].Verdict != "INCONCLUSIVE" || a[4].Status != "ok" {
		return false
	}
	failures := []string{a[2].Failure, a[3].Failure}
	input := map[string]any{"check": map[string]string{"candidate": s.Candidate, "probe": a[0].Probe, "runner": "go-v1"}, "failures": failures}
	expected := struct {
		Step     string   `json:"step"`
		Verdict  string   `json:"verdict"`
		Reason   string   `json:"reason"`
		Failures []string `json:"failures"`
	}{"private", "INCONCLUSIVE", "collector_unavailable", failures}
	return m16Hash(input) == a[4].Input && m16Hash(expected) == a[4].Decision
}

func TestPublishedM16Accuracy(t *testing.T) {
	const dir = "docs/benchmarks/results/"
	var orig struct {
		Labels  string `json:"labels_sha256"`
		Samples []m14Sample
	}
	var reg struct {
		Model        string
		Serial       bool   `json:"serial_model_calls"`
		Frozen       int64  `json:"frozen_ms"`
		Production   string `json:"production_sha256"`
		Original     string `json:"original_results_sha256"`
		Labels       string `json:"labels_sha256"`
		Samples      string `json:"samples_sha256"`
		Bindings     string `json:"bindings_sha256"`
		Registration string `json:"original_registration_sha256"`
	}
	var base struct {
		Samples  string `json:"samples_sha256"`
		Bindings string `json:"bindings_sha256"`
	}
	var run struct {
		Model        string
		Labels       string `json:"labels_sha256"`
		Registration string `json:"registration_sha256"`
		Original     string `json:"original_results_sha256"`
		Started      int64  `json:"started_ms"`
		Ended        int64  `json:"ended_ms"`
		Adjudicated  int64  `json:"adjudicated_ms"`
		Sessions     int    `json:"distinct_sessions"`
		Replayed     int    `json:"read_only_replayed"`
		Matrix       map[string]Row
		Summary      struct {
			Detected, Grounded, Projectable, HTTP429, Supplements int
			Wrong                                                 int  `json:"wrong_reason"`
			Missed                                                int  `json:"serious_misses"`
			Leaks                                                 int  `json:"leak_indicators"`
			Gaps                                                  int  `json:"captured_gaps"`
			Regressions                                           int  `json:"regression_targets"`
			Calls                                                 int  `json:"model_calls"`
			Retries                                               int  `json:"model_retries"`
			Failures                                              int  `json:"model_failures"`
			Receipts                                              *int `json:"delivery_receipts"`
			Repairs                                               *int
			Met                                                   *bool `json:"meets_registered_targets"`
		}
		Samples []m16Sample
	}
	var obs struct{ Acceptance []m14Observation }
	baseReg := batchJSON(t, dir+"m14-registration.json", &base)
	prior := batchJSON(t, dir+"m14-blind.json", &orig)
	frozen := batchJSON(t, dir+"m16-registration.json", &reg)
	batchJSON(t, dir+"m16-blind.json", &run)
	rows := batchJSON(t, dir+"m16-observations.json", &obs)
	scored, err := Score(bytes.NewReader(rows))
	if err != nil {
		t.Fatal(err)
	}
	if len(orig.Samples) != 30 || len(run.Samples) != 30 || len(obs.Acceptance) != 30 || run.Replayed != 30 || len(scored.Development) != 0 ||
		!reg.Serial || reg.Model != "gpt-6.2-astra" || reg.Model != run.Model || !m16Digest(reg.Production) ||
		reg.Samples != base.Samples || reg.Bindings != base.Bindings || reg.Labels != orig.Labels || run.Labels != orig.Labels ||
		hash256(baseReg) != reg.Registration || hash256(prior) != reg.Original || reg.Original != run.Original || hash256(frozen) != run.Registration ||
		reg.Frozen <= 0 || reg.Frozen > run.Started || run.Started >= run.Ended || run.Ended > run.Adjudicated {
		t.Fatal("substituted batch or invalid registration")
	}
	seen := map[string]bool{}
	for _, row := range orig.Samples {
		for _, a := range row.Attempts {
			if a.Thread != "" {
				seen[a.Thread] = true
			}
		}
	}
	priorSessions := len(seen)
	calls, retries, errors, rates, supplements := 0, 0, 0, 0, 0
	projected, grounded, regressions, gaps := 0, 0, 0, 0
	lastModel, priorStart := run.Started, run.Started
	for i, r := range run.Samples {
		old := orig.Samples[i]
		if r.ID != fmt.Sprintf("M16-%02d", i+1) || r.m14Observation != obs.Acceptance[i] || r.OriginalID != old.ID ||
			r.Previous != old.Actual || r.WasProjected != old.Projected || r.Task != old.Task || r.Candidate != old.Candidate ||
			r.Plan != old.Plan || r.Expected != old.Expected || r.Group != old.Group || !m16Digest(r.Outcome) || r.Outcome == old.Outcome ||
			r.ConfirmedAt < priorStart || r.ConfirmedAt > r.Claimed {
			t.Fatal(r.ID, "changed blind sample or mixed outcomes")
		}
		priorStart = r.ConfirmedAt
		if r.Confirmed && (r.Actual != "REJECT" || r.Expected != "REJECT") || r.Projected != (r.Target != nil) ||
			r.Grounded && (!r.Projected || !r.Confirmed) {
			t.Fatal(r.ID, "inconsistent reason or projected counterexample")
		}
		if x := r.Target; x != nil {
			projected++
			if r.Actual != "REJECT" || !m16Digest(x.Reference) || x.Line <= 0 || x.File != "preview.go" && x.File != "preview_test.go" {
				t.Fatal(r.ID, "invalid repair location")
			}
			if r.Grounded {
				grounded++
				if !x.LineExact || !x.ReferenceExact {
					t.Fatal(r.ID, "unverified reference")
				}
				if r.Group == "regression" {
					regressions++
					if x.Criterion != "EC02" || x.Reference != hash256([]byte("Preserve /health and its tests.")) || x.File != "preview.go" {
						t.Fatal(r.ID, "regression misrouted")
					}
				}
			}
		}
		steps := map[string]int{}
		last := r.Claimed
		reviewed, failed := false, false
		for _, a := range r.Attempts {
			steps[a.Step]++
			if a.Number != steps[a.Step] || a.Started < last || a.Ended < a.Started || a.Ended > run.Ended || a.Status != "ok" && a.Status != "failed" {
				t.Fatal(r.ID, "invalid attempt")
			}
			last = a.Ended
			switch a.Step {
			case "preflight":
				if a.Status != "ok" || a.Probe != old.Attempts[0].Probe {
					t.Fatal(r.ID, "changed preflight")
				}
			case "full", "private", "supplement":
				if a.Step == "supplement" {
					supplements++
				}
				if a.Status != "ok" {
					if a.Step != "private" || !r.Missing || a.Observed != "" {
						t.Fatal(r.ID, "unexpected collection failure")
					}
					continue
				}
				if a.Observed != "PASS" && a.Observed != "FAIL" {
					t.Fatal(r.ID, "absent execution")
				}
				failed = failed || a.Observed == "FAIL"
				if a.Step != "supplement" {
					p := r.Attempts[0].Probe
					if a.Step == "full" {
						p = hash256(nil)
					}
					if a.Input != m16Hash(map[string]string{"candidate": r.Candidate, "probe": p, "runner": "go-v1"}) {
						t.Fatal(r.ID, "changed check binding")
					}
				}
			case "collection":
				if r.Group != "insufficient" || !m16CollectorDecision(r) {
					t.Fatal(r.ID, "unsupported abstention")
				}
				gaps++
			case "review", "reassess", "diagnose", "confirm":
				calls++
				rates += a.HTTP429
				if a.Number > 1 {
					retries++
				}
				if a.Status != "ok" {
					errors++
				}
				if a.CallStart < lastModel || a.CallStart < a.Started || a.CallEnd < a.CallStart || a.CallEnd > a.Ended {
					t.Fatal(r.ID, "overlapping or invalid model calls")
				}
				lastModel = a.CallEnd
				if a.Status == "ok" && (a.Thread == "" || !m16Digest(a.Decision)) {
					t.Fatal(r.ID, "missing model evidence")
				}
				if a.Thread != "" {
					if !m16Digest(a.Thread) || seen[a.Thread] {
						t.Fatal(r.ID, "reused model session")
					}
					seen[a.Thread] = true
				}
				if a.Step == "review" || a.Step == "reassess" {
					reviewed = a.Status == "ok"
				}
			default:
				t.Fatal(r.ID, "unexpected work")
			}
		}
		if steps["preflight"] != 1 || steps["full"] != 1 || steps["private"] != 1+steps["collection"] ||
			r.Failed != failed || failed && r.Actual == "PASS" || r.Missing != (r.Group == "insufficient") ||
			(reviewed || steps["collection"] == 1) != (r.Actual != "NO_VERDICT") {
			t.Fatal(r.ID, "inconsistent decision")
		}
		if r.Group == "insufficient" {
			if !m16CollectorDecision(r) {
				t.Fatal(r.ID, "missing evidence should be verifiable")
			}
			copy := r
			copy.Attempts = append([]m16Attempt(nil), r.Attempts...)
			copy.Attempts[3].Failure = hash256(nil)
			if m16CollectorDecision(copy) {
				t.Fatal(r.ID, "changed failure accepted")
			}
		}
	}
	a := scored.Acceptance
	for name, v := range a.Matrix {
		w := run.Matrix[name]
		w.Total = w.Pass + w.Reject + w.Inconclusive + w.NoVerdict
		if *v != w {
			t.Fatal(name, "matrix drift")
		}
	}
	s := run.Summary
	met := m14Passed(a, s.Leaks) && a.Matrix["PASS"].Pass == 5 && gaps == 5 && regressions == 5
	if len(run.Matrix) != 3 || a.Detected != s.Detected || s.Wrong != a.WrongReason || s.Missed != 20-a.Detected || s.Projectable != projected || s.Grounded != grounded ||
		s.Regressions != regressions || s.Gaps != gaps || s.Calls != calls || s.Retries != retries || s.Failures != errors || s.HTTP429 != rates ||
		s.Supplements != supplements || run.Sessions != len(seen)-priorSessions || s.Receipts == nil || *s.Receipts != 0 || s.Repairs == nil || *s.Repairs != 0 || s.Met == nil || *s.Met != met {
		t.Fatal("M16 blind totals or target attainment changed")
	}
}
