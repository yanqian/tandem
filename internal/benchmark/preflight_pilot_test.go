package benchmark

import (
	"encoding/hex"
	"testing"
)

// A new D15 confirmation is a regression run. Never substitute its elapsed
// time for the blocked M8 observation or combine it with acceptance replay.
func TestPreflightPilot(t *testing.T) {
	const dir = "docs/benchmarks/results/"
	var old normalBatch
	var reg struct {
		normalBatch
		Audit   string `json:"scorer_sha256"`
		Judge   string `json:"comparison_sha256"`
		Version int    `json:"preflight_version"`
	}
	batchJSON(t, "cmd/normalpilot/m8.json", &old)
	public := batchJSON(t, dir+"m9-registration.json", &reg)
	var trial struct {
		Audit   string `json:"audit_sha256"`
		Judge   string `json:"comparison_sha256"`
		Version int    `json:"preflight_version"`
		HTTP429 int    `json:"http429"`

		Task, Model, State, Verdict, Revision, Receipt string
		Total, Matched, Executed, Candidates           int
		Tool                                           string `json:"tool_sha256"`
		Freeze                                         string `json:"freeze_sha256"`
		Previous                                       string `json:"previous_freeze_sha256"`
		Public                                         string `json:"public_sha256"`
		Suite                                          string `json:"suite_sha256"`
		Sessions                                       int    `json:"distinct_sessions"`
		ModelCalls                                     int    `json:"model_calls"`
		Full                                           int    `json:"full_attempts"`
		Confirmed                                      int64  `json:"confirmed_ms"`
		Claimed                                        int64  `json:"claimed_ms"`
		Delivered                                      int64  `json:"delivered_ms"`
		Queue                                          int64  `json:"queue_ms"`
		Elapsed                                        int64  `json:"elapsed_ms"`
		Preflight                                      int64  `json:"probe_preflight_ms"`
		Passed                                         bool   `json:"preflight_passed"`
		OnTime                                         bool   `json:"on_time_correct"`
		ModelTime                                      int64  `json:"model_ms"`
		Verification                                   int64  `json:"verification_ms"`
		Other                                          int64  `json:"other_ms"`
		Repairs                                        int    `json:"probe_import_repairs"`
		Audits                                         int    `json:"import_reviews"`
		Steps                                          []struct {
			Step, Outcome string
			Thread        string `json:"thread_sha256"`
			Elapsed       int64  `json:"elapsed_ms"`
		}
	}
	batchJSON(t, dir+"m9-development.json", &trial)
	if reg.Audit == "" || reg.Audit != trial.Audit || reg.Judge == "" || reg.Judge != trial.Judge || reg.Version != 1 || trial.Version != reg.Version ||
		len(reg.Tasks) != 1 || len(old.Tasks) != 10 || reg.Tasks[0] != old.Tasks[2] || reg.Tasks[0].ID != "D15" || trial.Task != "D15" ||
		reg.Tree != old.Tree || reg.Binary == old.Binary || trial.Tool != reg.Binary || trial.Public != hash256(public) ||
		trial.Freeze != reg.Freeze || trial.Previous != old.Freeze || trial.Suite != reg.Tasks[0].Suite || trial.Model != reg.Model || trial.Model != old.Model {
		t.Fatal("D15 trial drifted from the original workload or the registered M9 runtime")
	}
	commit, err := hex.DecodeString(trial.Revision)
	seal, badSeal := hex.DecodeString(trial.Receipt)
	if err != nil || len(commit) != 20 || badSeal != nil || len(seal) != 32 || trial.State != "delivered" || trial.Verdict != "PASS" ||
		trial.Total != 378 || trial.Executed != trial.Total || trial.Matched != trial.Total || !trial.Passed || trial.Repairs != 0 || trial.Audits != 0 || trial.HTTP429 != 0 ||
		trial.Claimed-trial.Confirmed != trial.Queue || trial.Queue < 0 || trial.Other < 0 || trial.Delivered-trial.Confirmed != trial.Elapsed || trial.Elapsed != trial.Queue+trial.ModelTime+trial.Verification+trial.Other ||
		trial.OnTime != (trial.Elapsed < 300000) {
		t.Fatal("unverified receipt, coverage, or elapsed time")
	}
	steps := []string{"plan", "preflight", "code", "full", "private", "review"}
	if len(trial.Steps) != len(steps) || trial.Candidates != 1 || trial.Full != 1 {
		t.Fatal("unexpected attempt count")
	}
	var model, checks int64
	seen := map[string]bool{}
	for i, step := range trial.Steps {
		if step.Step != steps[i] || step.Outcome != "ok" || step.Elapsed < 0 {
			t.Fatal("invalid step", i)
		}
		switch step.Step {
		case "plan", "code", "review":
			if key, err := hex.DecodeString(step.Thread); err != nil || len(key) != 32 || seen[step.Thread] {
				t.Fatal("missing or reused session")
			}
			seen[step.Thread] = true
			model += step.Elapsed
		default:
			if step.Thread != "" {
				t.Fatal("unexpected model call")
			}
			checks += step.Elapsed
		}
	}
	if len(seen) != trial.Sessions || trial.Sessions != trial.ModelCalls || trial.Steps[1].Elapsed != trial.Preflight ||
		trial.Preflight <= 0 || trial.ModelTime != model || trial.Verification != checks {
		t.Fatal("incorrect preflight or role accounting")
	}
}
