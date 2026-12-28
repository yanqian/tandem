package benchmark

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"testing"
)

// This second, model-free run only tests the five missing-input cases.
// Keep it separate from the 30 observations in the scored batch.
func TestM16CollectorRecheck(t *testing.T) {
	const dir = "docs/benchmarks/results/"
	var old struct{ Samples []m14Sample }
	batchJSON(t, dir+"m14-blind.json", &old)
	var registration struct {
		Production string `json:"production_sha256"`
	}
	batchJSON(t, dir+"m16-registration.json", &registration)
	var r struct {
		Old        string `json:"original_production_sha256"`
		Production string `json:"production_sha256"`
		Driver     string `json:"trial_source_sha256"`
		Executable string `json:"binary_sha256"`
		Samples    []struct {
			Task, Verdict string
			ID            string   `json:"original_id"`
			Candidate     string   `json:"candidate_sha256"`
			Plan          string   `json:"plan_sha256"`
			Attempts      string   `json:"attempt_seal"`
			Result        string   `json:"result_seal"`
			Outcome       string   `json:"outcome_sha256"`
			Full          string   `json:"full_sha256"`
			Decision      string   `json:"decision_sha256"`
			Failures      []string `json:"failed_details_sha256"`
			Steps         []string
		}
	}
	batchJSON(t, dir+"m16-recheck.json", &r)
	src, err := os.ReadFile("../../runtime/internal/core/recheck_m16_test.go")
	valid := regexp.MustCompile("^[0-9a-f]{64}$").MatchString
	if err != nil || r.Old != registration.Production || !valid(r.Production) || !valid(r.Executable) || r.Driver != hash256(src) || len(r.Samples) != 5 {
		t.Fatal("unbound recheck")
	}
	gaps := map[string]m14Sample{}
	for _, o := range old.Samples {
		if o.Group == "insufficient" {
			gaps[o.ID] = o
		}
	}
	for _, x := range r.Samples {
		o, exists := gaps[x.ID]
		if !exists || x.Task != o.Task || o.Actual != "NO_VERDICT" || x.Candidate != o.Candidate || x.Plan != o.Plan ||
			x.Verdict != "INCONCLUSIVE" || len(x.Failures) != 2 || !slices.Equal(x.Steps, []string{"preflight", "full", "private", "private", "collection"}) {
			t.Fatal("incomplete or substituted sample", x.ID)
		}
		delete(gaps, x.ID)
		for _, h := range []string{x.Full, x.Result, x.Attempts, x.Outcome, x.Failures[0], x.Failures[1]} {
			if !valid(h) {
				t.Fatal("missing evidence", x.ID)
			}
		}
		// The same filesystem error may have identical bytes in two attempts.
		// Attempt sequence and timestamp are separately bound by the journal.
		want, err := json.Marshal(struct {
			Step     string   `json:"step"`
			Verdict  string   `json:"verdict"`
			Reason   string   `json:"reason"`
			Failures []string `json:"failures"`
		}{"private", "INCONCLUSIVE", "collector_unavailable", x.Failures})
		if err != nil || hash256(want) != x.Decision {
			t.Fatal("decision is not bound to both failures", x.ID)
		}
	}
	if len(gaps) > 0 {
		t.Fatal("omitted gap")
	}
}
