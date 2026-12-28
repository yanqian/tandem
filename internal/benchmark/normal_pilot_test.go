package benchmark

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type normalDevelopmentRow struct {
	ID, Workload, Difficulty string
	Elapsed                  *int64 `json:"elapsed_ms"`
	Queue                    *int64 `json:"queue_ms"`
	Verified                 bool
	Candidates               int
}

type normalBlindRow struct {
	ID, Expected, Actual string
	Reason               bool `json:"reason_confirmed"`
}

type normalAttempt struct {
	Step, Outcome string
	Number        int
}

type normalTrial struct {
	Registration struct {
		ID, Model, Base, Tree string
		Contract              string `json:"contract_sha256"`
	}
	Runtime   string `json:"runtime_sha256"`
	GradeHash string `json:"grade_sha256"`
	Timing    struct {
		ID, State     string
		Observed      int64  `json:"observed_ms"`
		FullAttempts  int    `json:"full_attempts"`
		Overlap       int64  `json:"queue_overlap_ms"`
		Changed       bool   `json:"policy_changed"`
		Confirmed     int64  `json:"confirmed_ms"`
		Claimed       *int64 `json:"claimed_ms"`
		Delivered     *int64 `json:"delivered_ms"`
		Queue         int64  `json:"queue_ms"`
		Total         int64  `json:"total_ms"`
		Under300      *bool  `json:"under_300s"`
		Candidates    int
		ModelAttempts int `json:"model_attempts"`
		Attempts      []normalAttempt
	}
	Receipt *struct {
		Revision  string
		Delivered int64 `json:"delivered_ms"`
	}
	Grading struct {
		Revision, Verdict string
		Matched, Total    int
		Executed          *int   `json:"executed"`
		Freeze            string `json:"freeze_sha256"`
		Suite             string `json:"suite_sha256"`
		Tool              string `json:"tool_sha256"`
	}
	Sessions int `json:"unique_sessions"`
	Calls    []struct {
		normalAttempt
		Thread  string `json:"thread_sha256"`
		HTTP429 int    `json:"http429"`
	} `json:"provider_attempts"`
}

func (trial normalTrial) check(t *testing.T, row normalDevelopmentRow, registeredChecks int) {
	t.Helper()
	time := trial.Timing
	if row.ID != time.ID || trial.Registration.ID != row.ID || trial.Registration.Model != "gpt-6.2-astra" ||
		row.Difficulty != "Normal" || row.Workload != "isolated" || row.Candidates != time.Candidates || time.Confirmed <= 0 {
		t.Fatalf("%s: inconsistent registration, workload, candidate count or confirmation", row.ID)
	}
	if time.Claimed != nil {
		if row.Queue == nil || *row.Queue != *time.Claimed-time.Confirmed || time.Queue != *row.Queue {
			t.Fatalf("%s: queue time disagrees with confirmation and claim", row.ID)
		}
	} else if row.Queue != nil {
		t.Fatalf("%s: queue duration for unclaimed trial", row.ID)
	}
	grade := trial.Grading
	verified := grade.Verdict == "PASS"
	if row.Verified != verified || grade.Matched < 0 || grade.Matched > grade.Total || grade.Total > registeredChecks {
		t.Fatalf("%s: independent grading disagrees with observations", row.ID)
	}
	if trial.Receipt == nil {
		if time.State == "delivered" || time.Delivered != nil || row.Elapsed != nil || time.Under300 != nil || verified {
			t.Fatalf("%s: no receipt for claimed delivery or elapsed time", row.ID)
		}
	} else {
		receipt := trial.Receipt
		revision, err := hex.DecodeString(receipt.Revision)
		if err != nil || len(revision) != 20 || time.State != "delivered" || time.Claimed == nil ||
			time.Delivered == nil || *time.Delivered != receipt.Delivered || receipt.Delivered < *time.Claimed ||
			time.Total != receipt.Delivered-time.Confirmed || time.Under300 == nil || *time.Under300 != (time.Total < 300000) {
			t.Fatalf("%s: receipt or delivery clock mismatch", row.ID)
		}
		if verified && (grade.Revision != receipt.Revision || grade.Matched != registeredChecks ||
			row.Elapsed == nil || *row.Elapsed != time.Total) {
			t.Fatalf("%s: passing score requires every frozen check on the exact delivery", row.ID)
		}
		if row.Elapsed != nil && *row.Elapsed != time.Total {
			t.Fatalf("%s: elapsed time does not match receipt", row.ID)
		}
		if grade.Revision != "" && grade.Revision != receipt.Revision {
			t.Fatalf("%s: grader examined a different commit", row.ID)
		}
	}
	// A failed launch can have no thread. Every successful provider call needs
	// a distinct session and an error-free response.
	var selected []normalAttempt
	for _, a := range time.Attempts {
		base, _, _ := strings.Cut(a.Step, ".")
		switch base {
		case "plan", "code", "repair", "review", "reassess", "diagnose", "confirm":
			selected = append(selected, a)
		}
	}
	if len(trial.Calls) != len(selected) || len(selected) != time.ModelAttempts || trial.Sessions > len(selected) {
		t.Fatalf("%s: inconsistent provider attempt count", row.ID)
	}
	successes := 0
	for i, a := range selected {
		c := trial.Calls[i]
		if a != c.normalAttempt || a.Number < 1 || c.HTTP429 < 0 || (a.Outcome == "ok" && c.HTTP429 != 0) {
			t.Fatalf("%s: model attempt %d disagrees with timing or error record", row.ID, i+1)
		}
		if a.Outcome == "ok" {
			successes++
		}
	}
	if trial.Sessions < successes {
		t.Fatalf("%s: fewer distinct sessions than successful calls", row.ID)
	}
}

func TestPublishedNormalPilot(t *testing.T) {
	checkPublishedPilot(t, "m6", map[string]int{"D05": 341, "D08": 101})
}
func TestPublishedAcceptancePilot(t *testing.T) {
	checkPublishedPilot(t, "m7", map[string]int{"D05": 341})
}

func checkPublishedPilot(t *testing.T, milestone string, checks map[string]int) {
	t.Helper()
	read := func(name string, target any) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "..", "docs", "benchmarks", "results", milestone+"-"+name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, target); err != nil {
			t.Fatal(name, err)
		}
		return data
	}
	var batch struct {
		Development []normalDevelopmentRow
		Acceptance  []normalBlindRow
	}
	report, err := Score(bytes.NewReader(read("observations", &batch)))
	if err != nil {
		t.Fatal(err)
	}
	var ledger struct{ Trials []normalTrial }
	var blind struct {
		Matrix     map[string]Row
		Detections int `json:"detections_with_verified_reason"`
		Samples    []struct {
			normalBlindRow
			Task string
		}
	}
	read("development", &ledger)
	read("blind", &blind)
	if blind.Detections != report.Acceptance.Detected || len(blind.Matrix) != len(report.Acceptance.Matrix) {
		t.Fatal("detection count or matrix differs from sealed controls")
	}
	for label, cells := range report.Acceptance.Matrix {
		v, ok := blind.Matrix[label]
		v.Total = v.Pass + v.Reject + v.Inconclusive + v.NoVerdict
		if !ok || v != *cells {
			t.Fatal("matrix differs for", label)
		}
	}
	if len(batch.Development) != len(checks) || len(ledger.Trials) != len(checks) || len(batch.Acceptance) != 6 ||
		len(blind.Samples) != 6 || len(report.Development) != 1 || report.Acceptance.Total != 6 {
		t.Fatal("wrong number of independent development trials or blind controls")
	}

	dev := map[string]normalDevelopmentRow{}
	for _, row := range batch.Development {
		dev[row.ID] = row
	}
	onTime := 0
	for _, trial := range ledger.Trials {
		id := trial.Registration.ID
		row, ok := dev[id]
		if !ok || checks[id] == 0 {
			t.Fatalf("unexpected or repeated development trial %q", id)
		}
		delete(dev, id)
		trial.check(t, row, checks[id])
		if row.Verified && row.Elapsed != nil && *row.Elapsed < 300000 {
			onTime++
		}
	}
	if report.Development[0].Under300 != onTime {
		t.Fatal("incorrect five-minute count")
	}

	rows := map[string]normalBlindRow{}
	for _, row := range batch.Acceptance {
		rows[row.ID] = row
	}
	want := map[[2]string]bool{}
	for _, id := range []string{"D05", "D08"} {
		for _, verdict := range []string{"PASS", "REJECT", "INCONCLUSIVE"} {
			want[[2]string{id, verdict}] = true
		}
	}
	for _, sample := range blind.Samples {
		key := [2]string{sample.Task, sample.Expected}
		row, ok := rows[sample.ID]
		if !ok || !want[key] || row != sample.normalBlindRow {
			t.Fatalf("%s: unexpected blind candidate or disagreement with source verdict", sample.ID)
		}
		delete(rows, sample.ID)
		delete(want, key)
	}
}
