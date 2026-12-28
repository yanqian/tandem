package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tandem.local/runtime/internal/gocheck"
)

const typedExample = `id: Search
goal: Search
interface: GET /search
constraints:
  - id: KeepStatus
    requirement: Preserve GET /status.
  - id: Offline
    requirement: No new modules.
criteria:
  - id: Format
    requirement: Return a JSON list.
depends: []
files: [app.go, search_test.go]
`

func TestObligationInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contract.yaml")
	load := func(raw string) (Contract, error) {
		t.Helper()
		must(t, os.WriteFile(path, []byte(raw), 0600))
		return LoadContract(path)
	}
	c, err := load(typedExample)
	must(t, err)
	expected := []Criterion{{"KeepStatus", "Preserve GET /status."}, {"Offline", "No new modules."}}
	if !slices.Equal(c.obligations(), expected) || len(c.Criteria) != 1 {
		t.Fatal(c)
	}
	var replay Contract
	must(t, json.Unmarshal(encode(c), &replay))
	must(t, replay.validate())
	replay.Engineering[0].Requirement = "anything"
	if replay.validate() == nil {
		t.Fatal("unbound copy of engineering requirements")
	}
	for _, bad := range [][2]string{
		{"KeepStatus", "Format"}, {"KeepStatus", "Search"}, {"KeepStatus", "Offline"}, {"KeepStatus", "Danger!"}, {"KeepStatus", ""},
		{"No new modules.", "' '"}, {"No new modules.", "No new modules.\n    injected: new"}, {"No new modules.", "42"},
		{"KeepStatus", "&ref abc"}, {"- id: Offline", "- id: Offline\n    id: Other"}, {"goal: Search", "unexpected: true"},
		{"depends: []", "depends: []\n---\nextra: ignored"},
	} {
		if _, err := load(strings.Replace(typedExample, bad[0], bad[1], 1)); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	legacy := Contract{ID: "EC01", Criteria: []Criterion{{"EC03", "size"}}, Constraints: "Edit app.go and v1.2 only.\nPreserve GET /status. 保留既有行为。禁止新增依赖"}
	if got := legacy.obligations(); !slices.Equal(got, []Criterion{{"EC02", "Edit app.go and v1.2 only."}, {"EC04", "Preserve GET /status."}, {"EC05", "保留既有行为。"}, {"EC06", "禁止新增依赖"}}) {
		t.Fatal(got)
	}
	if bytes.Contains(encode(legacy), []byte("engineering")) {
		t.Fatal("legacy evidence bytes changed")
	}
}

func TestObligationProjection(t *testing.T) {
	c := Contract{ID: "Search", Constraints: "Keep /status. Preserve /version. Do not add modules.", Criteria: []Criterion{{"Format", "Return results."}}}
	s := snapshot{ObligationVersion: 1, Contract: c, Policy: Policy{Allow: []string{"app.go", "app_test.go"}}}
	base := map[string]string{
		"main.go": `package main
func routes() { m.HandleFunc("GET /status", ready); m.HandleFunc("GET /version", version); m.HandleFunc("GET /search", search) }`,
		"app.go": `package main
func ready(){ respond(200) }`,
	}
	files := map[string]string{"main.go": base["main.go"], "app.go": `package main
func ready(){
 respond(205)
}
func version(){ respond(204) }
func search(){ respond(201) }
`}
	var j judgment
	must(t, json.Unmarshal([]byte(`{"verdict":"REJECT","code":"REJECT","tests":"PASS","criteria":[{"id":"Format","decision":"PASS","evidence":"private-log"}],"rationale":"private-rationale"}`), &j))
	f := finding{"wrong_status", "EC01", "app.go", "respond(205)"}
	example, err := f.project(s, j, base, files)
	must(t, err)
	if example != (counterexample{"EC01", "Keep /status.", "wrong_status", "app.go", 3}) || strings.Contains(string(encode(example)), "private") {
		t.Fatal(example)
	}
	deny := func(f finding) {
		t.Helper()
		if _, err := f.project(s, j, base, files); err == nil {
			t.Fatal("wrong target accepted", f)
		}
	}
	for _, id := range []string{"", "Search", "Format", "EC00", "EC02", "EC03", "unknown"} {
		bad := f
		bad.Criterion = id
		deny(bad)
	}
	bad := f
	bad.Source = "func search(){ respond(201) }"
	deny(bad)
	bad = f
	bad.Source = "private-log"
	deny(bad)
	bad = f
	bad.Source = "}"
	files["app.go"] += "func another(){\n}\n"
	deny(bad)
	bad = f
	bad.File = "main.go"
	deny(bad)
	bad = f
	bad.Kind = "weak_assertion"
	deny(bad)
	j.Code = "PASS"
	deny(f)
	j.Code = "REJECT"
	j.Criteria[0].Decision = "REJECT"
	bad = f
	bad.Criterion = "Format"
	deny(bad)
	bad.Source = "func search(){ respond(201) }"
	if _, err = bad.project(s, j, base, files); err != nil {
		t.Fatal(err)
	}
	s.ObligationVersion = 0
	deny(f)
}

// Keep functional criteria green and reject only an engineering violation.
// Neither its private rationale nor raw observation may reach the repair.
type engineeringRoles struct {
	*scripted
	badID    bool
	repaired bool
}

func (a *engineeringRoles) Call(ctx context.Context, req, schema []byte) ([]byte, []byte, error) {
	var m struct {
		Role      string
		Materials struct {
			Engineering []Criterion      `json:"engineering_constraints"`
			Issues      []counterexample `json:"counterexamples"`
		}
	}
	if err := json.Unmarshal(req, &m); err != nil {
		return nil, nil, err
	}
	switch m.Role {
	case "review", "review.1":
		if len(m.Materials.Engineering) != 1 || m.Materials.Engineering[0].ID != "Stable" || !bytes.Contains(schema, []byte(`"Stable"`)) {
			return nil, nil, errors.New("missing engineering reference")
		}
		code, f := "PASS", finding{Kind: "none"}
		if m.Role == "review" {
			code = "REJECT"
			f = finding{"wrong_value", "Stable", "app.go", `func Version() string { return "One" }`}
			if a.badID {
				f.Criterion = "A"
			}
		}
		return encode(obj{"code": code, "tests": "PASS", "criteria": []obj{{"id": "A", "decision": "PASS", "evidence": "TestTandemProbe/A checked version"}}, "rationale": "private-reason", "supplement": "", "finding": f}), nil, nil
	case "repair.1":
		x := m.Materials.Issues
		if len(x) != 1 || x[0] != (counterexample{"Stable", "Keep version lower case.", "wrong_value", "app.go", 3}) {
			return nil, nil, errors.New("incorrect engineering projection")
		}
		for _, marker := range []string{"private-reason", "private-observation", "private-witness", "TestTandemProbe"} {
			if bytes.Contains(req, []byte(marker)) {
				return nil, nil, errors.New("private disclosure")
			}
		}
		a.repaired = true
		return encode(proposal{[]change{{"app.go", "package main\nfunc Version() string {return \"one\"}"}}}), nil, nil
	default:
		return a.scripted.Call(ctx, req, schema)
	}
}
func (a *engineeringRoles) Run(ctx context.Context, files map[string]string, probe string) (string, error) {
	if probe == "" && strings.Contains(files["app.go"], `"One"`) {
		return "private-observation\n--- FAIL: TestVersion (0.01s)\nFAIL\n", gocheck.ErrTestFailure
	}
	return a.scripted.Run(ctx, files, probe)
}
func TestObligationDeliveryAndReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, bad := range []bool{true, false} {
		a := &engineeringRoles{scripted: &scripted{}, badID: bad}
		e := attach(t, fixture(t), a.scripted)
		e.agent, e.tests = a, a
		c := sample("One")
		c.Engineering = []Criterion{{"Stable", "Keep version lower case."}}
		c.Constraints = constraintText(c.Engineering)
		must(t, e.Add(ctx, c, 0))
		err := e.Work(ctx, true)
		if bad {
			if err == nil || a.repaired || count(t, e, "SELECT count(*) FROM receipts") != 0 {
				t.Fatal("invalid repair projection reached coding or delivery")
			}
			continue
		}
		must(t, err)
		a.mode = "forbid"
		must(t, e.Verify(ctx))
		if !a.repaired || count(t, e, "SELECT count(*) FROM receipts") != 1 || count(t, e, "SELECT count(*) FROM attempts WHERE step IN ('full','full.1')") != 2 {
			t.Fatal("repair did not requalify")
		}
		_, err = e.db.Exec("UPDATE results SET value='changed' WHERE step='review'")
		must(t, err)
		if e.Verify(ctx) == nil {
			t.Fatal("altered engineering finding accepted")
		}
	}
}
