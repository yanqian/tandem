package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"tandem.local/runtime/internal/gitstore"
)

type binding struct {
	Git                                gitstore.Intent
	Run, Snapshot, Evidence, Candidate string
	Attempts                           string `json:"attempts,omitempty"`
}

// History validates the chain independently of the process that created it.
// A live intent may already have advanced the Git ref, but not the journal.
func (e *Engine) history(ctx context.Context, requireTip bool) (string, map[string]string, error) {
	rows, err := e.db.QueryContext(ctx, `SELECT j.snapshot,j.contract,j.id,j.run,j.confirmed,j.policy,i.body,i.seal,r.seal,r.revision
 FROM receipts r JOIN intents i ON r.run=i.run JOIN jobs j ON j.run=i.run
 WHERE j.state='delivered' ORDER BY r.seq`)
	if err != nil {
		return "", nil, err
	}
	var jobs []snapshot
	var approvals []binding
	deps := map[string]string{}
	tip := ""
	for rows.Next() {
		var raw, contract, body []byte
		var id, runID, policy, seal, recorded, revision string
		var confirmed int64
		if err = rows.Scan(&raw, &contract, &id, &runID, &confirmed, &policy, &body, &seal, &recorded, &revision); err != nil {
			rows.Close()
			return "", nil, err
		}
		var s snapshot
		var b binding
		if json.Unmarshal(raw, &s) != nil || json.Unmarshal(body, &b) != nil || !bytes.Equal(encode(s), raw) || !bytes.Equal(encode(s.Contract), contract) ||
			s.Run != runID || s.Contract.ID != id || s.Confirmed != confirmed || s.PolicyHash != policy || s.Policy.Project != e.repo.Dir ||
			seal != recorded || seal != hash(body) || s.Tip != tip || b.Git.Base != s.Base || b.Run != s.Run || b.Git.Commit != revision || b.Snapshot != hash(raw) ||
			(tip == "" && s.Head != s.Base) || (tip != "" && tip != s.Base) {
			rows.Close()
			return "", nil, errors.New("receipt chain mismatch")
		}
		for _, dep := range s.Contract.Depends {
			if deps[dep] == "" || s.Upstream[dep] != deps[dep] {
				rows.Close()
				return "", nil, errors.New("invalid dependency receipt")
			}
		}
		jobs = append(jobs, s)
		approvals = append(approvals, b)
		deps[id] = recorded
		tip = revision
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return "", nil, err
	}
	var mismatch int
	if err = e.db.QueryRow(`SELECT (SELECT count(*) FROM receipts)<>? OR (SELECT count(*) FROM jobs WHERE state='delivered')<>?`, len(jobs), len(jobs)).Scan(&mismatch); err != nil {
		return "", nil, err
	}
	if mismatch != 0 {
		return "", nil, errors.New("incomplete receipts")
	}
	for i, s := range jobs {
		if err = e.checkBound(ctx, s, approvals[i]); err != nil {
			return "", nil, err
		}
	}
	if requireTip {
		actual, err := e.repo.Tip(ctx)
		if err != nil {
			return "", nil, err
		}
		if actual != tip {
			return "", nil, errors.New("delivery ref differs from recorded history")
		}
	}
	return tip, deps, nil
}
func (e *Engine) Verify(ctx context.Context) error {
	if err := e.current(); err != nil {
		return err
	}
	lock, err := e.lock()
	if err != nil {
		return err
	}
	defer releaseWorkerLock(lock)
	if _, err = e.active(); err == nil {
		return errors.New("active job must be reconciled before verification")
	} else if err != sql.ErrNoRows {
		return err
	}
	_, _, err = e.history(ctx, true)
	return err
}
func (e *Engine) checkBound(ctx context.Context, s snapshot, b binding) error {
	if b.Snapshot != hash(encode(s)) || b.Run != s.Run || b.Git.Base != s.Base {
		return errors.New("wrong delivery binding")
	}
	if s.Confirmation != "" {
		raw := encode(s.Contract)
		if s.Confirmation != confirmation(s.Contract.ID, s.Confirmed, s.PolicyHash, raw) || verifyConfirmation(e.db, s.Contract.ID, s.Confirmed, s.PolicyHash, raw) != nil {
			return errors.New("delivery confirmation mismatch")
		}
	} else if s.Contract.Files != nil {
		return errors.New("scoped contract lacks confirmation")
	}
	r := run{e: e, s: s, readonly: true}
	files, err := r.pipeline(ctx)
	if err != nil {
		return err
	}
	if s.RepairVersion == 1 {
		head, err := verifyAttempts(e.db, s.Run)
		if err != nil {
			return err
		}
		if b.Attempts != head {
			return errors.New("attempts differ from delivery intent")
		}
	} else if s.RepairVersion != 0 || b.Attempts != "" {
		return errors.New("unknown delivery format")
	}
	if b.Evidence != r.prev || b.Candidate != hash(encode(files)) {
		return errors.New("candidate or evidence differs from delivery intent")
	}
	if err = e.repo.Verify(ctx, b.Git); err != nil {
		return err
	}
	actual, err := e.repo.Files(ctx, b.Git.Commit)
	if err != nil {
		return err
	}
	if !bytes.Equal(encode(files), encode(actual)) {
		return errors.New("commit does not match checked candidate")
	}
	return nil
}
func (e *Engine) prepare(ctx context.Context, s snapshot) (binding, error) {
	r := run{e: e, s: s}
	files, err := r.pipeline(ctx)
	if err != nil {
		return binding{}, err
	}
	intent, err := e.repo.Prepare(ctx, s.Base, files, s.Run)
	if err != nil {
		return binding{}, err
	}
	head, err := verifyAttempts(e.db, s.Run)
	if err != nil {
		return binding{}, err
	}
	b := binding{Git: intent, Run: s.Run, Snapshot: hash(encode(s)), Evidence: r.prev, Candidate: hash(encode(files)), Attempts: head}
	body := encode(b)
	_, err = e.db.ExecContext(ctx, "INSERT INTO intents(run,body,seal) VALUES (?,?,?)", s.Run, body, hash(body))
	return b, err
}
func (e *Engine) verifyActive(ctx context.Context, s snapshot, b binding) error {
	if err := e.current(); err != nil {
		return err
	}
	current, err := e.active()
	if err != nil {
		return err
	}
	if !bytes.Equal(encode(s), encode(current)) {
		return errors.New("active input changed")
	}
	tip, deps, err := e.history(ctx, false)
	if err != nil {
		return err
	}
	if tip != s.Tip {
		return errors.New("predecessor changed")
	}
	for _, dep := range s.Contract.Depends {
		if deps[dep] == "" || s.Upstream[dep] != deps[dep] {
			return errors.New("dependency changed")
		}
	}
	var raw []byte
	var seal string
	if err = e.db.QueryRow("SELECT body,seal FROM intents WHERE run=?", s.Run).Scan(&raw, &seal); err != nil {
		return err
	}
	if hash(raw) != seal || !bytes.Equal(raw, encode(b)) {
		return errors.New("delivery intent changed")
	}
	return e.checkBound(ctx, s, b)
}

func (e *Engine) deliver(ctx context.Context, s snapshot, b binding) error {
	guard, err := e.enterRegressionBoundary(ctx, s, b)
	if err != nil {
		return err
	}
	defer guard.Close()
	if err := e.verifyActive(ctx, s, b); err != nil {
		return err
	}
	if err := e.repo.Publish(ctx, b.Git, s.Tip, s.Head); err != nil {
		return err
	}
	if e.afterPublish != nil {
		e.afterPublish()
	}
	// Never infer completion from a successful update-ref or a retry alone.
	if err := e.verifyActive(ctx, s, b); err != nil {
		return err
	}
	head, err := e.repo.Head(ctx)
	if err != nil {
		return err
	}
	actual, err := e.repo.Tip(ctx)
	if err != nil {
		return err
	}
	if head != s.Head || actual != b.Git.Commit {
		return errors.New("Git moved before receipt")
	}
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE jobs SET state='delivered',issue='' WHERE run=? AND state='active' AND snapshot=?", s.Run, encode(s))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("active job changed")
	}
	delivered := time.Now().UnixMilli()
	if err = finishRecovery(tx, s.Run, "ok", delivered); err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO receipts(run,revision,seal,delivered) VALUES (?,?,?,?)", s.Run, actual, hash(encode(b)), delivered)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (e *Engine) advance(ctx context.Context, ahead *lookahead) (did bool, returned error) {
	if err := e.current(); err != nil {
		return false, err
	}
	s, err := e.active()
	resumed := err == nil
	if err == sql.ErrNoRows {
		s, err = e.claim(ctx)
	}
	if err != nil || s.Run == "" {
		return false, err
	}
	if resumed {
		if err = e.beginRecovery(s.Run); err != nil {
			return true, err
		}
		defer func() {
			if returned == nil {
				return
			}
			outcome := "failed"
			if ctx.Err() != nil {
				outcome = "interrupted"
			}
			if endErr := finishRecovery(e.db, s.Run, outcome, time.Now().UnixMilli()); endErr != nil {
				returned = fmt.Errorf("record recovery: %w", endErr)
			}
		}()
	}
	if e.KeepAwake {
		release, err := e.acquireAwake()
		if err != nil {
			return true, err
		}
		defer func() {
			if err := release(); err != nil {
				returned = fmt.Errorf("release idle assertion: %w", err)
			}
		}()
	}
	if s.Early && !resumed {
		if err = e.joinPlan(ctx, ahead, s); err != nil {
			return true, err
		}
	}
	var body []byte
	err = e.db.QueryRow("SELECT body FROM intents WHERE run=?", s.Run).Scan(&body)
	var b binding
	switch err {
	case nil:
		if json.Unmarshal(body, &b) != nil {
			return true, errors.New("invalid intent")
		}
	case sql.ErrNoRows:
		head, err := e.repo.Head(ctx)
		if err != nil {
			return true, err
		}
		tip, err := e.repo.Tip(ctx)
		if err != nil {
			return true, err
		}
		if head != s.Head || tip != s.Tip {
			return true, errors.New("base changed during run")
		}
		if err = e.tests.Check(ctx); err != nil {
			return true, err
		}
		if err = e.agent.Check(ctx); err != nil {
			return true, err
		}
		defer ahead.watch(ctx, s.Run)()
		b, err = e.prepare(ctx, s)
		if err != nil {
			var reject rejection
			if errors.As(err, &reject) {
				if saveErr := e.block(s.Run, reject.why); saveErr != nil {
					return true, saveErr
				}
			}
			return true, err
		}
	default:
		return true, err
	}
	return true, e.deliver(ctx, s, b)
}

// A kernel lock covers the entire worker lifetime. SQLite transactions never
// span model calls. A second CLI may add jobs or change waiting priorities.
func (e *Engine) Work(ctx context.Context, once bool) error {
	lock, err := e.lock()
	if err != nil {
		return err
	}
	defer releaseWorkerLock(lock)

	var ahead *lookahead
	if !once {
		child, cancel := context.WithCancelCause(ctx)
		ctx = child
		ahead = &lookahead{engine: e, cancel: cancel}
		defer func() { cancel(nil); ahead.wg.Wait() }()
	}
	for {
		did, err := e.advance(ctx, ahead)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err != nil {
			var reject rejection
			if !once && errors.As(err, &reject) {
				continue
			}
			return fmt.Errorf("worker: %w", err)
		}
		if once {
			return nil
		}
		if did {
			continue
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(queueTick):
		}
	}
}
