package benchmark

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"testing"
)

// The public extracts allow offline accounting and binding checks. Only the
// private journals and exact Git trees can verify the original receipts.
type pilotDelivery struct {
	ID, Base, Revision string
	Modified           []string
	Receipt            string `json:"receipt_sha256"`
	Start              int64  `json:"confirmed_ms"`
	Claim              int64  `json:"claimed_ms"`
	End                int64  `json:"delivered_ms"`
	Queue              int64  `json:"queue_ms"`
	Model              int64  `json:"model_ms"`
	Verification       int64  `json:"verification_ms"`
	Other              int64  `json:"other_ms"`
	Total              int64  `json:"total_ms"`
	Full               int    `json:"full_attempts"`
	Steps              []struct {
		Step    string
		Ms      int64
		Session string `json:"session_sha256"`
		Hash    string `json:"result_sha256"`
	}
}

func TestDeliveryPilots(t *testing.T) {
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile("../../" + name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	load := func(name string, v any) {
		t.Helper()
		if err := json.Unmarshal(read("docs/benchmarks/results/"+name+".json"), v); err != nil {
			t.Fatal(err)
		}
	}
	sha := func(name string) string { return fmt.Sprintf("%x", sha256.Sum256(read(name))) }
	hash := regexp.MustCompile("^[0-9a-f]{64}$")
	seen := map[string]bool{}
	session := func(id string) {
		t.Helper()
		if !hash.MatchString(id) || seen[id] {
			t.Fatal("missing or reused session")
		}
		seen[id] = true
	}
	check := func(d pilotDelivery) {
		t.Helper()
		want := []string{"plan", "preflight", "code", "full", "private", "review"}
		if len(d.Steps) != len(want) || d.Full != 1 || len(d.Base) != 40 || len(d.Revision) != 40 || !hash.MatchString(d.Receipt) {
			t.Fatal("invalid receipt summary", d.ID)
		}
		var model, tests int64
		for i, s := range d.Steps {
			if s.Step != want[i] || s.Ms <= 0 || !hash.MatchString(s.Hash) {
				t.Fatal("step", s.Step)
			}
			switch s.Step {
			case "plan", "code", "review":
				session(s.Session)
				model += s.Ms
			default:
				tests += s.Ms
				if s.Session != "" {
					t.Fatal("unexpected model step")
				}
			}
		}
		if d.Model != model || d.Verification != tests || d.End-d.Start != d.Total || d.Claim-d.Start != d.Queue ||
			d.Queue+model+tests+d.Other != d.Total || d.Other < 0 || d.Queue < 0 {
			t.Fatal("timing", d.ID)
		}
	}
	var m11 struct {
		Contract string `json:"contract_sha256"`
		Delivery pilotDelivery
		External struct {
			Passed    int  `json:"cli_pass"`
			Total     int  `json:"cli_total"`
			Unchanged bool `json:"workspace_unchanged"`
		}
		Regression struct {
			Revision, State string
			Checks          int
			Before          string `json:"release_before"`
			After           string `json:"release_after"`
			Started         int64  `json:"started_ms"`
		}
	}
	load("m11-selfhost", &m11)
	check(m11.Delivery)
	r := m11.Regression
	if m11.Contract != sha("runtime/examples/inspect.yaml") || m11.Delivery.ID != "Inspect" || r.Revision != m11.Delivery.Revision ||
		r.Started < m11.Delivery.End || r.Checks != 2 || r.State != "passed" || r.Before != "blocked" || r.After != "passed" ||
		m11.External.Passed != 21 || m11.External.Total != 21 || !m11.External.Unchanged {
		t.Fatal("self-hosted delivery")
	}
	var m15 struct {
		Request  string   `json:"request_sha256"`
		Planning []string `json:"planning_sessions_sha256"`
		Before   int      `json:"queue_before"`
		After    int      `json:"queue_after"`
		Replay   int      `json:"queue_after_replay"`
		Accepted int64    `json:"accepted_ms"`
		Preview  struct {
			Approved bool
			ID       string `json:"plan_id"`
			Started  int64  `json:"started_ms"`
			Planning int64  `json:"planning_ms"`
			Features []struct {
				ID             string
				Files, Depends []string
				Criteria       []struct{ ID, Requirement string }
			}
		}
		Deliveries []pilotDelivery
	}
	load("m15-planning", &m15)
	p := m15.Preview
	if m15.Request != sha("docs/benchmarks/M15-request.txt") || len(m15.Planning) != 2 || !p.Approved || !hash.MatchString(p.ID) ||
		m15.Before != 0 || m15.After != 2 || m15.Replay != 2 || len(p.Features) != 2 || len(m15.Deliveries) != 2 ||
		p.Planning <= 0 || p.Started+p.Planning > m15.Accepted {
		t.Fatal("planning record")
	}
	for _, id := range m15.Planning {
		session(id)
	}
	for i, d := range m15.Deliveries {
		check(d)
		f := p.Features[i]
		if f.ID != d.ID || len(f.Depends) != 0 || len(f.Files) != 2 || !slices.Equal(f.Files, d.Modified) || len(f.Criteria) != 4 ||
			d.Start != p.Started || d.Claim < m15.Accepted || i > 0 && (d.Base != m15.Deliveries[i-1].Revision || d.Claim < m15.Deliveries[i-1].End) {
			t.Fatal("delivery chain", d.ID)
		}
	}
	type observation struct {
		Revision, Parent, Verdict string
		Total, Matched            int
		Binary                    string `json:"binary_sha256"`
		Responses                 string `json:"response_digest"`
	}
	type suite struct{ Reports []observation }
	var audit struct {
		Request                          string `json:"request_sha256"`
		Initial, Revision2, Supplemental suite
		Correction                       struct {
			Changes  int `json:"changed_expectations"`
			Requests int `json:"changed_requests"`
		}
	}
	load("m15-external", &audit)
	if audit.Request != m15.Request || len(audit.Initial.Reports) != 2 || len(audit.Revision2.Reports) != 3 || len(audit.Supplemental.Reports) != 2 ||
		audit.Correction.Changes != 1 || audit.Correction.Requests != 0 {
		t.Fatal("incomplete external evidence")
	}
	first, second := audit.Initial.Reports[1], audit.Revision2.Reports[1]
	if first.Verdict != "REJECT" || first.Matched != 435 || first.Total != 436 || first.Revision != second.Revision || !hash.MatchString(first.Binary) || !hash.MatchString(first.Responses) || first.Binary != second.Binary || first.Responses != second.Responses {
		t.Fatal("original grader failure or unchanged observations lost")
	}
	for i, d := range m15.Deliveries {
		x, y := audit.Revision2.Reports[i+1], audit.Supplemental.Reports[i]
		if x.Revision != d.Revision || x.Parent != d.Base || x.Total != 436 || x.Matched != 436 || x.Verdict != "PASS" || y.Revision != d.Revision || y.Total != 1 || y.Matched != 1 || y.Verdict != "PASS" {
			t.Fatal("independent check", d.ID)
		}
	}
	if len(seen) != 11 {
		t.Fatal("session count")
	}
}
