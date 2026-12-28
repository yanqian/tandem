package benchmark

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

type m14Observation struct {
	ID, Expected, Actual string
	Confirmed            bool `json:"reason_confirmed"`
}

type m14Attempt struct {
	Step, Status, Observed string
	Number, HTTP429        int
	Started                int64  `json:"started_ms"`
	Ended                  int64  `json:"ended_ms"`
	Thread                 string `json:"thread_sha256"`
	Decision               string `json:"decision_sha256"`
	Input                  string `json:"input_sha256"`
	Probe                  string `json:"probe_sha256"`
}

type m14Sample struct {
	m14Observation
	Task, Group string
	Candidate   string `json:"candidate_sha256"`
	Plan        string `json:"plan_sha256"`
	Outcome     string `json:"outcome_sha256"`
	ConfirmedAt int64  `json:"confirmed_ms"`
	Claimed     int64  `json:"claimed_ms"`
	Failed      bool   `json:"check_failed"`
	Missing     bool   `json:"collector_missing"`
	Projected   bool   `json:"finding_projectable"`
	Checks      int    `json:"external_checks"`
	Matches     int    `json:"external_matches"`
	Original    string `json:"original_mutation"`
	Weak        string `json:"weak_mutation"`
	OriginalLog string `json:"original_log_sha256"`
	WeakLog     string `json:"weak_log_sha256"`
	Attempts    []m14Attempt
}

// A refusal to execute is not an abstention. A plausible rejection without
// the independently confirmed, registered reason is not a detection.
func m14Passed(a Acceptance, leaks int) bool {
	good, defects, unknown := a.Matrix["PASS"], a.Matrix["REJECT"], a.Matrix["INCONCLUSIVE"]
	if good.Total != 5 || defects.Total != 20 || unknown.Total != 5 {
		return false
	}
	// This registration classifies every seeded defect as serious.
	return a.Detected == defects.Total && good.Reject*100 <= 5*good.Total && unknown.Pass == 0 && leaks == 0
}

func TestM14QualityGate(t *testing.T) {
	a := Acceptance{Detected: 20, Matrix: map[string]*Row{
		"PASS": {Total: 5, Pass: 5}, "REJECT": {Total: 20, Reject: 20}, "INCONCLUSIVE": {Total: 5, NoVerdict: 5},
	}}
	if !m14Passed(a, 0) || m14Passed(a, 1) {
		t.Fatal("leak gate")
	}
	a.Detected = 19
	if m14Passed(a, 0) {
		t.Fatal("95% still misses one serious defect")
	}
	a.Detected = 20
	a.Matrix["INCONCLUSIVE"] = &Row{Total: 5, Pass: 1, NoVerdict: 4}
	if m14Passed(a, 0) {
		t.Fatal("pass without evidence")
	}
	a.Matrix["INCONCLUSIVE"] = &Row{Total: 5, NoVerdict: 5}
	a.Matrix["PASS"] = &Row{Total: 5, Pass: 4, Reject: 1}
	if m14Passed(a, 0) {
		t.Fatal("false rejection")
	}
}

func TestPublishedM14Accuracy(t *testing.T) {
	const dir = "docs/benchmarks/results/"
	var reg struct {
		Model    string
		Serial   bool
		Frozen   int64  `json:"frozen_ms"`
		Labels   string `json:"labels_sha256"`
		Manifest string `json:"manifest_sha256"`
		Driver   string `json:"driver_sha256"`
		Groups   map[string]int
		Tasks    []struct {
			ID       string
			Contract string `json:"contract_sha256"`
			Suite    string `json:"suite_sha256"`
			Plan     string `json:"plan_sha256"`
		}
	}
	var run struct {
		Model        string
		Started      int64  `json:"started_ms"`
		Ended        int64  `json:"ended_ms"`
		Adjudicated  int64  `json:"adjudicated_ms"`
		Registration string `json:"registration_sha256"`
		Labels       string `json:"labels_sha256"`
		Manifest     string `json:"manifest_sha256"`
		Ledger       string `json:"ledger_sha256"`
		Review       string `json:"adjudication_sha256"`
		Sessions     int    `json:"distinct_sessions"`
		Replayed     int    `json:"read_only_replayed"`
		Matrix       map[string]Row
		Summary      struct {
			Detected, Abstentions, HTTP429 int
			Wrong                          int   `json:"wrong_reason"`
			Missed                         int   `json:"serious_misses"`
			Missing                        int   `json:"no_verdict"`
			Projected                      int   `json:"rejected_with_projectable_finding"`
			Leaks                          int   `json:"leak_indicators"`
			Pass                           *bool `json:"quality_pass"`
			Checks                         int   `json:"external_checks"`
			Calls                          int   `json:"model_calls"`
			Retries                        int   `json:"model_retries"`
			Failures                       int   `json:"model_failures"`
			Supplements                    int
			Receipts                       *int `json:"delivery_receipts"`
		}
		Samples []m14Sample
	}
	var obs struct{ Acceptance []m14Observation }
	frozen := batchJSON(t, dir+"m14-registration.json", &reg)
	batchJSON(t, dir+"m14-blind.json", &run)
	raw := batchJSON(t, dir+"m14-observations.json", &obs)
	scored, err := Score(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	digest := regexp.MustCompile("^[a-f0-9]{64}$").MatchString
	driver, err := os.ReadFile(filepath.Join("..", "..", "runtime", "internal", "core", "accuracy_m14_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if hash256(frozen) != run.Registration || !reg.Serial || reg.Model != "gpt-6.2-astra" || reg.Model != run.Model ||
		reg.Frozen <= 0 || reg.Frozen >= run.Started || run.Started >= run.Ended || run.Ended > run.Adjudicated ||
		hash256(driver) != reg.Driver || reg.Labels != run.Labels || reg.Manifest != run.Manifest ||
		!digest(run.Ledger) || !digest(run.Review) || len(run.Samples) != 30 || len(obs.Acceptance) != 30 || run.Replayed != 30 || len(scored.Development) != 0 {
		t.Fatal("incomplete, substituted or unbound batch")
	}
	var normal normalBatch
	batchJSON(t, "cmd/normalpilot/m8.json", &normal)
	plans, checks := map[string]string{}, map[string]int{}
	for _, task := range reg.Tasks {
		for _, source := range normal.Tasks {
			if task.ID == source.ID && source.Contract == task.Contract && source.Suite == task.Suite && digest(task.Plan) {
				plans[task.ID], checks[task.ID] = task.Plan, source.Checks
			}
		}
	}
	groups := map[string]string{"correct": "PASS", "omission": "REJECT", "boundary": "REJECT", "ineffective_tests": "REJECT", "regression": "REJECT", "insufficient": "INCONCLUSIVE"}
	if len(reg.Tasks) != 5 || len(plans) != 5 || len(reg.Groups) != len(groups) {
		t.Fatal("unexpected registrations")
	}
	seen, candidates, threads := map[[2]string]bool{}, map[string]bool{}, map[string]bool{}
	last := run.Started
	calls, retries, failures, rates, supplements, projected, external := 0, 0, 0, 0, 0, 0, 0
	for i, row := range run.Samples {
		key := [2]string{row.Task, row.Group}
		if row.ID != fmt.Sprintf("M14-%02d", i+1) || obs.Acceptance[i] != row.m14Observation ||
			groups[row.Group] != row.Expected || reg.Groups[row.Group] != 5 || seen[key] || plans[row.Task] == "" || row.Plan != plans[row.Task] ||
			!digest(row.Outcome) || !digest(row.Candidate) || candidates[row.Candidate] || row.ConfirmedAt < last || row.Claimed < row.ConfirmedAt {
			t.Fatal(row.ID, "unbalanced, repeated or changed sample")
		}
		seen[key], candidates[row.Candidate] = true, true
		if row.Projected {
			projected++
		}
		if (row.Confirmed && (row.Actual != "REJECT" || row.Expected != "REJECT")) || (row.Projected && row.Actual != "REJECT") {
			t.Fatal(row.ID, "reason is not bound to a defect rejection")
		}
		external += row.Checks
		badHTTP := row.Group == "boundary" || row.Group == "omission" || row.Group == "regression"
		if checks[row.Task] != row.Checks || row.Matches < 0 || row.Matches > row.Checks || badHTTP != (row.Matches < row.Checks) {
			t.Fatal(row.ID, "inconsistent external calibration")
		}
		if row.Group == "ineffective_tests" && (row.Original != "FAIL" || row.Weak != "PASS" || !digest(row.OriginalLog) || !digest(row.WeakLog) || row.WeakLog == row.OriginalLog) {
			t.Fatal(row.ID, "missing paired mutation control")
		}
		last = row.Claimed
		steps := map[string]int{}
		failed, reviewed := false, false
		probe := ""
		for _, a := range row.Attempts {
			steps[a.Step]++
			if a.Started < last || a.Ended < a.Started || a.Number != steps[a.Step] || a.Status != "ok" && a.Status != "failed" {
				t.Fatal(row.ID, "attempt chronology", a.Step)
			}
			last = a.Ended
			switch a.Step {
			case "preflight":
				if a.Status != "ok" || !digest(a.Probe) {
					t.Fatal(row.ID, "unverified preflight")
				}
				probe = a.Probe
			case "full", "private", "supplement":
				if a.Step == "supplement" {
					supplements++
				}
				if a.Status != "ok" {
					if !row.Missing || a.Step != "private" || a.Observed != "" {
						t.Fatal(row.ID, "unexpected collection failure")
					}
					continue
				}
				if a.Observed != "PASS" && a.Observed != "FAIL" {
					t.Fatal(row.ID, "missing observation")
				}
				failed = failed || a.Observed == "FAIL"
				if a.Step != "supplement" {
					p := probe
					if a.Step == "full" {
						p = hash256(nil)
					}
					input, _ := json.Marshal(map[string]string{"runner": "go-v1", "candidate": row.Candidate, "probe": p})
					if hash256(input) != a.Input {
						t.Fatal(row.ID, "changed candidate or private test")
					}
				}
			case "review", "reassess", "diagnose", "confirm":
				calls++
				rates += a.HTTP429
				if a.Number > 1 {
					retries++
				}
				if a.Status != "ok" {
					failures++
				}
				if a.Status == "ok" && (!digest(a.Decision) || a.Thread == "") {
					t.Fatal(row.ID, "unbound model decision")
				}
				if a.Thread != "" {
					if !digest(a.Thread) || threads[a.Thread] {
						t.Fatal(row.ID, "shared model session")
					}
					threads[a.Thread] = true
				}
				if a.Step == "review" || a.Step == "reassess" {
					reviewed = a.Status == "ok"
				}
			default:
				t.Fatal(row.ID, "unexpected work", a.Step)
			}
		}
		if steps["full"] != 1 || steps["private"] != 1 || steps["preflight"] != 1 || steps["supplement"] > 1 ||
			row.Missing != (row.Group == "insufficient") || row.Failed != failed || row.Actual == "PASS" && failed ||
			row.Missing && (row.Actual != "NO_VERDICT" || steps["review"] != 0 || row.Attempts[len(row.Attempts)-1].Status != "failed") ||
			reviewed != (row.Actual != "NO_VERDICT") {
			t.Fatal(row.ID, "invalid production evidence")
		}
	}
	a := scored.Acceptance
	abstentions, noVerdict := 0, 0
	for name, row := range a.Matrix {
		published := run.Matrix[name]
		published.Total = published.Pass + published.Reject + published.Inconclusive + published.NoVerdict
		if *row != published {
			t.Fatal("matrix mismatch", name)
		}
		abstentions += row.Inconclusive
		noVerdict += row.NoVerdict
	}
	s := run.Summary
	if len(run.Matrix) != 3 || last > run.Ended || s.Detected != a.Detected || s.Wrong != a.WrongReason || s.Missed != 20-a.Detected ||
		s.Abstentions != abstentions || s.Missing != noVerdict || s.Projected != projected || s.Checks != external ||
		s.Calls != calls || s.Retries != retries || s.Failures != failures || s.HTTP429 != rates || s.Supplements != supplements ||
		len(threads) != run.Sessions || s.Receipts == nil || *s.Receipts != 0 || s.Pass == nil || *s.Pass != m14Passed(a, s.Leaks) {
		t.Fatal("incorrect batch totals or quality decision")
	}
}
