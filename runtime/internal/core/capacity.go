package core

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"tandem.local/runtime/internal/codex"
)

// Local pacing policy, not a prediction of the service's quota reset.
// Use the same durable failure history on restart. Never sleep in a SQLite
// transaction, and never spend the queued job's retry during a cooldown.
const cooldown = time.Minute

var errDeferPlanning = errors.New("leave rate-limited planning for claim")

func isModelStep(name string) bool {
	kind, _, _ := strings.Cut(name, ".")
	switch kind {
	case "plan", "fixture", "reconsider", "code", "review", "repair", "reassess", "diagnose", "confirm", featurePlannerRole, planAuditorRole:
		return true
	}
	return false
}

func retryAt(db reader, now int64) (int64, error) {
	cutoff := now - cooldown.Milliseconds()
	rows, err := db.Query(`SELECT ended,step,events FROM attempts
		WHERE outcome='failed' AND ended>?
		UNION ALL SELECT ended,step,events FROM planning_attempts
		WHERE outcome IN ('failed','interrupted') AND ended>?
		ORDER BY ended DESC`, cutoff, cutoff)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var end int64
		var step string
		var events []byte
		if err := rows.Scan(&end, &step, &events); err != nil {
			return 0, err
		}
		if isModelStep(step) && codex.RateLimited(events) {
			if end > now {
				return 0, ErrTimeline
			}
			return end + cooldown.Milliseconds(), nil
		}
	}
	return 0, rows.Err()
}

var errCooling = errors.New("model requests paused")

func (e *Engine) startAttempt(ctx context.Context, id, name string, n int, early bool) error {
	if id == "" {
		return errors.New("worker attempt requires a Run")
	}
	return e.admit(ctx, id, name, early, func(tx *sql.Tx, now int64) error {
		if err := finishRecovery(tx, id, "ok", now); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO attempts(run,step,number,started,outcome) VALUES (?,?,?,?,'running')", id, name, n, now)
		return err
	})
}

// Run attempts use the sealed attempt journal. A public feature breakdown
// has no Run yet, but takes the same immediate SQLite lock for admission.
func (e *Engine) commitAdmission(ctx context.Context, run string, apply func(*sql.Tx) error) error {
	if run != "" {
		return mutateAttempts(ctx, e.db, run, apply)
	}
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = apply(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Admission and attempt creation share the immediate transaction. A waiting
// caller must observe failures committed before it acquires the writer lock.
func (e *Engine) admit(ctx context.Context, run, name string, early bool, start func(*sql.Tx, int64) error) error {
	for {
		if err := e.current(); err != nil {
			return err
		}
		var until int64
		err := e.commitAdmission(ctx, run, func(tx *sql.Tx) error {
			now := time.Now().UnixMilli()
			if isModelStep(name) {
				var err error
				until, err = retryAt(tx, now)
				if err != nil {
					return err
				}
				if until != 0 {
					return errCooling
				}
			}
			return start(tx, now)
		})
		if !errors.Is(err, errCooling) {
			return err
		}
		if early {
			return errDeferPlanning
		}
		timer := time.NewTimer(time.Until(time.UnixMilli(until)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
