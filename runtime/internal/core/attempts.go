package core

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// A result chain covers successful work. A second, per-Run head also covers
// the outstanding attempt, cancelled work and failures without a result.
// Only the worker writes this bounded journal. Recompute under the same
// SQLite transaction before each mutation so a partial history is never
// mistaken for an unused retry or an unstarted repair.
type reader interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

type attemptRecord struct {
	Previous, Step          string
	Number                  int
	Started                 int64
	Ended                   *int64
	Outcome, Detail, Events string
	DetailNull, EventsNull  bool
}

func attemptDigest(q reader, run string) (string, error) {
	rows, err := q.Query("SELECT step,number,started,ended,outcome,detail,events,detail IS NULL,events IS NULL FROM attempts WHERE run=? ORDER BY rowid", run)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	head := hash([]byte(run))
	for rows.Next() {
		a := attemptRecord{Previous: head}
		var detail, events []byte
		if err = rows.Scan(&a.Step, &a.Number, &a.Started, &a.Ended, &a.Outcome, &detail, &events, &a.DetailNull, &a.EventsNull); err != nil {
			return "", err
		}
		a.Detail = hash(detail)
		a.Events = hash(events)
		head = hash(encode(a))
	}
	if err = rows.Err(); err != nil {
		return "", err
	}
	return recoveryDigest(q, run, head)
}

func verifyAttempts(q reader, run string) (string, error) {
	var stored string
	if err := q.QueryRow("SELECT seal FROM attempt_heads WHERE run=?", run).Scan(&stored); err != nil {
		return "", errors.New("missing attempt history")
	}
	head, err := attemptDigest(q, run)
	if err != nil {
		return "", err
	}
	if head != stored {
		return "", errors.New("attempt history changed")
	}
	return head, nil
}

func mutateAttempts(ctx context.Context, db *sql.DB, run string, apply func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	prior, err := verifyAttempts(tx, run)
	if err != nil {
		return err
	}
	if err = apply(tx); err != nil {
		return err
	}
	head, err := attemptDigest(tx, run)
	if err != nil {
		return err
	}
	res, err := tx.Exec("UPDATE attempt_heads SET seal=? WHERE run=? AND seal=?", head, run, prior)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("lost attempt head")
	}
	return tx.Commit()
}

func finishAttempt(tx *sql.Tx, run, step string, n int, outcome string, detail *string, events []byte) error {
	res, err := tx.Exec("UPDATE attempts SET ended=?,outcome=?,detail=?,events=? WHERE run=? AND step=? AND number=? AND outcome='running'", time.Now().UnixMilli(), outcome, detail, events, run, step, n)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("active attempt changed")
	}
	return nil
}
