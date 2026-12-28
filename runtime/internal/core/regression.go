package core

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"time"
)

// Receipts are the durable queue. A separate, sealed journal preserves every
// invocation, including crashes and inconclusive attempts, across restarts.
const regressionDDL = `
CREATE TABLE IF NOT EXISTS regression_attempts(
 seq INTEGER PRIMARY KEY, run TEXT NOT NULL REFERENCES receipts(run),
 body BLOB NOT NULL, seal TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS regression_head(
 id INTEGER PRIMARY KEY CHECK(id=1), seq INTEGER NOT NULL, seal TEXT NOT NULL
);
INSERT OR IGNORE INTO regression_head(id,seq,seal)
 SELECT 1,0,'' WHERE NOT EXISTS(SELECT 1 FROM regression_attempts);`

type regressionProbe struct {
	owner        Contract
	step, source string
}

// Capture ONLY from read-only pipeline replay. A new Full starts a new
// candidate. Ignore the failed original if independent correction succeeded.
// Rechecks and supplementary probes are part of the final candidate too.
func (r *run) captureRegression(name, probe, output string) {
	if !r.readonly || r.regression == nil {
		return
	}
	if probe == "" {
		*r.regression = nil
	} else if !strings.HasPrefix(output, negative) {
		*r.regression = append(*r.regression, regressionProbe{r.s.Contract, name, probe})
	}
}

// Serialize only the publication boundary and the recording of regression
// outcomes. No tests or model requests run while this lock is held.
func (e *Engine) regressionBoundary(ctx context.Context) (*os.File, error) {
	file, err := os.Open(e.state)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (e *Engine) enterRegressionBoundary(ctx context.Context, s snapshot, b binding) (*os.File, error) {
	guard, err := e.regressionBoundary(ctx)
	if err != nil {
		return nil, err
	}
	if len(s.Contract.Depends) == 0 {
		return guard, nil
	}
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		guard.Close()
		return nil, err
	}
	affected, err := regressionImpact(tx)
	tx.Rollback()
	if err != nil {
		guard.Close()
		return nil, err
	}
	for _, dep := range s.Contract.Depends {
		if !affected[dep] {
			continue
		}
		if err := e.verifyActive(ctx, s, b); err != nil {
			guard.Close()
			return nil, err
		}
		tip, err := e.repo.Tip(ctx)
		if err != nil {
			guard.Close()
			return nil, err
		}
		// Published before process death. Reconcile that exact intent;
		// impact will propagate to its receipt like any prior delivery.
		if tip == b.Git.Commit {
			return guard, nil
		}
		defer guard.Close()
		if tip != s.Tip {
			return nil, errors.New("delivery ref diverged")
		}
		const why = "upstream affected by regression before delivery"
		if err = e.block(s.Run, why); err != nil {
			return nil, err
		}
		return nil, rejection{why}
	}
	return guard, nil
}

func lockRegressionWorker(file *os.File) error {
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("regression worker already active or lock unavailable")
	}
	return nil
}

// A concurrent fork can retain a duplicate of the open file description
// until exec. Closing the parent's descriptor alone can therefore leave a
// completed --once worker looking active to its immediate successor.
// Only the owner calls this after ALL work under the lock has finished.
func releaseWorkerLock(file *os.File) error {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	return errors.Join(err, file.Close())
}
