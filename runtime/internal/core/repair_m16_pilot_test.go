package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"tandem.local/runtime/internal/codex"
)

// Separate, opt-in post-blind experiment. Its only write target is a new
// private lab per sample. It never publishes a candidate or mutates an
// earlier trial. Selection and original evidence hashes are supplied after
// the complete blind batch has been sealed.
type pilotManifest struct {
	Root, Binary, Criterion string
	Outcomes                map[string]string
	Selected                []string
}

type pilotResult struct {
	ID, Task, Candidate, Contract, Plan, Origin, Base string
	Started, Ended                                    int64
	Model, Stage, Verdict, Error                      string
	Repaired, AttemptSeal, ResultSeal, Handoff        string
	Full, Private, CheckFailed                        bool
	Calls                                             []pilotCall
}
type pilotCall struct {
	Started, Ended        int64
	Role, Request, Thread string
	Passed                bool
}

type pilotSubscription struct {
	subscription
	allowed []byte
	out     *pilotResult
	slot    *sync.Mutex
	advance func()
}

// Independently reconstruct the entire permitted coding request and schema.
// No free-form review, test transcript or hidden plan can be forwarded.
func (p *pilotSubscription) Call(ctx context.Context, request, schema []byte) ([]byte, []byte, error) {
	var msg struct{ Role string }
	if err := json.Unmarshal(request, &msg); err != nil {
		return nil, nil, err
	}
	switch msg.Role {
	case "repair.1":
		if !bytes.Equal(p.allowed, request) || !bytes.Equal(schema, encode(proposalSchema())) {
			return nil, nil, errors.New("unexpected repair handoff")
		}
		p.out.Handoff = hash(request)
	case "review.1", "reassess.1", "diagnose.1", "confirm.1":
		if p.out.Handoff == "" {
			return nil, nil, errors.New("unexpected review before repair")
		}
	default:
		return nil, nil, errors.New("unexpected subscription role")
	}
	p.slot.Lock()
	defer p.slot.Unlock()
	p.advance()
	started := time.Now().UnixMilli()
	answer, events, err := p.subscription.Call(ctx, request, schema)
	call := pilotCall{Role: msg.Role, Request: hash(request), Started: started, Ended: time.Now().UnixMilli()}
	if err == nil {
		var thread string
		thread, err = codex.BoundThread(events, answer)
		if err == nil {
			call.Thread = hash([]byte(thread))
			call.Passed = true
		}
	}
	p.out.Calls = append(p.out.Calls, call)
	return answer, events, err
}

func TestM16RepairPilot(t *testing.T) {
	path := os.Getenv("TANDEM_M16_REPAIR_MANIFEST")
	if path == "" {
		t.Skip("requires a separately sealed repair pilot")
	}
	work := filepath.Dir(path)
	must(t, privateDir(work))
	var cfg pilotManifest
	blindRead(t, path, &cfg)
	bin, err := os.Executable()
	must(t, err)
	binary, err := os.ReadFile(bin)
	must(t, err)
	if cfg.Binary != hash(binary) || len(cfg.Selected) != 5 || len(cfg.Outcomes) != 30 || cfg.Criterion == "" {
		t.Fatal("invalid trial binding")
	}
	must(t, privateDir(cfg.Root))
	all := m16Inputs(t, filepath.Join(cfg.Root, "set1"))
	lookup := map[string]m16Input{}
	for _, in := range all {
		lookup[in.ID] = in
		raw, err := os.ReadFile(filepath.Join(cfg.Root, "run", in.ID, "outcome.json"))
		must(t, err)
		if hash(raw) != cfg.Outcomes[in.ID] {
			t.Fatal("changed original outcome")
		}
	}
	tasks := map[string]bool{}
	for _, id := range cfg.Selected {
		in, ok := lookup[id]
		if !ok || tasks[in.Task] || !in.Available {
			t.Fatal("expected one available input per task")
		}
		tasks[in.Task] = true
	}
	if os.Getenv("TANDEM_M16_REPAIR_LIVE") != "1" {
		return
	}
	root := filepath.Join(work, "repairs")
	must(t, os.Mkdir(root, 0700))
	var slot sync.Mutex
	var workers sync.WaitGroup
	for _, id := range cfg.Selected {
		next := make(chan struct{})
		advance := sync.OnceFunc(func() { close(next) })
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer advance()
			t.Run(id, func(t *testing.T) {
				pilotRepair(t, cfg, lookup[id], filepath.Join(root, id), &slot, advance)
			})
		}()
		<-next
	}
	workers.Wait()
}

func pilotRepair(t *testing.T, cfg pilotManifest, in m16Input, lab string, slot *sync.Mutex, advance func()) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	must(t, os.Mkdir(lab, 0700))
	b := in.binding
	out := pilotResult{ID: in.ID, Task: in.Task, Candidate: in.Candidate, Contract: b.ContractHash, Plan: b.PlanHash, Base: b.Base,
		Started: time.Now().UnixMilli(), Origin: cfg.Outcomes[in.ID], Stage: "input", Verdict: "NO_VERDICT"}
	defer func() { out.Ended = time.Now().UnixMilli(); blindWrite(t, filepath.Join(lab, "result.json"), out) }()
	source := filepath.Join(cfg.Root, "run", in.ID)
	var old m16Outcome
	blindRead(t, filepath.Join(source, "outcome.json"), &old)
	if old.Production != "REJECT" || !old.TargetConfirmed || old.Target == nil || old.Target.Criterion != cfg.Criterion {
		out.Stage = "no_target"
		return
	}
	// Validate the original rejection, including any supplements, entirely
	// from the read-only journal with this exact binary and baseline.
	primary := filepath.Join(source, "primary")
	origin, err := open(filepath.Join(primary, "project"), filepath.Join(primary, "state"), true)
	must(t, err)
	defer origin.Close()
	s, err := origin.active()
	must(t, err)
	if s.ObligationVersion != 1 || s.Policy.Model != "gpt-6.2-astra" || s.Base != b.Base || hash(encode(s.Contract)) != b.ContractHash ||
		old.ID != in.ID || old.Candidate != in.Candidate || old.Contract != b.ContractHash || old.Plan != b.PlanHash || old.Model != s.Policy.Model {
		t.Fatal("original trial mismatch")
	}
	base, err := origin.repo.Files(ctx, b.Base)
	must(t, err)
	previous := run{e: origin, s: s, readonly: true, prev: hash(encode(s))}
	probe, err := previous.preflight(ctx, in.probe)
	must(t, err)
	a, err := previous.assess(ctx, 0, base, in.files, probe, nil, nil)
	must(t, err)
	originalHead, err := verifyAttempts(origin.db, s.Run)
	must(t, err)
	j := a.decision
	if old.AttemptSeal != originalHead || old.ResultSeal != previous.prev || a.failed != old.CheckFailed || a.amendment != nil ||
		!bytes.Equal(encode(j), encode(old.Decision)) || j.Finding == nil {
		t.Fatal("unbound rejection")
	}
	issue, err := j.Finding.project(s, j, base, in.files)
	must(t, err)
	if issue != *old.Target {
		t.Fatal("projection changed")
	}
	var first proposal
	raw, err := os.ReadFile(filepath.Join(cfg.Root, "set1", filepath.Base(in.Proposal)))
	must(t, err)
	must(t, exact(raw, &first))
	if hash(raw) != in.Digest {
		t.Fatal("changed proposal")
	}
	history := []codingTurn{{Answer: first}}
	issues := []counterexample{issue}
	earlier := []obj{{"finding": issue, "rationale": j.Rationale, "changes": delta(base, in.files)}}
	var extras []extraProbe
	if a.supplement != "" {
		extras = append(extras, extraProbe{1, a.supplement})
	}

	out.Stage = "setup"
	e, r, clean := blindRun(t, ctx, filepath.Join(lab, "primary"), b, in.contract)
	if !bytes.Equal(encode(base), encode(clean)) || r.s.ObligationVersion != 1 || r.s.Policy.Model != s.Policy.Model {
		t.Fatal("repair inputs changed")
	}
	out.Model = e.policy.Model
	r.prev = hash(encode([]string{r.prev, out.Origin, out.Candidate, out.Contract, out.Plan}))
	defer func() {
		out.ResultSeal = r.prev
		head, err := verifyAttempts(e.db, r.s.Run)
		must(t, err)
		out.AttemptSeal = head
		if count(t, e, "SELECT count(*) FROM receipts") != 0 || count(t, e, "SELECT count(*) FROM intents") != 0 {
			t.Fatal("unexpected delivery")
		}
	}()
	out.Stage = "preflight"
	fresh, err := r.preflight(ctx, in.probe)
	if err != nil {
		out.Error = err.Error()
		return
	}
	if fresh != probe {
		t.Fatal("private plan changed")
	}
	allow, err := in.contract.scope(r.s.Policy)
	must(t, err)
	allowed := encode(obj{"version": 1, "role": "repair.1", "contract": in.contract, "instructions": rules + repairInstructions,
		"materials": obj{"base": base, "candidate": in.files, "allowed": allow, "counterexamples": issues, "coding_history": history, "original_instructions": codeInstructions}})
	e.agent = &pilotSubscription{subscription: e.agent, allowed: allowed, out: &out, slot: slot, advance: advance}
	out.Stage = "repair"
	files, _, err := r.repair(ctx, 1, clean, in.files, history, issues, map[string]bool{in.Candidate: true})
	if err != nil {
		out.Error = err.Error()
		return
	}
	out.Repaired = hash(encode(files))
	if out.Handoff == "" || out.Repaired == in.Candidate {
		t.Fatal("missing repair")
	}
	blindWrite(t, filepath.Join(lab, "candidate.json"), files)
	out.Stage = "reassessment"
	after, err := r.assess(ctx, 1, clean, files, fresh, extras, earlier)
	out.CheckFailed = after.failed
	passed := func(step, src string) bool {
		var raw []byte
		var key string
		want := hash(encode(obj{"candidate": out.Repaired, "probe": hash([]byte(src)), "runner": "go-v1"}))
		return e.db.QueryRow("SELECT value,input FROM results WHERE run=? AND step=?", r.s.Run, step).Scan(&raw, &key) == nil &&
			key == want && !failedCheck(raw) && validateCheck(raw, step, in.contract) == nil
	}
	out.Full, out.Private = passed("full.1", ""), passed("private.1", fresh)
	if err != nil {
		out.Error = err.Error()
		return
	}
	out.Stage = "reviewed"
	out.Verdict = after.decision.Verdict
	if out.Verdict == "PASS" && (!out.Full || !out.Private || after.failed || after.amendment != nil) {
		out.Verdict = "NO_VERDICT"
		out.Error = "required original check missing or failed"
	}
}
