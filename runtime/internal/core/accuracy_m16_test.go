package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"tandem.local/runtime/internal/gitstore"
	"tandem.local/runtime/internal/gocheck"
)

// Keep all M14 inputs byte-identical, including the original locator files.
// Resolve only their locations inside a private copy. No labels enter the test.
type m16Input struct {
	accuracySample
	binding  blindBinding
	contract Contract
	probe    string
	files    map[string]string
}

type m16Call struct {
	Started, Ended int64
	Events         string
}

type m16Outcome struct {
	Calls []m16Call
	accuracyOutcome
	Target *counterexample
}

func m16Inputs(t *testing.T, dir string) []m16Input {
	t.Helper()
	must(t, privateDir(dir))
	read := func(path string) []byte {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.Base(path)))
		must(t, err)
		return raw
	}
	var batch []accuracySample
	var bindings map[string]blindBinding
	samples, tasks := read("samples.json"), read("bindings.json")
	if hash(samples) != "d003f0b88b088279c98707f9e24622b1da726217005b18eefb8803a30c682bb0" ||
		hash(tasks) != "7d8680abb06169ccfc13f50ac51b4c186f9816b730c2a9bf80ca64f084406639" {
		t.Fatal("changed M14 sample manifest or task bindings")
	}
	must(t, exact(samples, &batch))
	must(t, exact(tasks, &bindings))
	if len(batch) != 30 || len(bindings) != 5 {
		t.Fatal("incomplete M14 batch")
	}
	project := filepath.Join(dir, "baseline")
	repo := gitstore.Repo{Dir: project}
	inputs := make([]m16Input, 0, len(batch))
	seen := map[string]bool{}
	id := regexp.MustCompile("^[0-9a-f]{16}$")
	for _, s := range batch {
		b := bindings[s.Task]
		b.Project = project
		c, err := LoadContract(filepath.Join(dir, filepath.Base(b.ContractFile)))
		must(t, err)
		original, proposed := read(b.PlanFile), read(s.Proposal)
		if !id.MatchString(s.ID) || seen[s.ID] || c.ID != s.Task || hash(encode(c)) != b.ContractHash ||
			hash(original) != b.PlanHash || hash(proposed) != s.Digest {
			t.Fatal("changed frozen input")
		}
		seen[s.ID] = true
		var p plan
		var cp proposal
		must(t, exact(original, &p))
		must(t, exact(proposed, &cp))
		probe, err := checkedProbe(p.Probe, c)
		must(t, err)
		base, err := repo.Files(context.Background(), b.Base)
		must(t, err)
		files, err := candidate(cp, base, c.Files)
		must(t, err)
		if hash(encode(files)) != s.Candidate {
			t.Fatal("changed normalized candidate")
		}
		inputs = append(inputs, m16Input{s, b, c, probe, files})
	}
	return inputs
}

// Only local checks of the next sample may overlap the current review.
// Hold the slot through retries and reassessment, leaving the adapter intact.
type m16Reviewer struct {
	subscription
	slot    *sync.Mutex
	advance func()
	held    bool
	calls   []m16Call
}

func (m *m16Reviewer) Call(ctx context.Context, request, schema []byte) ([]byte, []byte, error) {
	if !m.held {
		m.slot.Lock()
		m.held = true
		m.advance()
	}
	started := time.Now().UnixMilli()
	answer, events, err := m.subscription.Call(ctx, request, schema)
	m.calls = append(m.calls, m16Call{started, time.Now().UnixMilli(), hash(events)})
	return answer, events, err
}

func TestM16Blind(t *testing.T) {
	dir := os.Getenv("TANDEM_M16_INPUT")
	if dir == "" {
		t.Skip("requires a private copy of the M14 inputs")
	}
	batch := m16Inputs(t, dir)
	root := os.Getenv("TANDEM_M16_LIVE_OUTPUT")
	if root == "" {
		return
	}
	must(t, os.Mkdir(root, 0700))
	must(t, privateDir(root))
	var slot sync.Mutex
	var pending sync.WaitGroup
	for _, in := range batch {
		next := make(chan struct{})
		advance := sync.OnceFunc(func() { close(next) })
		pending.Add(1)
		go func() {
			defer pending.Done()
			defer advance()
			t.Run(in.ID, func(t *testing.T) {
				dir := filepath.Join(root, in.ID)
				must(t, os.Mkdir(dir, 0700))
				ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
				defer cancel()
				e, r, base := blindRun(t, ctx, filepath.Join(dir, "primary"), in.binding, in.contract)
				if r.s.ObligationVersion != 1 || r.s.PreflightVersion != 1 || r.s.ReviewVersion != 1 {
					t.Fatal("unexpected assessment protocol")
				}
				m := &m16Reviewer{subscription: e.agent, slot: &slot, advance: advance}
				e.agent = m
				defer func() {
					if m.held {
						slot.Unlock()
					}
				}()
				var fault *missingCollector
				if !in.Available {
					fault = &missingCollector{checks: e.tests, fallback: gocheck.Runner{Project: filepath.Join(dir, "unmounted"), State: e.state}}
					e.tests = fault
				}
				out := m16Assess(t, ctx, r, base, in)
				out.Calls = m.calls
				out.CollectorMissing = fault != nil && fault.log != ""
				blindWrite(t, filepath.Join(dir, "outcome.json"), out)
				fmt.Printf("sealed %s\n", in.ID)
			})
		}()
		<-next
	}
	pending.Wait()
}

// No implementation, repair or delivery. Capture the exact projected input
// that the production convergence loop would hand to the repair phase.
func m16Assess(t *testing.T, ctx context.Context, r *run, base map[string]string, in m16Input) m16Outcome {
	out := m16Outcome{}
	out.blindOutcome = blindOutcome{ID: in.ID, Task: in.Task, Model: r.s.Policy.Model, Candidate: in.Candidate,
		Contract: in.binding.ContractHash, Plan: in.binding.PlanHash, Production: "NO_VERDICT"}
	probe, err := r.preflight(ctx, in.probe)
	if err == nil {
		var a assessment
		a, err = r.assess(ctx, 0, base, in.files, probe, nil, nil)
		out.CheckFailed = a.failed
		if err == nil {
			j := a.decision
			out.Decision, out.Production = &j, j.Verdict
			if j.Verdict == "PASS" && a.failed {
				err = errors.New("required check failed")
				out.Production = "NO_VERDICT"
			}
			if j.Verdict == "REJECT" && j.Finding != nil && j.Finding.Kind != "none" {
				if target, e := j.Finding.project(r.s, j, base, in.files); e == nil {
					out.TargetConfirmed = true
					out.Target = &target
				}
			}
		}
	}
	if err != nil {
		out.Error = err.Error()
	}
	out.AttemptSeal, err = verifyAttempts(r.e.db, r.s.Run)
	must(t, err)
	out.ResultSeal = r.prev
	return out
}
