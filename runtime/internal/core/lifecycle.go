package core

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Recovery starts only for a previously claimed job, under the project lock.
// Its window ends before the next new attempt or in the receipt transaction.
// An interrupted interval ends at detection, not at an invented crash time.
func (e *Engine) beginRecovery(id string) error {
	return mutateAttempts(context.Background(), e.db, id, func(tx *sql.Tx) error {
		now := time.Now().UnixMilli()
		if _, err := tx.Exec("UPDATE attempts SET outcome='interrupted',ended=? WHERE run=? AND outcome='running'", now, id); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE resumptions SET outcome='interrupted',finished=? WHERE run=? AND outcome='running'", now, id); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO resumptions(run,resumed,outcome) VALUES(?,?,'running')", id, now); err != nil {
			return err
		}
		return nil
	})

}

type executor interface {
	Exec(string, ...any) (sql.Result, error)
}

func finishRecovery(db executor, id, outcome string, now int64) error {
	_, err := db.Exec("UPDATE resumptions SET outcome=?,finished=? WHERE run=? AND outcome='running'", outcome, now, id)
	return err
}

// On Darwin, the monotonic clock may pause during system sleep. Keep the
// normal cancellation budget as well as a wall deadline. A response arriving
// after the wall deadline cannot win a race against the first post-wake tick.
func boundedAction(parent context.Context, work action, budget time.Duration, now func() time.Time) ([]byte, []byte, error) {
	deadline := now().Round(0).Add(budget)
	limit, stop := context.WithTimeout(parent, budget)
	defer stop()
	ctx, cancel := context.WithCancelCause(limit)
	defer cancel(nil)
	expired := func() bool { return !now().Round(0).Before(deadline) }
	go func() {
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if expired() {
					cancel(context.DeadlineExceeded)
					return
				}
			}
		}
	}()
	result, events, err := work(ctx)
	switch {
	case parent.Err() != nil:
		err = parent.Err()
	case errors.Is(context.Cause(ctx), context.DeadlineExceeded) || expired():
		err = context.DeadlineExceeded
	}
	return result, events, err
}

// A replayed rejection may have no new attempt. Publish the final blocked
// state and end its outstanding recovery window in one SQLite transaction.
func (e *Engine) block(run, reason string) error {
	tx, err := e.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = verifyAttempts(tx, run); err != nil {
		return err
	}
	res, err := tx.Exec("UPDATE jobs SET state='blocked',issue=? WHERE run=? AND state='active'", reason, run)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("active job changed before rejection")
	}
	if err = finishRecovery(tx, run, "failed", time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}
