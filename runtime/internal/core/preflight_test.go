package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"tandem.local/runtime/internal/gocheck"
)

const unusedProbe = `package main
import (
 "strings"
 "testing"
)
func TestTandemProbe(t *testing.T) {
 t.Run("A", func(t *testing.T){t.Log("private-witness")})
}`

func diagnostic(src, token, msg string) string {
	at := strings.Index(src, token)
	return fmt.Sprintf("./tandem_probe_test.go:%d:%d: %s\n", strings.Count(src[:at], "\n")+1, at-strings.LastIndex(src[:at], "\n"), msg)
}
func unusedDiagnostic(src string) string {
	return diagnostic(src, `"strings"`, `"strings" imported and not used`)
}

func TestPreflightDiagnostics(t *testing.T) {
	c := sample("One")
	probe := func(src string) string { p, err := checkedProbe(src, c); must(t, err); return p }
	original := probe(unusedProbe)
	line := unusedDiagnostic(original)
	log := compileHeader + line
	fixed, err := repairImports(original, log, c)
	must(t, err)
	if strings.Contains(fixed, `"strings"`) || !strings.HasSuffix(fixed, original[strings.Index(original, "func Test"):]) {
		t.Fatal(fixed)
	}
	ev := compileEvidence{original, log, fixed, gocheck.ProbeCompileCommand}
	_, err = decodePreflight(encode(ev), c)
	must(t, err)
	for _, mutate := range []func(*compileEvidence){
		func(v *compileEvidence) { v.First = gocheck.ProbeCompileCommand },
		func(v *compileEvidence) { v.Revised = v.Original },
		func(v *compileEvidence) { v.Revised = strings.ReplaceAll(v.Revised, "private-witness", "changed") },
		func(v *compileEvidence) { v.Original = strings.ReplaceAll(v.Original, `"A"`, `"B"`) },
		func(v *compileEvidence) { v.Recheck = "" },
	} {
		changed := ev
		mutate(&changed)
		if _, err = decodePreflight(encode(changed), c); err == nil {
			t.Fatal("trusted malformed compile evidence")
		}
	}
	for _, bad := range []string{
		line, log + line, log + "other error\n", strings.TrimSpace(log),
		strings.ReplaceAll(log, ":2:", ":1:"), strings.ReplaceAll(log, "strings", "bytes"),
		strings.ReplaceAll(log, "tandem_probe_test.go", "app.go"), log + diagnostic(original, "t.Log", "undefined: strings"),
	} {
		if _, err = repairImports(original, bad, c); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	for _, pkg := range []string{"image/png", "unsafe", "database/sql"} {
		src := strings.ReplaceAll(original, "strings", pkg)
		fail := strings.ReplaceAll(log, "strings", pkg)
		if _, err = repairImports(src, fail, c); err == nil {
			t.Fatalf("dropped %s", pkg)
		}
	}
	for _, name := range []string{"os.Getenv", "unknown.Func", "strings"} {
		src := probe(strings.Replace(exampleProbe, `"private-witness"`, name, 1))
		id, _, _ := strings.Cut(name, ".")
		if _, err = repairImports(src, compileHeader+diagnostic(src, name, "undefined: "+id), c); err == nil {
			t.Fatal(name)
		}
	}
}

type compileFlow struct {
	*repairFlow
	compiler func(context.Context, string) (string, error)
	compiled []string
	review   string
}

func (f *compileFlow) CompileProbe(ctx context.Context, src string) (string, error) {
	f.compiled = append(f.compiled, src)
	return f.compiler(ctx, src)
}

func (f *compileFlow) Call(ctx context.Context, req, spec []byte) ([]byte, []byte, error) {
	var request struct {
		Role      string
		Materials struct {
			Fix *compileEvidence `json:"probe_import_repair"`
		}
	}
	must(f.t, json.Unmarshal(req, &request))
	data, events, err := f.repairFlow.Call(ctx, req, spec)
	switch kind, _, _ := strings.Cut(request.Role, "."); kind {
	case "plan":
		data = encode(plan{unusedProbe})
	case "code", "repair":
		for _, marker := range []string{"imported and not used", "private-witness", "probe_import_repair", "import_review", "tandem_probe_test.go"} {
			if bytes.Contains(req, []byte(marker)) {
				f.t.Fatal("leaked private evidence")
			}
		}
	case "review", "reassess":
		v := request.Materials.Fix
		if v == nil || v.Original != f.compiled[0] || v.Revised != f.compiled[len(f.compiled)-1] || !bytes.Contains(spec, []byte("import_review")) {
			f.t.Fatal("missing original or corrected probe")
		}
		if f.review != "omit" {
			var j obj
			must(f.t, json.Unmarshal(data, &j))
			j["import_review"] = revisionReview{f.review, "tandem_probe_test.go unused strings removed, same A assertion"}
			data = encode(j)
		}
	}
	return data, events, err
}
func (f *compileFlow) Run(ctx context.Context, files map[string]string, private string) (string, error) {
	if private != "" && private != f.compiled[len(f.compiled)-1] {
		f.t.Fatal("executed different probe")
	}
	return f.repairFlow.Run(ctx, files, private)
}

func newCompileFlow(t *testing.T, through int) (*Engine, *compileFlow) {
	e, base := flow(t, fixture(t), through)
	f := &compileFlow{repairFlow: base, review: "PASS"}
	f.compiler = func(_ context.Context, src string) (string, error) {
		if strings.Contains(src, `"strings"`) {
			return compileHeader + unusedDiagnostic(src), gocheck.ErrProbeCompile
		}
		return gocheck.ProbeCompileCommand, nil
	}
	e.agent, e.tests = f, f
	must(t, e.Add(context.Background(), sample("One"), 0))
	return e, f
}

func TestPreflightRealCompiler(t *testing.T) {
	ctx := context.Background()
	e, f := newCompileFlow(t, 0) // public rejection forces a new candidate
	runner := gocheck.Runner{State: e.state, Project: e.repo.Dir}
	f.compiler = runner.CompileProbe
	must(t, e.Work(ctx, true))
	f.refuse = true
	must(t, e.Verify(ctx))
	report, err := ReadTiming(ctx, e.repo.Dir, e.state, "One")
	must(t, err)
	if len(f.compiled) != 2 || strings.Join(f.requests, ",") != "plan,code,review,repair.1,review.1" || strings.Join(f.probes, ",") != "full,private,full,private" || report.ProbeImportRepairs != 1 || report.ProbeCorrections != 0 || report.ProbePreflight <= 0 || report.FullAttempts != 2 || bytes.Contains(encode(report), []byte("private-witness")) {
		t.Fatal(f.requests, f.probes, report)
	}
	// A genuinely missing import and an unused one in the same module.
	original, err := checkedProbe(strings.Replace(unusedProbe, `"private-witness"`, `json.Valid(nil)`, 1), sample("One"))
	must(t, err)
	log, err := runner.CompileProbe(ctx, original)
	if !errors.Is(err, gocheck.ErrProbeCompile) {
		t.Fatal(log, err)
	}
	fixed, err := repairImports(original, log, sample("One"))
	if err != nil || !strings.Contains(fixed, `"encoding/json"`) || strings.Contains(fixed, `"strings"`) {
		t.Fatal(log, err, fixed)
	}
	_, err = runner.CompileProbe(ctx, fixed)
	must(t, err)
	_, err = e.db.Exec("DELETE FROM results WHERE step='preflight'")
	must(t, err)
	if e.Verify(ctx) == nil || len(f.compiled) != 2 {
		t.Fatal("lost preflight was rebuilt or accepted")
	}
}

func TestPreflightBlocked(t *testing.T) {
	for _, mode := range []string{"infra", "mixed", "policy", "recompile", "omit", "INCONCLUSIVE"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			e, f := newCompileFlow(t, -1)
			compile := f.compiler
			beforeCode := true
			n := 1
			f.compiler = func(ctx context.Context, src string) (string, error) {
				switch mode {
				case "infra":
					return compileHeader + unusedDiagnostic(src), errors.New("host failed")
				case "policy":
					return "", errors.New("unsupported import")
				case "mixed":
					return compileHeader + unusedDiagnostic(src) + "other error\n", gocheck.ErrProbeCompile
				case "recompile":
					n = 2
					if len(f.compiled) == 2 {
						return compileHeader + "build error\n", gocheck.ErrProbeCompile
					}
				default:
					f.review = mode
					n = 2
					beforeCode = false
				}
				return compile(ctx, src)
			}
			if e.Work(ctx, true) == nil || count(t, e, "SELECT count(*) FROM receipts") != 0 {
				t.Fatal("unsafe approval")
			}
			status, err := e.Status()
			must(t, err)
			if status[0].State != "blocked" || len(f.compiled) != n || beforeCode && (strings.Join(f.requests, ",") != "plan" || len(f.probes) != 0) || !beforeCode && len(f.probes) != 2 || bytes.Contains(encode(status), []byte("private-witness")) {
				t.Fatal(status, f.requests, f.probes)
			}
		})
	}
}

func TestPreflightResume(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e, f := newCompileFlow(t, -1)
	compile := f.compiler
	f.compiler = func(ctx context.Context, src string) (string, error) {
		if len(f.compiled) == 2 {
			cancel()
			return "", ctx.Err()
		}
		return compile(ctx, src)
	}
	if !errors.Is(e.Work(ctx, true), context.Canceled) {
		t.Fatal("interruption did not stop worker")
	}
	must(t, e.Work(context.Background(), true))
	must(t, e.Verify(context.Background()))
	if len(f.compiled) != 4 || strings.Join(f.requests, ",") != "plan,code,review" || strings.Join(f.probes, ",") != "full,private" || count(t, e, "SELECT count(*) FROM attempts WHERE step='preflight' AND outcome='interrupted'") != 1 {
		t.Fatal(f.requests, f.probes)
	}
}

func TestPreflightReviewIndependentOfAssertionRevision(t *testing.T) {
	c := sample("One")
	s := snapshot{ReviewVersion: 1, RepairVersion: 1, PreflightVersion: 1}
	evidence := "tandem_probe_test.go removed unused strings"
	parts := obj{"code": "PASS", "tests": "PASS", "finding": finding{Kind: "none"}, "criteria": []obj{{"id": "A", "decision": "PASS", "evidence": "TestTandemProbe/A exact match"}}, "rationale": "checked", "supplement": "", "probe_revision": revisionReview{"PASS", "TestTandemProbe/A encoded literal"}}
	for _, decision := range []string{"PASS", "INCONCLUSIVE"} {
		parts["import_review"] = revisionReview{decision, evidence}
		j, err := decodeReview(encode(parts), c, s)
		if err != nil || j.Verdict != decision || validateRevision(j, "A") != nil {
			t.Fatal(j, err)
		}
		if _, err = decodeReview(encode(parts), c, snapshot{ReviewVersion: 1, RepairVersion: 1}); err == nil {
			t.Fatal("legacy accepted an unrequested component")
		}
	}
	for _, bad := range []revisionReview{{"PASS", ""}, {"PASS", "tandem_probe_test.go"}, {"PASS", "approved"}, {"REJECT", evidence}} {
		parts["import_review"] = bad
		if _, err := decodeReview(encode(parts), c, s); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestPreflightNoActiveDowngrade(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{mode: "forbid"})
	must(t, e.Add(ctx, sample("One"), 0))
	s, err := e.claim(ctx)
	must(t, err)
	if s.PreflightVersion != 1 {
		t.Fatal(s)
	}
	for _, version := range []int{0, 2} {
		s.PreflightVersion = version
		_, err = e.db.Exec("UPDATE jobs SET snapshot=?", encode(s))
		must(t, err)
		if _, err = e.active(); err == nil {
			t.Fatal("accepted incompatible active job")
		}
		r := run{e: e, s: s}
		if _, err = r.pipeline(ctx); err == nil {
			t.Fatal("accepted incompatible pipeline")
		}
	}
}
