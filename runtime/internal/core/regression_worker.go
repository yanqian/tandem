package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"tandem.local/runtime/internal/gocheck"
)

// A journal entry is never promoted from candidate evidence. Replay supplies
// the *inputs* for new executions, including the reviewed private corrections.
type regressionPlan struct {
	input  regressionInput
	files  map[string]string
	probes []regressionProbe
}

func regressionTool() (string, error) {
	path, err := exec.LookPath("go")
	if err != nil {
		return "", err
	}
	// The HTTP runner uses PATH. Workspace module checks use GOROOT's
	// binary; often the two are aliases. Bind both without reading twice.
	paths := []string{path, filepath.Join(runtime.GOROOT(), "bin", "go")}
	digests := map[string]string{}
	for _, name := range paths {
		real, err := filepath.EvalSymlinks(name)
		if err != nil {
			return "", err
		}
		if _, seen := digests[real]; seen {
			continue
		}
		b, err := os.ReadFile(real)
		if err != nil {
			return "", err
		}
		digests[real] = hash(b)
	}
	return hash(encode(obj{"paths": paths, "tools": digests, "modules": os.Getenv("GOMODCACHE")})), nil
}

func (e *Engine) regressionPlan(ctx context.Context, h *regressionHistory, target *regressionReceipt, tool string) (*regressionPlan, error) {
	p := &regressionPlan{input: regressionInput{
		Revision: target.view.Revision, Receipt: target.seal, Prefix: target.prefix, Policy: e.fingerprint, Runtime: e.runtimeID, Tool: tool,
		Suites: []regressionCase{{Owner: target.view.ID, Step: "full"}},
	}}
	for _, origin := range h.queue {
		var probes []regressionProbe
		r := run{e: e, s: origin.s, readonly: true, regression: &probes}
		files, err := r.pipeline(ctx)
		if err != nil {
			return nil, err
		}
		if r.prev != origin.intent.Evidence || hash(encode(files)) != origin.intent.Candidate || len(probes) == 0 {
			return nil, errRegression
		}
		for _, probe := range probes {
			p.input.Suites = append(p.input.Suites, regressionCase{Owner: origin.view.ID, Step: probe.step, Source: hash([]byte(probe.source))})
			p.probes = append(p.probes, probe)
		}
		if origin == target {
			p.files, err = e.repo.Files(ctx, target.view.Revision)
			if err != nil {
				return nil, err
			}
			if hash(encode(p.files)) != target.intent.Candidate {
				return nil, errRegression
			}
			return p, nil
		}
	}
	return nil, errRegression
}

// The production runners stage a fresh sandboxed copy per invocation. Give
// compilation its own private cache too. Never inherit a developer worktree,
// an already running service or a candidate test result.
func (e *Engine) regressionChecks(state string) checks {
	switch r := e.tests.(type) {
	case gocheck.Workspace:
		r.State = state
		return r
	case gocheck.Runner:
		r.State = state
		return r
	default:
		return e.tests
	}
}

func (e *Engine) executeRegression(ctx context.Context, p *regressionPlan, checkpoint func([]regressionResult) error) (string, []regressionResult, error) {
	dir, err := os.MkdirTemp(e.state, ".regression-")
	if err != nil {
		return "inconclusive", []regressionResult{{Outcome: "inconclusive", Detail: err.Error()}}, nil
	}
	defer os.RemoveAll(dir)
	runner := e.regressionChecks(dir)
	if err := runner.Check(ctx); err != nil {
		return "inconclusive", []regressionResult{{Outcome: "inconclusive", Detail: err.Error()}}, nil
	}
	var results []regressionResult
	state := "passed"
	for i, suite := range p.input.Suites {
		var probe regressionProbe
		if i > 0 {
			probe = p.probes[i-1]
		}
		if ctx.Err() != nil {
			break
		}
		raw, _, err := boundedAction(ctx, func(ctx context.Context) ([]byte, []byte, error) {
			log, err := runner.Run(ctx, p.files, probe.source)
			return []byte(log), nil, err
		}, 240*time.Second, time.Now)
		result := regressionResult{Log: string(raw)}
		switch {
		case err == nil && !failedCheck(raw) && validateCheck(raw, suite.Step, probe.owner) == nil:
			result.Outcome = "passed"
		case errors.Is(err, gocheck.ErrTestFailure) && validateCheck(append([]byte(negative), raw...), suite.Step, probe.owner) == nil:
			result.Outcome = "failed"
			state = "failed"
		default:
			result.Outcome = "inconclusive"
			result.Detail = "invalid regression transcript"
			if err != nil {
				result.Detail = err.Error()
			}
			if state != "failed" {
				state = "inconclusive"
			}
		}
		results = append(results, result)
		if result.Outcome == "failed" {
			if err := checkpoint(results); err != nil {
				return "", nil, err
			}
			results = nil
		}
	}
	if state != "failed" && ctx.Err() != nil {
		return "interrupted", nil, nil
	}
	return state, results, nil
}

// The regression process and development worker have different lifetime
// locks. Only this background worker can turn an abandoned start into an
// interruption. The short publication lock protects both history snapshots.
func (e *Engine) RegressionWorker(ctx context.Context, once bool) error {
	if err := e.current(); err != nil {
		return err
	}
	lock, err := os.Open(filepath.Join(e.repo.Dir, ".git", "objects"))
	if err != nil {
		return err
	}
	if err = lockRegressionWorker(lock); err != nil {
		lock.Close()
		return err
	}
	defer releaseWorkerLock(lock)
	// While idle, observe only the append-only receipt sequence. Do not
	// deserialize historical logs or hold the publication lock on each tick.
	var idleAt int64 = -1
	for {
		var latest int64
		if err := e.db.QueryRowContext(ctx, "SELECT coalesce(max(seq),0) FROM receipts").Scan(&latest); err != nil {
			return err
		}
		var state string
		if latest != idleAt {
			state, err = e.regressNext(ctx)
			if err != nil {
				return err
			}
			if state == "" {
				idleAt = latest
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if once {
			if state == "failed" || state == "inconclusive" {
				return fmt.Errorf("regression %s; inspect regression-status", state)
			}
			return nil
		}
		delay := time.Second
		switch state {
		case "passed", "failed":
			continue
		case "inconclusive":
			delay = 30 * time.Second
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (e *Engine) regressNext(ctx context.Context) (string, error) {
	start, plan, err := e.startRegression(ctx)
	if err != nil || plan == nil {
		return "", err
	}
	finish := context.WithoutCancel(ctx)
	state, results, err := e.executeRegression(ctx, plan, func(partial []regressionResult) error {
		return e.recordRegression(finish, &start, plan, "assertion", partial)
	})
	if err != nil {
		return "", err
	}
	return state, e.recordRegression(finish, &start, plan, state, results)
}

func (e *Engine) recordRegression(finish context.Context, head *string, plan *regressionPlan, state string, results []regressionResult) error {
	guard, err := e.regressionBoundary(finish)
	if err != nil {
		return err
	}
	defer guard.Close()
	if err = e.current(); err != nil {
		return err
	}
	h, err := readRegression(e.db)
	if err != nil {
		return err
	}
	if h.open == nil || h.head != *head || !bytes.Equal(encode(h.open.input), encode(plan.input)) {
		return errRegression
	}
	if state == "passed" {
		if _, _, err = e.history(finish, true); err != nil {
			return err
		}
		current, err := regressionTool()
		if err != nil || current != plan.input.Tool {
			return errors.New("regression toolchain changed")
		}
	}
	err = h.append(finish, e.db, regressionEvent{Run: h.open.s.Run, State: state, Results: results})
	*head = h.head
	return err
}

func (e *Engine) startRegression(ctx context.Context) (string, *regressionPlan, error) {
	guard, err := e.regressionBoundary(ctx)
	if err != nil {
		return "", nil, err
	}
	defer guard.Close()
	if err = e.current(); err != nil {
		return "", nil, err
	}
	h, err := readRegression(e.db)
	if err != nil {
		return "", nil, err
	}
	if h.open != nil {
		outcome := "interrupted"
		if len(h.partial) > 0 {
			outcome = "failed"
		}
		if err = h.append(ctx, e.db, regressionEvent{Run: h.open.s.Run, State: outcome}); err != nil {
			return "", nil, err
		}
	}
	// An empty, verified journal requires no build tool. Pin a fresh tool
	// identity for each revision and verify it again before recording success.
	if len(h.queue) == 0 {
		return "", nil, nil
	}
	tool, err := regressionTool()
	if err != nil {
		return "", nil, err
	}
	for _, r := range h.queue {
		if r.view.State == "failed" || r.view.State == "passed" && r.input.Policy == e.fingerprint && r.input.Runtime == e.runtimeID && r.input.Tool == tool {
			continue
		}
		if _, _, err = e.history(ctx, true); err != nil {
			return "", nil, err
		}
		plan, err := e.regressionPlan(ctx, h, r, tool)
		if err != nil {
			return "", nil, err
		}
		if err = h.append(ctx, e.db, regressionEvent{Run: r.s.Run, State: "running", Input: &plan.input}); err != nil {
			return "", nil, err
		}
		return h.head, plan, nil
	}
	return "", nil, nil
}
