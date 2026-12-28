package benchmark

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func pilotInput() map[string]any {
	rows := []map[string]any{}
	parent := queueBase
	for i, id := range []string{"D01", "D02", "D03"} {
		revision := strings.Repeat(string(rune('a'+i)), 40)
		rows = append(rows, map[string]any{
			"id": id, "confirmed_ms": 1000000 + i*60000, "queue_ms": 1000 + i*60000, "elapsed_ms": 121000 + i*60000,
			"state": "delivered", "revision": revision, "parent": parent, "verdict": "PASS", "matched": 111,
			"candidates": 1, "supplements": 0, "receipt_verified": true,
		})
		parent = revision
	}
	return map[string]any{"version": 1, "baseline": queueBase, "suite_sha256": queueSuite, "jobs": rows}
}
func scored(t *testing.T, v any) (QueueReport, error) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return ScoreQueue(strings.NewReader(string(raw)))
}

func TestPilotUsesAllArrivals(t *testing.T) {
	input := pilotInput()
	r, err := scored(t, input)
	if err != nil || r.PeakPending != 3 || r.PeakQueued != 2 || r.Window != 361000 || r.PerHour != 10800000.0/361000 || r.First != 3 || r.Correct != 3 || *r.Jobs[1].Processing != 120000 {
		t.Fatal(r, err)
	}
	jobs := input["jobs"].([]map[string]any)
	jobs[1]["candidates"] = 2
	jobs[1]["supplements"] = 1
	jobs[2]["verdict"] = "REJECT"
	jobs[2]["matched"] = 110
	r, err = scored(t, input)
	if err != nil || r.Window != 1200000 || r.Correct != 2 || r.First != 1 || r.Supplements != 1 || r.FalseAccepts != 1 || r.PerHour != 6 {
		t.Fatal(r, err)
	}
	for _, j := range jobs[1:] {
		j["revision"], j["parent"], j["receipt_verified"] = "", "", false
		j["verdict"], j["matched"], j["elapsed_ms"] = "INCONCLUSIVE", 0, nil
	}
	jobs[1]["state"] = "blocked"
	jobs[2]["state"], jobs[2]["queue_ms"], jobs[2]["candidates"] = "queued", nil, 0
	r, err = scored(t, input)
	if err != nil || r.First != 1 || r.Unfinished != 2 || r.Blocked != 1 || r.QueuedAtEnd != 1 || r.PerHour != 3 || r.Jobs[1].Processing != nil {
		t.Fatal(r, err)
	}
}

func TestPilotRefusesInconsistentInputs(t *testing.T) {
	for k, v := range map[string]any{
		"id": "D01", "confirmed_ms": 1058999, "queue_ms": 1000, "elapsed_ms": 61000, "state": "active",
		"receipt_verified": false, "matched": 110, "verdict": "UNKNOWN", "parent": queueBase,
		"revision": strings.Repeat("a", 40), "candidates": 0, "supplements": 2, "extra": 1,
	} {
		input := pilotInput()
		input["jobs"].([]map[string]any)[1][k] = v
		if _, err := scored(t, input); err == nil {
			t.Errorf("accepted %s", k)
		}
	}
	v := pilotInput()
	b, _ := json.Marshal(v)
	for _, in := range []string{string(b) + "{}", strings.Replace(string(b), `"version":1`, `"version":1,"version":1`, 1), strings.Replace(string(b), `"matched":111,`, "", 1)} {
		if _, err := ScoreQueue(strings.NewReader(in)); err == nil {
			t.Error("malformed input accepted")
		}
	}
	v["jobs"] = v["jobs"].([]map[string]any)[:2]
	if _, err := scored(t, v); err == nil {
		t.Fatal("missing arrival")
	}
}

// Reconcile the public scoring input with the separately recorded pilot.
// Replaying these numbers is not another live trial.
func TestPublishedQueuePilot(t *testing.T) {
	load := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile("../../docs/benchmarks/results/m4-" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	raw := load("observations")
	report, err := ScoreQueue(bytes.NewReader(raw))
	if err != nil || report.Window != 416521 || report.First != 3 || report.Correct != 3 || report.PeakQueued != 1 || report.PeakPending != 2 {
		t.Fatal(report, err)
	}
	var input struct{ Jobs []json.RawMessage }
	var recorded struct {
		Timing []struct {
			ID        string
			Confirmed int64 `json:"confirmed_ms"`
			Claimed   int64 `json:"claimed_ms"`
			Delivered int64 `json:"delivered_ms"`
			Full      int   `json:"full_attempts"`
			Model     int   `json:"model_attempts"`
		}
		Audit struct {
			Receipts int
			Attempts int `json:"attempts_bound"`
			Jobs     []struct{ ID, Base, Revision string }
		} `json:"independent_audit"`
		Score struct {
			Suite    string `json:"suite_sha256"`
			Verified bool   `json:"receipts_verified"`
			Rows     []struct {
				ID, Parent, Revision, Verdict string
				Matched, Total                int
			}
		} `json:"post_delivery"`
	}
	if json.Unmarshal(raw, &input) != nil || json.Unmarshal(load("queue"), &recorded) != nil ||
		len(recorded.Timing) != 3 || len(recorded.Audit.Jobs) != 3 || len(recorded.Score.Rows) != 3 ||
		recorded.Audit.Receipts != 3 || recorded.Audit.Attempts != 16 || recorded.Score.Suite != queueSuite || !recorded.Score.Verified {
		t.Fatal("incomplete pilot evidence")
	}
	for i, row := range input.Jobs {
		var j sample
		if err := j.decode(row); err != nil {
			t.Fatal(err)
		}
		timing, audit, score := recorded.Timing[i], recorded.Audit.Jobs[i], recorded.Score.Rows[i]
		if timing.ID != j.id || timing.Confirmed != j.confirmation || timing.Claimed-timing.Confirmed != *j.queue ||
			timing.Delivered-timing.Confirmed != *j.elapsed || timing.Full != 1 || timing.Model != [3]int{3, 4, 3}[i] ||
			audit.ID != j.id || audit.Base != j.parent || audit.Revision != j.revision ||
			score.ID != j.id || score.Parent != j.parent || score.Revision != j.revision ||
			score.Verdict != j.verdict || score.Matched != j.matched || score.Total != 111 {
			t.Fatalf("pilot evidence mismatch for %s", j.id)
		}
	}
}
