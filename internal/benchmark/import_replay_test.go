package benchmark

import (
	"encoding/json"
	"testing"
)

// Validate the published D15 assessment separately from M8 delivery accounting.
func TestPublishedImportReplay(t *testing.T) {
	const dir = "docs/benchmarks/results/"
	type row = map[string]any
	var original, history, replay row
	source := batchJSON(t, dir+"m8-d15-postmortem.json", &original)
	batchJSON(t, dir+"m9-history.json", &history)
	batchJSON(t, dir+"m9-d15-replay.json", &replay)
	expect := func(name string, got, want row) {
		t.Helper()
		for key, value := range want {
			if actual, ok := got[key]; !ok || actual != value {
				t.Fatalf("%s %s: got %v, want %v", name, key, actual, value)
			}
		}
	}
	expect("original", original, row{"task": "D15", "original_state": "blocked", "receipt": nil, "private_input_recorded": false,
		"private_compile_failure_reproduced": true, "verdict": "PASS", "matched": 378.0, "total": 378.0})
	expect("history", history, row{"version": 1.0, "phase": "historical_replay", "readonly": true, "unchanged": true, "issued_receipts": 0.0, "model_calls": 0.0,
		"delivered_projects": 17.0, "verified_receipts": 21.0, "m8_verified_receipts": 9.0, "incomplete_m3_rejected": 1.0, "blocked_m8_reconstructed": 1.0,
		"old_m8_step_boundary": "private", "old_m8_state": "blocked", "old_m8_receipts": 0.0, "production_sha256": replay["production_sha256"]})
	expect("replay", replay, row{"version": 1.0, "phase": "acceptance_replay", "task": "D15", "model": "gpt-6.2-astra", "source_postmortem_sha256": hash256(source),
		"original_state": "blocked", "original_state_unchanged": true, "private_input_recorded": false, "original_diagnostic_reproduced": true,
		"original_attempt_head_sha256": original["attempt_head_sha256"], "original_full_input_sha256": original["full_input_sha256"],
		"import_only": true, "probe_body_unchanged": true, "probe_import_repairs": 1.0, "compile_calls": 2.0, "full_attempts": 1.0, "private_attempts": 1.0,
		"criteria_passed": 4.0, "criteria_total": 4.0, "code": "PASS", "tests": "PASS", "import_review": "PASS", "verdict": "PASS",
		"model_calls": 1.0, "fresh_review_session": true, "distinct_threads": 1.0, "observed_429": 0.0,
		"readonly": true, "readonly_new_calls": 0.0, "readonly_new_checks": 0.0, "delivery_receipts": 0.0, "receipt": nil})
	expect("binding", replay, row{"baseline": original["baseline"], "candidate_sha256": original["candidate_sha256"],
		"source_probe_sha256": original["source_probe_sha256"], "private_failure_sha256": original["private_failure_sha256"]})
	trace, _ := replay["trace"].([]any)
	revised, _ := replay["corrected_probe_sha256"].(string)
	if len(trace) != 4 || len(revised) != 64 || revised == original["source_probe_sha256"] {
		t.Fatal("incomplete trace or unchanged probe")
	}
	digest := func(v any) string {
		data, _ := json.Marshal(v) // Only decoded JSON and primitive values enter these records.
		return hash256(data)
	}
	empty := hash256(nil)
	checkInput := func(probe string) string {
		return digest(row{"candidate": original["candidate_sha256"], "probe": probe, "runner": "go-v1"})
	}
	expect("original", original, row{"full_input_sha256": checkInput(empty)})
	preflight := digest(row{"runner": "go-test-compile-v1", "probe": original["source_probe_sha256"]})
	steps := []row{
		{"step": "preflight", "first_compile": "FAIL", "second_compile": "PASS", "observed": "PASS", "input_sha256": preflight, "ms": replay["probe_preflight_ms"], "event_sha256": empty},
		{"step": "full", "probe_sha256": empty, "input_sha256": checkInput(empty), "observed": "PASS", "event_sha256": empty},
		{"step": "private", "probe_sha256": revised, "input_sha256": checkInput(revised), "observed": "PASS", "event_sha256": empty},
		{"step": "review", "http429": 0.0, "seal": replay["result_head"]},
	}
	type record struct{ Previous, Step, Input, Output, Events, Attempt any }
	var previous any
	var total float64
	for i, want := range steps {
		name := want["step"].(string)
		step, _ := trace[i].(row)
		want["n"], want["status"] = 1.0, "ok"
		expect(name, step, want)
		ms, _ := step["ms"].(float64)
		if ms <= 0 || name == "review" && step["event_sha256"] == empty {
			t.Fatal("missing execution evidence", name)
		}
		total += ms
		if i > 0 {
			// The preflight seed includes the private snapshot. Recompute every link after it.
			seal := digest(record{previous, name, step["input_sha256"], step["value_sha256"], step["event_sha256"], 1})
			expect(name, step, row{"seal": seal})
		}
		previous = step["seal"]
	}
	if elapsed, _ := replay["assessment_ms"].(float64); elapsed < total {
		t.Fatal("missing assessment time")
	}
}
