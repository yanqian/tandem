package core

import (
	"bytes"
	"context"
	"encoding/json"
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tandem.local/runtime/internal/gocheck"
)

const selfMain = "runtime/cmd/tandem/main.go"
const selfNewTest = "runtime/cmd/tandem/resolve_test.go"
const diagnosticLine = `return nil, diagnostic("repair cannot resolve this regression")`
const selfBaseline = `package main

func (o options) execute(command string) (any, error) {
 switch command {
 case "regression-worker":
  return nil, diagnostic("regression worker stopped, inspect regression-status")
 case "regression-resolve":
  if o.failed {
   return nil, diagnostic("repair cannot resolve this regression")
  }
 }
 return nil, nil
}
`
const selfProbe = `package main
import("testing";"encoding/json";"net/http";"bytes";"os")
func TestTandemProbe(t *testing.T){
 fixture:=func(id string)string{
  b,err:=json.Marshal(map[string]any{"id":id,"goal":"private-witness","interface":"cli","files":[]string{"main.go"},"constraints":"one","criteria":[]map[string]string{{"id":"A","requirement":"x"}}})
  if err!=nil {t.Fatal(err)}
  return string(b)
 }
 t.Run("A",func(t *testing.T){
  invoke:=func(input string)int{
   body,err:=json.Marshal(map[string]any{"args":[]string{"constraints","@input"},"input":input})
   if err!=nil {t.Fatal(err)}
   res,err:=http.Post(os.Getenv("TANDEM_ORIGIN"),"application/json",bytes.NewReader(body))
   if err!=nil {t.Fatal(err)}
   defer res.Body.Close()
   var out struct{ Exit int }
   if err=json.NewDecoder(res.Body).Decode(&out);err!=nil {t.Fatal(err)}
   if input==fixture("X") && out.Exit != 0 {t.Fatal("expected a valid contract")}
   return out.Exit
  }
  invoke(fixture("X"))
  if invoke("[malformed")==0 {t.Fatal("invalid document accepted")}
 })
}`

func TestSelfReviewFixtureBoundary(t *testing.T) {
	c := sample("One")
	src, err := checkedProbe(selfProbe, c)
	must(t, err)
	original := `[]string{"main.go"}`
	fixed := `[]string{"main.go", "main_test.go"}`
	if got := proposedFixture(src, c); got != strings.Replace(src, original, fixed, 1) {
		t.Fatal("expected one insertion")
	}
	for _, alt := range []string{fixed, `[]string{"main_test.go"}`, `[]string{"../main.go"}`, `[]string{"tandem.go"}`, `[]string{name}`, `[]string{}`} {
		if proposedFixture(strings.Replace(src, original, alt, 1), c) != "" {
			t.Fatal(alt)
		}
	}
	for _, pair := range [][2]string{{`"@input"`, `"other"`}, {`"encoding/json"`, `"other/json"`}, {`"files"`, `"paths"`}, {"json.Marshal", "other.Marshal"}, {"out.Exit != 0", "out.Exit == 0"}} {
		if proposedFixture(strings.ReplaceAll(src, pair[0], pair[1]), c) != "" {
			t.Fatal(pair)
		}
	}
	if _, err := decodeFixture(encode(revisionReview{"AMEND", "TestTandemProbe/A"}), c); err == nil {
		t.Fatal("bare citation")
	}
	c.Criteria = append(c.Criteria, Criterion{ID: "AB", Requirement: "keep negative cases"})
	if fixtureEvidence("TestTandemProbe/A TestTandemProbe/AB", c) || !fixtureEvidence("TestTandemProbe/A and TestTandemProbe/AB check the full input", c) {
		t.Fatal("prefix collision in evidence")
	}
	old := snapshot{Policy: Policy{SelfHost: true}}
	if old.validSelfReview(false) || !old.validSelfReview(true) {
		t.Fatal("old protocol allowed for new work")
	}
	old.ReviewVersion, old.ObligationVersion, old.PreflightVersion, old.RepairVersion = 1, 1, 1, 1
	old.SelfReviewVersion = 1
	if !old.validSelfReview(true) || old.validSelfReview(false) {
		t.Fatal("original self-host reviews are replay-only")
	}
	old.SelfReviewVersion = 3
	if old.validSelfReview(true) {
		t.Fatal("unsupported replay")
	}
}

func TestSelfReviewPublicExample(t *testing.T) {
	path := filepath.Join(t.TempDir(), "example.yaml")
	must(t, os.WriteFile(path, []byte(hostInputExample), 0600))
	c, err := LoadContract(path)
	must(t, err)
	if c.ID != "Demo" || len(c.Criteria) != 1 || c.Criteria[0].ID != "Read" || len(c.Files)+len(c.Depends) != 0 ||
		string(encode(c.ConstraintIDs())) != `["Keep"]` {
		t.Fatal("self-host CLI example drift")
	}
	for _, field := range []string{"constraints", "criteria"} {
		var input map[string]any
		must(t, json.Unmarshal([]byte(hostInputExample), &input))
		delete(input, field)
		must(t, os.WriteFile(path, encode(input), 0600))
		if _, err := LoadContract(path); err == nil {
			t.Fatal("missing mandatory field accepted")
		}
	}
}

func TestSelfReviewDiagnosticBoundary(t *testing.T) {
	before, row := diagnosticCase(selfMain, selfBaseline, diagnosticLine)
	if before == "" || row != 9 {
		t.Fatal("method not located", row)
	}
	for _, pair := range [][2]string{{"regression-resolve", "other"}, {"o.failed", "!o.failed"}, {"options", "otherOptions"}, {"this regression", "that regression"}, {diagnosticLine, diagnosticLine + "\n" + diagnosticLine}} {
		if got, _ := diagnosticCase(selfMain, strings.Replace(selfBaseline, pair[0], pair[1], 1), diagnosticLine); got == before {
			t.Fatal(pair)
		}
	}
}

func TestSelfReviewRequiresCommandReturn(t *testing.T) {
	for _, replacement := range []string{"/*\n" + diagnosticLine + "\n*/", "s:=`\n" + diagnosticLine + "\n`;_=s", "f:=func() (any,error) {\n" + diagnosticLine + "\n};_=f"} {
		src := strings.Replace(selfBaseline, diagnosticLine, replacement, 1)
		if clause, _ := diagnosticCase(selfMain, src, diagnosticLine); clause != "" {
			t.Fatal("non-command text accepted")
		}
	}
	nested := strings.Replace(selfBaseline, diagnosticLine, "switch arg {case \"detail\":\n"+diagnosticLine+"\n}", 1)
	outer, _ := diagnosticCase(selfMain, nested, diagnosticLine)
	moved, _ := diagnosticCase(selfMain, strings.Replace(nested, "regression-resolve", "different", 1), diagnosticLine)
	if outer == "" || outer == moved {
		t.Fatal("nested case hid command change")
	}
	if got, _ := diagnosticCase(selfMain, strings.Replace(selfBaseline, "switch command", "switch somethingElse", 1), diagnosticLine); got != "" {
		t.Fatal("different switch")
	}
}

type selfReviewScript struct {
	*scripted
	t                *testing.T
	action, decision string
	failPrivate      bool
	compiled         string
}

func (f *selfReviewScript) CompileProbe(ctx context.Context, src string) (string, error) {
	f.compiled = src
	f.calls = append(f.calls, "compile")
	return f.scripted.CompileProbe(ctx, src)
}
func (f *selfReviewScript) Run(ctx context.Context, files map[string]string, src string) (string, error) {
	if src != "" {
		if src != f.compiled || strings.Contains(src, "main_test.go") != (f.action == "AMEND") {
			f.t.Fatal("wrong frozen private input")
		}
		if f.failPrivate {
			return "=== RUN   TestTandemProbe/A\n--- FAIL: TestTandemProbe/A (0.01s)\nFAIL\n", gocheck.ErrTestFailure
		}
	}
	return f.scripted.Run(ctx, files, src)
}
func (f *selfReviewScript) Call(_ context.Context, request, spec []byte) ([]byte, []byte, error) {
	if f.mode == "forbid" {
		f.t.Fatal("unexpected model during replay")
	}
	var req struct {
		Role         string
		Instructions string
		Materials    struct{ Dispute *diagnosticDispute }
	}
	must(f.t, json.Unmarshal(request, &req))
	f.calls = append(f.calls, req.Role)
	var answer any
	const evidence = "TestTandemProbe/A verifies input use and preserves each negative"
	switch req.Role {
	case "plan":
		if req.Instructions != cliPlan+hostProbeGuidance+hostInputGuidance {
			f.t.Fatal("missing public input and baseline output conventions")
		}
		src := selfProbe
		if f.action == "KEEP" {
			src = strings.Replace(src, `input==fixture("X")`, `input=="another document"`, 1)
			src = strings.Replace(src, `invoke(fixture("X"))`, `if invoke(fixture("X"))==0 {t.Fatal("singleton files accepted")}`, 1)
		}
		answer = plan{src}
	case "fixture":
		if bytes.Contains(request, []byte("candidate")) || !bytes.Contains(request, []byte("main_test.go")) {
			f.t.Fatal("fixture not blind")
		}
		answer = revisionReview{f.action, evidence}
	case "code":
		if bytes.Contains(request, []byte("private-witness")) || bytes.Contains(request, []byte("main_test.go")) {
			f.t.Fatal("private material leaked")
		}
		answer = proposal{[]change{{selfMain, selfBaseline + "\nfunc feature() bool {return true}\n"}, {selfNewTest, "package main\nimport \"testing\"\nfunc TestFeature(t *testing.T){if !feature(){t.Fatal()}}"}}}
	case "review", "reconsider":
		if !bytes.Contains(request, []byte("actual full")) || !bytes.Contains(request, []byte("private-witness")) {
			f.t.Fatal("missing original proof")
		}
		j := obj{"code": "REJECT", "tests": "PASS", "rationale": "claims a suffix was dropped", "supplement": "", "criteria": []obj{{"id": "A", "decision": "PASS", "evidence": evidence}}, "finding": finding{"contract_violation", "EC01", selfMain, diagnosticLine}}
		if f.action == "AMEND" {
			j["fixture_review"] = revisionReview{"PASS", evidence}
		}
		if req.Role == "reconsider" {
			d := req.Materials.Dispute
			if d == nil || d.Rejection.Code != "REJECT" || !strings.Contains(d.Clause, diagnosticLine) || !bytes.Contains(spec, []byte("diagnostic_review")) {
				f.t.Fatal("missing exact dispute")
			}
			j["code"], j["finding"] = "PASS", finding{Kind: "none"}
			if f.decision != "" {
				j["diagnostic_review"] = revisionReview{f.decision, d.Baseline + " " + d.Candidate + " EC01 " + diagnosticLine + " same wording and control flow"}
			}
		}
		answer = j
	default:
		f.t.Fatalf("unexpected role %s", req.Role)
	}
	return encode(answer), []byte("trace-" + req.Role), nil
}

func TestSelfReviewWorkflow(t *testing.T) {
	for _, tc := range []struct {
		name, action, decision string
		failed, delivered      bool
	}{
		{"amended", "AMEND", "PASS", false, true},
		{"intentional negative", "KEEP", "PASS", false, true},
		{"missing adjudication", "AMEND", "", false, false},
		{"unresolved", "AMEND", "INCONCLUSIVE", false, false},
		{"failed private", "AMEND", "PASS", true, false},
		{"uncertain fixture", "INCONCLUSIVE", "PASS", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := fixture(t)
			project, state := filepath.Join(root, "repo"), filepath.Join(root, "station")
			name := filepath.Join(project, selfMain)
			must(t, os.MkdirAll(filepath.Dir(name), 0700))
			base, err := format.Source([]byte(selfBaseline))
			must(t, err)
			must(t, os.WriteFile(name, base, 0600))
			git(t, project, "add", selfMain)
			git(t, project, "commit", "-qm", "baseline diagnostic")
			head := strings.TrimSpace(git(t, project, "rev-parse", "HEAD"))
			must(t, InitProject(project, state, "fixture", []string{selfMain, selfNewTest}, "runtime/cmd/tandem", "check", head, true))
			e, err := Open(project, state)
			must(t, err)
			defer e.Close()
			f := &selfReviewScript{scripted: &scripted{}, t: t, action: tc.action, decision: tc.decision, failPrivate: tc.failed}
			e.agent, e.tests = f, f
			must(t, e.Add(ctx, sample("One"), 0))
			err = e.Work(ctx, true)
			timing, terr := ReadTiming(ctx, project, state, "One")
			must(t, terr)
			if (timing.Delivered != nil) != tc.delivered || (count(t, e, "SELECT count(*) FROM receipts") == 1) != tc.delivered {
				t.Fatal(err, timing.State, f.calls)
			}
			if tc.action == "INCONCLUSIVE" {
				if len(f.calls) != 2 {
					t.Fatal("coded before resolution", f.calls)
				}
				return
			}
			if timing.FullAttempts != 1 || timing.Candidates != 1 {
				t.Fatal("repeated candidate", f.calls)
			}
			if tc.delivered {
				must(t, err)
				if strings.Join(f.calls, ",") != "plan,fixture,compile,code,full,probe,review,reconsider" {
					t.Fatal(f.calls)
				}
				f.mode = "forbid"
				must(t, e.Verify(ctx))
				_, err = e.db.Exec("UPDATE results SET value='{}' WHERE step='reconsider'")
				must(t, err)
				if e.Verify(ctx) == nil {
					t.Fatal("tampered review replayed")
				}
			}
		})
	}
}
