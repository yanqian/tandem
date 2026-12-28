package core

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
)

var denyStation = errors.New("workstation is not a verified, idle self-host delivery")

func lockedStation(ctx context.Context, project, base, policy string, retiring bool, fn func(*Engine, *regressionHistory, *sql.Tx) error) error {
	p, state, err := Locations(project)
	if err != nil || p != project {
		return denyStation
	}
	e, err := open(p, state, true)
	if err != nil {
		return denyStation
	}
	defer e.Close()
	if !e.policy.SelfHost || e.fingerprint != policy || e.policy.Baseline != base || e.policy.CLI != "runtime/cmd/tandem" || e.policy.Target != "check" {
		return denyStation
	}
	planner, err := stationLock(p, syscall.LOCK_EX)
	if err != nil {
		return denyStation
	}
	defer planner.Close()
	lock, err := e.lock()
	if err != nil {
		return denyStation
	}
	defer releaseWorkerLock(lock)
	background, err := os.Open(filepath.Join(p, ".git", "objects"))
	if err != nil {
		return denyStation
	}
	if lockRegressionWorker(background) != nil {
		background.Close()
		return denyStation
	}
	defer releaseWorkerLock(background)

	// Pin concurrent writers (including add, early planning, and enqueue)
	// through the final atomic selection. All evaluation reads use mode=ro.
	u := url.URL{Scheme: "file", Path: filepath.Join(state, "state.db")}
	writer, err := sql.Open("sqlite3", u.String()+"?mode=rw&_txlock=immediate&_busy_timeout=0")
	if err != nil {
		return denyStation
	}
	defer writer.Close()
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		return denyStation
	}
	defer tx.Rollback()
	var pending bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE state='active' OR (?=0 AND state!='delivered'))
 OR EXISTS(SELECT 1 FROM attempts WHERE outcome='running')
 OR EXISTS(SELECT 1 FROM planning_attempts WHERE outcome='running' AND ?=0)
 OR EXISTS(SELECT 1 FROM intents LEFT JOIN receipts USING(run) WHERE receipts.run IS NULL)`, retiring, retiring).Scan(&pending)
	if err != nil || pending || e.current() != nil {
		return denyStation
	}
	h, err := readRegression(e.db)
	if err != nil || h.open != nil {
		return denyStation
	}
	if !retiring {
		plans, err := stationDrafts(tx, policy)
		if err != nil {
			return denyStation
		}
		for _, p := range plans {
			if p.Abandoned == 0 {
				return denyStation
			}
		}
	}
	return fn(e, h, tx)
}

// WithSelfHostEvidence verifies the producer's delivery under workstation
// locks. The controller receives only committed source, the receipt seal
// and the final regression event seal for the exact revision.
func WithSelfHostEvidence(ctx context.Context, project, base, policy, producer, revision string, use func(map[string]string, string, string) error) error {
	return lockedStation(ctx, project, base, policy, false, func(e *Engine, h *regressionHistory, _ *sql.Tx) error {
		// ReleaseCheck binds the exact runtime that performed the independent
		// regression, which is the frozen producer, never this controller.
		b, err := os.ReadFile(producer)
		if err != nil {
			return denyStation
		}
		e.runtimeID = hash(b)
		if len(h.queue) == 0 {
			return denyStation
		}
		for _, r := range h.queue {
			if r.s.Runtime != e.runtimeID || r.s.PolicyHash != policy || !bytes.Equal(encode(r.s.Policy), encode(e.policy)) || r.s.Head != base {
				return denyStation
			}
		}
		last := h.queue[len(h.queue)-1]
		if last.view.Revision != revision || e.ReleaseCheck(ctx, revision) != nil {
			return denyStation
		}
		head, err := e.repo.Head(ctx)
		if err != nil || head != base {
			return denyStation
		}
		files, err := e.repo.Files(ctx, revision)
		if err != nil {
			return denyStation
		}
		if tip, err := e.repo.Tip(ctx); err != nil || tip != revision || e.current() != nil {
			return denyStation
		}
		return use(files, last.seal, last.last)
	})
}
