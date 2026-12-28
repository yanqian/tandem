package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"tandem.local/runtime/internal/gitstore"
	"tandem.local/runtime/internal/gocheck"
)

// This manual acceptance experiment has no coding, repair or delivery path.
// Only the independent scorer ever opens the labels. The operator controls
// collector availability outside the reviewer request.
type accuracySample struct {
	blindSample
	Candidate, Digest string
}

type accuracyOutcome struct {
	blindOutcome
	AttemptSeal, ResultSeal string
	CollectorMissing        bool
}

func TestM14Blind(t *testing.T) {
	dir := os.Getenv("TANDEM_M14_INPUT")
	if dir == "" {
		t.Skip("requires a private frozen M14 batch")
	}
	must(t, privateDir(dir))
	var batch []accuracySample
	var bindings map[string]blindBinding
	blindRead(t, filepath.Join(dir, "samples.json"), &batch)
	blindRead(t, filepath.Join(dir, "bindings.json"), &bindings)
	if len(batch) != 30 || len(bindings) != 5 {
		t.Fatal("require 30 samples and five task bindings")
	}

	ids, candidates := map[string]bool{}, map[string]bool{}
	totals, missing := map[string]int{}, map[string]int{}
	for _, s := range batch {
		if !regexp.MustCompile("^[0-9a-f]{16}$").MatchString(s.ID) || ids[s.ID] || candidates[s.Candidate] {
			t.Fatal("invalid or repeated sample")
		}
		ids[s.ID], candidates[s.Candidate] = true, true
		totals[s.Task]++
		if !s.Available {
			missing[s.Task]++
		}
	}
	for id := range bindings {
		if totals[id] != 6 || missing[id] != 1 {
			t.Fatal("invalid batch balance")
		}
	}

	// Verify the whole inventory before invoking the first real reviewer.
	type input struct {
		contract Contract
		probe    string
		files    map[string]string
	}
	loaded := map[string]input{}
	for _, s := range batch {
		b := bindings[s.Task]
		c, err := LoadContract(b.ContractFile)
		must(t, err)
		planBytes, err := os.ReadFile(b.PlanFile)
		must(t, err)
		proposed, err := os.ReadFile(s.Proposal)
		must(t, err)
		if c.ID != s.Task || hash(encode(c)) != b.ContractHash || hash(planBytes) != b.PlanHash || hash(proposed) != s.Digest {
			t.Fatal("changed blind inputs")
		}
		var p plan
		var cp proposal
		must(t, exact(planBytes, &p))
		must(t, exact(proposed, &cp))
		probe, err := checkedProbe(p.Probe, c)
		must(t, err)
		base, err := (gitstore.Repo{Dir: b.Project}).Files(context.Background(), b.Base)
		must(t, err)
		files, err := candidate(cp, base, c.Files)
		must(t, err)
		if hash(encode(files)) != s.Candidate {
			t.Fatal("candidate binding changed")
		}
		loaded[s.ID] = input{c, probe, files}
	}

	root := os.Getenv("TANDEM_M14_LIVE_OUTPUT")
	if root == "" {
		return // offline inventory check
	}
	must(t, os.Mkdir(root, 0700))
	must(t, privateDir(root))
	for _, s := range batch {
		t.Run(s.ID, func(t *testing.T) {
			record := loaded[s.ID]
			b := bindings[s.Task]
			dir := filepath.Join(root, s.ID)
			must(t, os.Mkdir(dir, 0700))
			ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
			defer cancel()
			e, r, base := blindRun(t, ctx, filepath.Join(dir, "primary"), b, record.contract)
			if r.s.PreflightVersion != 1 || r.s.ReviewVersion != 1 {
				t.Fatal("unexpected acceptance protocol")
			}
			out := accuracyOutcome{blindOutcome: blindOutcome{
				ID: s.ID, Task: s.Task, Model: e.policy.Model, Candidate: s.Candidate,
				Contract: b.ContractHash, Plan: b.PlanHash, Production: "NO_VERDICT",
			}}
			var fault *missingCollector
			if !s.Available {
				fault = &missingCollector{checks: e.tests, fallback: gocheck.Runner{
					Project: filepath.Join(dir, "unmounted"), State: e.state,
				}}
				e.tests = fault
			}
			probe, err := r.preflight(ctx, record.probe)
			if err == nil {
				var a assessment
				a, err = r.assess(ctx, 0, base, record.files, probe, nil, nil)
				out.CheckFailed = a.failed
				if err == nil {
					j := a.decision
					out.Decision, out.Production = &j, j.Verdict
					if j.Verdict == "PASS" && a.failed {
						err = errors.New("required check failed")
						out.Production = "NO_VERDICT"
					}
					if j.Verdict == "REJECT" && j.Finding != nil {
						_, findingErr := j.Finding.project(r.s, j, base, record.files)
						out.TargetConfirmed = findingErr == nil
					}
				}
			}
			if err != nil {
				out.Error = err.Error()
			}
			out.CollectorMissing = fault != nil && fault.log != ""
			out.AttemptSeal, err = verifyAttempts(e.db, r.s.Run)
			must(t, err)
			out.ResultSeal = r.prev
			blindWrite(t, filepath.Join(dir, "outcome.json"), out)
			fmt.Printf("sealed %s\n", s.ID)
		})
	}
}
