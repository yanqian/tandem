package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// One worker owns both lanes under the same project lock. The side lane
// can only run the first task, whose request contains no checkout or history.
type lookahead struct {
	engine *Engine
	mu     sync.Mutex
	wg     sync.WaitGroup
	cancel context.CancelCauseFunc
}

const queueTick = 100 * time.Millisecond

// A watcher stops looking when its foreground job ends. A plan that already
// started survives the handoff, even if the queue is reprioritized.
func (a *lookahead) watch(ctx context.Context, active string) func() {
	if a == nil {
		return func() {}
	}
	stop := make(chan struct{})
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		tick := time.NewTicker(queueTick)
		defer tick.Stop()
		for {
			if a.mu.TryLock() {
				started, err := a.tryPlan(ctx, active)
				a.mu.Unlock()
				if err != nil {
					a.cancel(err)
					return
				}
				if started {
					return
				}
			}
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() { close(stop) }
}

func (a *lookahead) tryPlan(ctx context.Context, active string) (bool, error) {
	e := a.engine
	s, err := e.reserve(ctx, active)
	if err != nil || s.Run == "" {
		return false, err
	}
	r := run{e: e, s: s}
	_, err = r.plan(ctx)
	// Exhaustion belongs to this job, not to the current delivery. The
	// foreground replay observes every failed attempt and the same limit.
	var rejected rejection
	if errors.Is(err, errDeferPlanning) || errors.As(err, &rejected) {
		return true, nil
	}
	return true, err
}

func (e *Engine) newRun(c Contract, confirmed int64) (snapshot, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return snapshot{}, err
	}
	return snapshot{ConstrainedEdits: e.policy.LocalEdits, SelfReviewVersion: selfReviewVersion(e.policy), Confirmation: confirmation(c.ID, confirmed, e.fingerprint, encode(c)), ObligationVersion: 1, RepairVersion: 1, ReviewVersion: 1, PreflightVersion: 1, Runtime: e.runtimeID,
		Run: hex.EncodeToString(nonce[:]), PolicyHash: e.fingerprint, Policy: e.policy, Contract: c, Confirmed: confirmed, Upstream: map[string]string{}}, nil
}

func (s snapshot) beforeClaim() snapshot {
	s.Head, s.Tip, s.Base = "", "", ""
	return s
}

// Reserve only a confirmed independent job. No priority, claim timestamp,
// Git ref or dependency receipt is frozen until the normal claim transaction.
func (e *Engine) reserve(ctx context.Context, active string) (snapshot, error) {
	var zero snapshot
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	var id, policy string
	var raw []byte
	var confirmed int64
	err = tx.QueryRowContext(ctx, `SELECT id,contract,policy,confirmed FROM jobs
 WHERE state='queued' AND run IS NULL AND snapshot IS NULL
 AND EXISTS (SELECT 1 FROM jobs WHERE state='active' AND run=?)
 AND NOT EXISTS (SELECT 1 FROM jobs WHERE state='queued' AND run IS NOT NULL)
 AND json_array_length(CAST(contract AS TEXT),'$.depends')=0
 ORDER BY priority DESC,seq LIMIT 1`, active).Scan(&id, &raw, &policy, &confirmed)
	if err == sql.ErrNoRows {
		return zero, nil
	}
	if err != nil {
		return zero, err
	}
	var c Contract
	if json.Unmarshal(raw, &c) != nil || !bytes.Equal(raw, encode(c)) || c.ID != id || c.validate() != nil || len(c.Depends) != 0 || policy != e.fingerprint ||
		verifyConfirmation(tx, id, confirmed, policy, raw) != nil {
		return zero, errors.New("invalid queued planning inputs")
	}
	if _, err = c.scope(e.policy); err != nil {
		return zero, err
	}
	if err = e.current(); err != nil {
		return zero, err
	}
	s, err := e.newRun(c, confirmed)
	if err != nil {
		return zero, err
	}
	s.Early = true
	res, err := tx.Exec("UPDATE jobs SET snapshot=?, run=? WHERE id=? AND state='queued' AND run IS NULL", encode(s), s.Run, id)
	if err != nil {
		return zero, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return zero, errors.New("lost planning reservation")
	}
	if _, err = tx.Exec("INSERT INTO attempt_heads(run,seal) VALUES (?,?)", s.Run, hash([]byte(s.Run))); err != nil {
		return zero, err
	}
	return s, tx.Commit()
}

// The planning lane holds mu across reservation and execution, never a DB
// transaction during inference. Once joined, any running row is from a dead
// owner. Record interruption at detection without resetting the retry budget.
func (e *Engine) joinPlan(ctx context.Context, a *lookahead, s snapshot) error {
	if a != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return mutateAttempts(ctx, e.db, s.Run, func(tx *sql.Tx) error {
		var bad int
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM attempts WHERE run=? AND step!='plan')
		 OR EXISTS(SELECT 1 FROM results WHERE run=? AND (step!='plan' OR position!=1))`, s.Run, s.Run).Scan(&bad); err != nil {
			return err
		}
		if bad != 0 {
			return errors.New("unclaimed job contains non-planning work")
		}
		_, err := tx.Exec("UPDATE attempts SET outcome='interrupted', ended=? WHERE run=? AND outcome='running'", time.Now().UnixMilli(), s.Run)
		return err
	})
}
