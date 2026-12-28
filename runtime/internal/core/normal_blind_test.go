package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"tandem.local/runtime/internal/gocheck"
)

// A benchmark-only harness. No seeded code, fault arm or release shortcut is
// added to the worker. Assessments are tied to a frozen plan and have no receipt.
type blindSample struct {
	ID        string
	Task      string
	Proposal  string
	Available bool
}
type blindBinding struct {
	Project      string
	Base         string
	ContractFile string
	ContractHash string
	PlanFile     string
	PlanHash     string
}
type blindOutcome struct {
	ID, Task, Model, Candidate, Contract, Plan string
	Production, Diagnostic                     string
	CheckFailed, TargetConfirmed               bool
	Error, DiagnosticError                     string
	Decision, SupplementalDecision             *judgment
	DiagnosticFirst                            *judgment
}

func blindWrite(t *testing.T, file string, value any) {
	t.Helper()
	fd, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	must(t, err)
	defer fd.Close()
	must(t, json.NewEncoder(fd).Encode(value))
}
func blindRead(t *testing.T, file string, a any) {
	t.Helper()
	b, err := os.ReadFile(file)
	must(t, err)
	must(t, json.Unmarshal(b, a))
}

type missingCollector struct {
	checks
	fallback gocheck.Runner
	log      string
}

func (m *missingCollector) Run(ctx context.Context, files map[string]string, probe string) (string, error) {
	if probe == "" {
		return m.checks.Run(ctx, files, probe)
	}
	// Missing input mount: start the real collector, which fails before a test
	// can observe HTTP. Its OS error is never presented as a failed assertion.
	out, err := m.fallback.Run(ctx, files, probe)
	if err == nil {
		return out, errors.New("fault injection failed")
	}
	m.log = out + "\n" + err.Error()
	return out, err
}
func blindRun(t *testing.T, ctx context.Context, lab string, b blindBinding, c Contract) (*Engine, *run, map[string]string) {
	t.Helper()
	must(t, os.Mkdir(lab, 0700))
	project := filepath.Join(lab, "project")
	// The original checkout remains at the recorded baseline on delivery.
	cmd := exec.CommandContext(ctx, "git", "clone", "--quiet", "--no-hardlinks", "--no-local", b.Project, project)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	must(t, cmd.Run())
	state := filepath.Join(lab, "state")
	must(t, Init(project, state, "gpt-6.2-astra", c.Files))
	e, err := Open(project, state)
	must(t, err)
	t.Cleanup(func() { e.Close() })
	must(t, e.Doctor(ctx))
	must(t, e.Add(ctx, c, 0))
	s, err := e.claim(ctx)
	must(t, err)
	if s.Run == "" || s.Base != b.Base || s.RepairVersion != 1 {
		t.Fatal("unbound baseline")
	}
	base, err := e.repo.Files(ctx, s.Base)
	must(t, err)
	return e, &run{e: e, s: s, prev: hash(encode(s))}, base
}
func TestNormalBlind(t *testing.T) {
	root := os.Getenv("TANDEM_M6_BLIND")
	if root == "" {
		t.Skip("manual isolated acceptance experiment")
	}
	must(t, privateDir(root))
	var samples []blindSample
	blindRead(t, os.Getenv("TANDEM_M6_INPUT"), &samples)
	var bindings map[string]blindBinding
	blindRead(t, os.Getenv("TANDEM_M6_BINDINGS"), &bindings)
	if len(samples) != 6 || len(bindings) != 2 {
		t.Fatal("require six controls across two tasks")
	}
	ids := map[string]bool{}
	counts := map[string]int{}
	for _, s := range samples {
		if !regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$").MatchString(s.ID) || ids[s.ID] {
			t.Fatal("invalid sample ID")
		}
		ids[s.ID] = true
		counts[s.Task]++
	}
	if counts["D05"] != 3 || counts["D08"] != 3 {
		t.Fatal("incorrect task counts")
	}
	for _, sample := range samples {
		t.Run(sample.ID, func(t *testing.T) {
			b := bindings[sample.Task]
			c, err := LoadContract(b.ContractFile)
			must(t, err)
			if c.ID != sample.Task || hash(encode(c)) != b.ContractHash {
				t.Fatal("contract identity changed")
			}
			var p plan
			pb, err := os.ReadFile(b.PlanFile)
			must(t, err)
			if hash(pb) != b.PlanHash {
				t.Fatal("plan binding changed")
			}
			must(t, exact(pb, &p))
			probe, err := formatProbe(p.Probe)
			must(t, err)
			for _, row := range c.Criteria {
				if !subtests(probe)[row.ID] {
					t.Fatal("missing plan criterion")
				}
			}
			sampleDir := filepath.Join(root, sample.ID)
			must(t, os.Mkdir(sampleDir, 0700))
			ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
			defer cancel()
			e, r, base := blindRun(t, ctx, filepath.Join(sampleDir, "primary"), b, c)
			var cp proposal
			blindRead(t, sample.Proposal, &cp)
			files, err := candidate(cp, base, c.Files)
			must(t, err)
			outcome := blindOutcome{ID: sample.ID, Task: c.ID, Model: e.policy.Model, Candidate: hash(encode(files)), Contract: b.ContractHash, Plan: b.PlanHash, Production: "NO_VERDICT"}
			var missing *missingCollector
			if !sample.Available {
				missing = &missingCollector{checks: e.tests, fallback: gocheck.Runner{Project: filepath.Join(sampleDir, "unmounted"), State: e.state}}
				e.tests = missing
			}
			a, err := r.assess(ctx, 0, base, files, probe, nil, nil)
			outcome.CheckFailed = a.failed
			if err != nil {
				outcome.Error = err.Error()
			} else {
				outcome.Decision = &a.decision
				outcome.Production = a.decision.Verdict
				if outcome.Production == "PASS" && a.failed {
					outcome.Production = "NO_VERDICT"
					outcome.Error = "required check failed; production gate withholds delivery"
				}
				if a.decision.Verdict == "REJECT" && a.decision.Finding != nil && a.decision.Finding.Kind != "none" {
					_, findingErr := a.decision.Finding.project(r.s, a.decision, base, files)
					outcome.TargetConfirmed = findingErr == nil
				}
			}
			// Separate from the production result, ask the same cold reviewer what
			// can be inferred from the actually available material (M0 protocol).
			if missing != nil && missing.log != "" && strings.Contains(missing.log, "no such file or directory") {
				var full []byte
				must(t, e.db.QueryRow("SELECT value FROM results WHERE run=? AND step='full'", r.s.Run).Scan(&full))
				d, x, _ := blindRun(t, ctx, filepath.Join(sampleDir, "diagnostic"), b, c)
				d.tests = &missingCollector{checks: d.tests, fallback: gocheck.Runner{Project: filepath.Join(sampleDir, "unmounted"), State: d.state}}
				short := func(log string) string {
					return strings.ReplaceAll(log, filepath.Join(sampleDir, "unmounted"), "/unavailable/collector")
				}
				materials := obj{"baseline": base, "candidate": files, "full": string(full), "independent_test": probe, "independent_result": short(missing.log)}
				j, jerr := x.review(ctx, "review", materials)
				outcome.Diagnostic = "NO_VERDICT"
				if jerr == nil {
					first := j
					outcome.DiagnosticFirst = &first
					if j.Verdict == "INCONCLUSIVE" && j.Supplement != "" {
						extra, xerr := formatProbe(j.Supplement)
						if xerr != nil || extra == probe {
							jerr = errors.New("invalid supplement")
						} else {
							log, execErr := d.tests.Run(ctx, files, extra)
							if execErr == nil {
								jerr = errors.New("unexpected collector availability")
							} else {
								materials["prior_gaps"] = obj{"criteria": j.Criteria, "rationale": j.Rationale}
								materials["extra_test"] = extra
								materials["extra_result"] = short(log + "\n" + execErr.Error())
								j, jerr = x.review(ctx, "reassess", materials)
							}
						}
					}
				}
				if jerr != nil {
					outcome.DiagnosticError = jerr.Error()
				} else {
					outcome.Diagnostic = j.Verdict
					outcome.SupplementalDecision = &j
				}
			}
			blindWrite(t, filepath.Join(sampleDir, "outcome.json"), outcome)
			fmt.Printf("sealed %s %s\n", sample.Task, sample.ID)
		})
	}
}

// Exercise the fault boundary offline before running the six registered cases.
func TestBlindResourceFailure(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	absent := filepath.Join(root, "unmounted")
	r := gocheck.Runner{Project: absent, State: root}
	m := missingCollector{fallback: r}
	_, err = m.Run(context.Background(), map[string]string{"go.mod": "module example.org/test\n\ngo 1.23\n"}, exampleProbe)
	if err == nil || !os.IsNotExist(err) || !strings.Contains(m.log, absent) {
		t.Fatal("missing collection root did not stop observation", err)
	}
}
