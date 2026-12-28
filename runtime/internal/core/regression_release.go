package core

import (
	"bytes"
	"context"
	"errors"
)

var errRelease = errors.New("release requires a delivered commit with current Full, all private regressions and no unresolved failures")

// Caller holds the publication boundary. No ref names, short hashes or
// candidates are resolved on the caller's behalf.
func (e *Engine) auditedRegression(ctx context.Context, revision string) (*regressionHistory, *regressionReceipt, error) {
	if err := e.current(); err != nil {
		return nil, nil, err
	}
	if _, _, err := e.history(ctx, true); err != nil {
		return nil, nil, err
	}
	h, err := readRegression(e.db)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range h.queue {
		if r.view.Revision != revision {
			continue
		}
		if r.view.State != "passed" {
			break
		}
		tool, err := regressionTool()
		if err != nil {
			return nil, nil, err
		}
		plan, err := e.regressionPlan(ctx, h, r, tool)
		if err != nil {
			return nil, nil, err
		}
		if !bytes.Equal(encode(plan.input), encode(r.input)) {
			break
		}
		return h, r, nil
	}
	return nil, nil, errRelease
}

// ReleaseCheck authorizes only the named snapshot. This is a local eligibility
// check, with no push, ref change or deployment side effect.
func (e *Engine) ReleaseCheck(ctx context.Context, revision string) error {
	guard, err := e.regressionBoundary(ctx)
	if err != nil {
		return err
	}
	defer guard.Close()
	h, target, err := e.auditedRegression(ctx, revision)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, r := range h.queue {
		seen[r.view.Revision] = true
		if r == target {
			break
		}
	}
	for _, r := range h.queue {
		if r == target {
			return nil
		}
		if r.view.State == "failed" && !seen[r.view.FixedBy] {
			return errRelease
		}
	}
	return errRelease
}

// ResolveRegression is a separate, explicit operator decision. Merely
// rerunning tests or landing any other passing change cannot erase a failure.
func (e *Engine) ResolveRegression(ctx context.Context, failed, fix string) error {
	guard, err := e.regressionBoundary(ctx)
	if err != nil {
		return err
	}
	defer guard.Close()
	h, verified, err := e.auditedRegression(ctx, fix)
	if err != nil {
		return err
	}
	for _, r := range h.queue {
		if r == verified {
			break
		}
		if r.view.Revision == failed && r.view.State == "failed" && r.view.FixedBy == "" && coversFailure(r.input, verified.input) {
			return h.append(ctx, e.db, regressionEvent{Run: r.s.Run, State: "resolved", Failure: r.last, Fix: verified.last})
		}
	}
	return errors.New("expected an unresolved exact failed commit and a later passing repair")
}
