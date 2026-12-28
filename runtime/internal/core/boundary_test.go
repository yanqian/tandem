package core

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBoundaryContract(t *testing.T) {
	const valid = `id: F1
goal: Add
interface: package mathx
constraints: Pure
criteria:
  - {id: A, requirement: Sum}
  - {id: B, requirement: Negative}
depends: [F0]
`
	path := filepath.Join(t.TempDir(), "contract.yaml")
	load := func(doc string) error {
		t.Helper()
		if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadContract(path)
		return err
	}
	if err := load(valid); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{
		"goal: Add": "goal: Add\ngoal: Change", "Add": "42", "Pure": "true",
		"package mathx": "''", "id: B": "id: A", "Negative": "&alias Negative",
		"id: A": "id: A, unknown: x", "Sum": "null", "[F0]": "[F0, F0]",
		"depends: [F0]": "depends: [F1]", "F1": "../F1",
	} {
		if load(strings.Replace(valid, from, to, 1)) == nil {
			t.Errorf("accepted %q in place of %q", to, from)
		}
	}
	for _, doc := range []string{valid + "---\n" + valid, strings.Split(valid, "criteria:")[0], valid + strings.Repeat(" ", 65536)} {
		if load(doc) == nil {
			t.Error("accepted multiple documents, missing criteria or oversized input")
		}
	}
}

func TestBoundaryPolicy(t *testing.T) {
	for _, path := range []string{"../x.go", "go.mod", "/x.go", "Tandem_probe_test.go", "SUM.go", "only_test.go"} {
		p := Policy{Version: 1, Project: "/project", Model: "model", Allow: []string{"sum.go", "new_test.go", path}}
		if path == "only_test.go" {
			p.Allow = p.Allow[1:]
		}
		if p.validate("/project") == nil {
			t.Errorf("accepted %q", p.Allow)
		}
	}
}

func TestBoundaryRoleShape(t *testing.T) {
	for _, raw := range []string{`{"Probe":"x"}`, `{"probe":"x","note":"y"}`, `{}`, `{"probe":null}`, `{"probe":"x"}{}`} {
		if exact([]byte(raw), &plan{}) == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{`{"files":null}`, `{"files":[{"path":"x.go"}]}`, `{"files":[{"path":"x.go","content":"x","extra":1}]}`} {
		if exact([]byte(raw), &proposal{}) == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if _, err := formatProbe("package mathx\nvar TestTandemProbe int"); err == nil {
		t.Error("accepted non-function probe")
	}
}

func TestBoundaryJudgment(t *testing.T) {
	c := Contract{Criteria: []Criterion{{"A", "Sum"}, {"B", "Negative"}}}
	const pass = `{"verdict":"PASS","code":"PASS","tests":"PASS","rationale":"observed","supplement":"","criteria":[{"id":"A","decision":"PASS","evidence":"TestTandemProbe/A checked Sum(2,3)=5"},{"id":"B","decision":"PASS","evidence":"TestTandemProbe/B checked Sum(2,-3)=-1"}]}`
	fresh := func() judgment {
		var j judgment
		if err := exact([]byte(pass), &j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	j := fresh()
	if err := j.validate(c); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*judgment){
		"missing":               func(j *judgment) { j.Criteria = j.Criteria[:1] },
		"duplicate":             func(j *judgment) { j.Criteria[1].ID = "A" },
		"unknown":               func(j *judgment) { j.Criteria[0].ID = "Z" },
		"no evidence":           func(j *judgment) { j.Criteria[1].Evidence = " " },
		"unknown decision":      func(j *judgment) { j.Criteria[0].Decision = "ok" },
		"failed code":           func(j *judgment) { j.Code = "REJECT" },
		"uncertain tests":       func(j *judgment) { j.Tests = "INCONCLUSIVE" },
		"failed criterion":      func(j *judgment) { j.Criteria[1].Decision = "REJECT" },
		"supplement after pass": func(j *judgment) { j.Supplement = "extra" },
	} {
		j := fresh()
		change(&j)
		if j.validate(c) == nil {
			t.Errorf("accepted %s", name)
		}
	}
	j.Tests, j.Verdict = "INCONCLUSIVE", "INCONCLUSIVE"
	if err := j.validate(c); err != nil {
		t.Fatal(err)
	}
	j.Code = "REJECT"
	if j.validate(c) == nil {
		t.Error("inconclusive masked rejection")
	}
	j.Verdict = "REJECT"
	if err := j.validate(c); err != nil {
		t.Fatal(err)
	}
}

func TestBoundaryCandidate(t *testing.T) {
	base := map[string]string{"sum.go": "package mathx\n", "old_test.go": "package mathx\n// preserve\n"}
	before := maps.Clone(base)
	allow := []string{"sum.go", "old_test.go", "new_test.go"}
	const impl = "package mathx\nfunc Sum(a,b int)int{return a+b}"
	const test = `package mathx
import "testing"
func TestSum(t *testing.T){ if Sum(1,2)!=3 { t.Fatal("sum") } }`
	change := func(path, src string) (map[string]string, error) {
		var p proposal
		if err := exact(encode(obj{"files": []obj{{"path": "sum.go", "content": impl}, {"path": path, "content": src}}}), &p); err != nil {
			t.Fatal(err)
		}
		return candidate(p, base, allow)
	}
	next, err := change("new_test.go", test)
	if err != nil || next["old_test.go"] != base["old_test.go"] {
		t.Fatalf("valid proposal lost baseline tests: %v", err)
	}
	for _, path := range []string{"old_test.go", "other_test.go", "../new_test.go", "sum.go", "go.mod"} {
		if _, err := change(path, test); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	for _, src := range []string{"package mathx", "bad Go", test + strings.Repeat(" ", 128<<10)} {
		if _, err := change("new_test.go", src); err == nil {
			t.Error("accepted missing, malformed or oversized test")
		}
	}
	if !maps.Equal(base, before) {
		t.Error("candidate mutated baseline")
	}
}
