package benchmark

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Recompute the three runner inputs from the published hashes. All must
// use the original M6 candidate, including the successful corrected suite.
func TestPublishedProbeReplay(t *testing.T) {
	read := func(name string, v any) {
		t.Helper()
		src, err := os.ReadFile(filepath.Join("..", "..", "docs", "benchmarks", "results", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(src, v); err != nil {
			t.Fatal(err)
		}
	}
	var original struct {
		Candidate string `json:"candidate_sha256"`
		Full      string `json:"full_input_sha256"`
	}
	var replay struct {
		Candidate    string `json:"candidate_sha256"`
		Original     string `json:"source_probe_sha256"`
		Revised      string `json:"corrected_probe_sha256"`
		Milliseconds int    `json:"assessment_ms"`
		Receipts     *int   `json:"delivery_receipts"`
		Calls        int    `json:"model_calls"`
		Threads      int    `json:"distinct_threads"`
		ReadOnly     bool   `json:"readonly"`
		Verdict      string
		Trace        []struct {
			Step, Status, Observed string
			MS                     int
			Derived                string `json:"derived_verdict"`
			Probe                  string `json:"probe_sha256"`
			Input                  string `json:"input_sha256"`
		}
	}
	read("m6-d05-postmortem", &original)
	read("m7-d05-replay", &replay)
	if replay.Candidate != original.Candidate || replay.Revised == replay.Original || replay.Receipts == nil || *replay.Receipts != 0 || !replay.ReadOnly || replay.Threads != 3 || replay.Calls != 3 {
		t.Fatal("unbound replay or cross-role thread reuse")
	}
	steps := []string{"full", "private", "diagnose", "confirm", "corrected", "review"}
	if len(replay.Trace) != len(steps) {
		t.Fatal("missing replay steps")
	}
	total := 0
	for i, step := range replay.Trace {
		if step.Step != steps[i] || step.Status != "ok" || step.MS < 0 {
			t.Fatal(step)
		}
		total += step.MS
		var probe, result string
		switch step.Step {
		case "full":
			if step.Input != original.Full {
				t.Fatal("different Full")
			}
			probe, result = fmt.Sprintf("%x", sha256.Sum256(nil)), "PASS"
		case "private":
			probe, result = replay.Original, "FAIL"
		case "corrected":
			probe, result = replay.Revised, "PASS"
		case "review":
			if step.Derived != replay.Verdict || step.Derived != "PASS" {
				t.Fatal("different derived decision")
			}
			continue
		default:
			continue
		}
		input, err := json.Marshal(map[string]string{"candidate": replay.Candidate, "probe": probe, "runner": "go-v1"})
		if err != nil || step.Probe != probe || step.Observed != result || step.Input != fmt.Sprintf("%x", sha256.Sum256(input)) {
			t.Fatal(step.Step, "replay binding mismatch")
		}
	}
	if total > replay.Milliseconds {
		t.Fatal("missing assessment time")
	}
}
