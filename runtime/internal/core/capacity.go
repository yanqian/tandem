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
	case "plan", "code", "review", "repair", "reassess", "diagnose", "confirm":
		return true
	}
	return false
}

func retryAt(db reader, now int64) (int64, error) {
	rows, err := db.Query(`SELECT ended,step,events FROM attempts
		WHERE outcome='failed' AND ended>? ORDER BY ended DESC`, now-cooldown.Milliseconds())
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

// Admission and attempt creation share the immediate transaction. A waiting
// caller must observe failures committed before it acquires the writer lock.
func (e *Engine) startAttempt(ctx context.Context, id, name string, n int, early bool) error {
	for {
		if err := e.current(); err != nil {
			return err
		}
		var until int64
		err := mutateAttempts(ctx, e.db, id, func(tx *sql.Tx) error {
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
			if err := finishRecovery(tx, id, "ok", now); err != nil {
				return err
			}
			_, err := tx.Exec("INSERT INTO attempts(run,step,number,started,outcome) VALUES (?,?,?,?,'running')", id, name, n, now)
			return err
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
