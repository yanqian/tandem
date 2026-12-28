package benchmark

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The public ledger has one row per trial. Replaying the HTTP controls is
// useful for reproducibility, but does not produce more acceptance samples.
func TestD04CalibrationLedger(t *testing.T) {
	dir := filepath.Join("..", "..", "docs", "benchmarks")
	load := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	decode := func(name string, target any) {
		t.Helper()
		if err := json.Unmarshal(load("results/"+name+".json"), target); err != nil {
			t.Fatal(err)
		}
	}
	var reviews struct {
		Contract string `json:"contract_sha256"`
		Trials   []struct {
			Expected       string `json:"expected"`
			Actual         string `json:"model_verdict"`
			Counterexample bool   `json:"cites_counterexample"`
		} `json:"trials"`
	}
	var development struct {
		Contract string `json:"contract_sha256"`
		Elapsed  int64  `json:"elapsed_ms"`
		Queue    int64  `json:"queue_ms"`
		Timeline map[string]struct {
			UTC     time.Time `json:"utc"`
			Elapsed int64     `json:"elapsed_ms"`
		} `json:"timeline"`
		Commit   string `json:"commit"`
		Verdict  string `json:"post_delivery_verdict"`
		Checks   int    `json:"post_delivery_matches"`
		Receipts int    `json:"receipts"`
	}
	decode("d04-acceptance-v1", &reviews)
	decode("d04-e2e-v1", &development)
	hash := fmt.Sprintf("%x", sha256.Sum256(load("D04-pagination.md")))
	if hash != reviews.Contract || hash != development.Contract {
		t.Fatal("D04 v1 contract drift")
	}
	timeline := development.Timeline
	var last time.Time
	var elapsed int64
	for _, event := range []string{"confirmed", "claimed", "planned", "frozen", "checked", "observed", "decided", "prepared", "interrupted", "delivered", "replayed", "rescored"} {
		point, ok := timeline[event]
		if !ok || point.UTC.IsZero() || point.UTC.Before(last) || point.Elapsed < elapsed {
			t.Fatalf("out of order or missing %s", event)
		}
		last, elapsed = point.UTC, point.Elapsed
	}
	if timeline["confirmed"].Elapsed != 0 || timeline["delivered"].Elapsed != development.Elapsed || timeline["claimed"].Elapsed != development.Queue {
		t.Fatal("delivery window mismatch")
	}
	if development.Receipts != 1 || len(development.Commit) != 40 || development.Verdict != "PASS" || development.Checks != 63 {
		t.Fatal("unverified calibration delivery")
	}
	var batch struct {
		Development []struct {
			Elapsed int64 `json:"elapsed_ms"`
			Queue   int64 `json:"queue_ms"`
		} `json:"development"`
		Acceptance []struct {
			Expected string `json:"expected"`
			Actual   string `json:"actual"`
			Reason   bool   `json:"reason_confirmed"`
		} `json:"acceptance"`
	}
	decode("m0-observations-v1", &batch)
	if len(batch.Development) != 1 || batch.Development[0].Elapsed != development.Elapsed || batch.Development[0].Queue != development.Queue || len(batch.Acceptance) != 3 || len(reviews.Trials) != 3 {
		t.Fatal("missing or duplicated sample")
	}
	for i, trial := range reviews.Trials {
		row := batch.Acceptance[i]
		if trial.Expected != row.Expected || trial.Actual != row.Actual || trial.Counterexample != row.Reason {
			t.Fatalf("changed trial %d", i)
		}
	}
	report, err := Score(bytes.NewReader(load("results/m0-observations-v1.json")))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Development) != 1 || report.Development[0].Workload != "isolated" || report.Development[0].Difficulty != "Normal" || report.Development[0].FirstCorrect != 1 || report.Acceptance.Detected != 1 {
		t.Fatalf("wrong score %+v", report)
	}
}

func TestD04Counterexamples(t *testing.T) {
	load := func(name string, target any) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "benchmarks", "results", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, target); err != nil {
			t.Fatal(err)
		}
	}
	var dev struct {
		Binding string `json:"receipt_binding_sha256"`
		Base    string `json:"base"`
	}
	var recovery struct {
		Binding string `json:"receipt_binding_sha256"`
		Checks  []struct {
			Condition string `json:"condition"`
			Blocked   bool   `json:"blocked"`
			Same      bool   `json:"ref_unchanged"`
			New       *int   `json:"new_receipts"`
			Launches  *int   `json:"relaunches"`
		} `json:"checks"`
	}
	var original struct {
		Binding   string `json:"receipt_binding_sha256"`
		Base      string `json:"base"`
		Compiled  bool   `json:"compiled"`
		Exit      int    `json:"exit"`
		Preserved int    `json:"baseline_tests_passed"`
		Failed    int    `json:"new_top_level_failures"`
	}
	load("d04-e2e-v1", &dev)
	load("d04-recovery-v1", &recovery)
	load("d04-sensitivity-v1", &original)
	if len(dev.Binding) != 64 || dev.Binding != recovery.Binding || dev.Binding != original.Binding || dev.Base != original.Base {
		t.Fatal("controls were not bound to the same delivery")
	}
	if !original.Compiled || original.Exit != 1 || original.Preserved != 3 || original.Failed != 1 {
		t.Fatal("new tests should reject original baseline without breaking existing tests")
	}
	want := map[string]bool{"changed_evidence": true, "changed_candidate": true, "divergent_history": true}
	for _, row := range recovery.Checks {
		if !want[row.Condition] || !row.Blocked || !row.Same || row.New == nil || *row.New != 0 || row.Launches == nil || *row.Launches != 0 {
			t.Errorf("invalid recovery control %s", row.Condition)
		}
		delete(want, row.Condition)
	}
	if len(want) > 0 {
		t.Fatal("missing recovery controls", want)
	}
}
