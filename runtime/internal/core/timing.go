package core

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Timing describes a journal snapshot. Neither Git validity nor independent
// correctness follows from recorded timestamps or a receipt row.
type Timing struct {
	ID              string        `json:"id"`
	State           string        `json:"state"`
	Run             *string       `json:"run"`
	Benchmark       string        `json:"benchmark"`
	PolicyChanged   bool          `json:"policy_changed"`
	Confirmed       int64         `json:"confirmed_ms"`
	Claimed         *int64        `json:"claimed_ms"`
	CandidateFrozen *int64        `json:"candidate_frozen_ms"`
	Verdict         *int64        `json:"verdict_ms"`
	Delivered       *int64        `json:"delivered_ms"`
	Observed        int64         `json:"observed_ms"`
	Queue           int64         `json:"queue_ms"`
	Model           int64         `json:"model_ms"`
	Verification    int64         `json:"verification_ms"`
	Other           int64         `json:"other_ms"`
	Total           int64         `json:"total_ms"`
	Under300s       *bool         `json:"under_300s"`
	Candidates      int           `json:"candidates"`
	ModelAttempts   int           `json:"model_attempts"`
	FullAttempts    int           `json:"full_attempts"`
	Supplements     int           `json:"supplements"`
	Attempts        []AttemptTime `json:"attempts"`
	Resumptions     []Interval    `json:"resumptions"`
	Resumption      int64         `json:"resumption_ms"`
}

type Interval struct {
	Started int64  `json:"started_ms"`
	Ended   *int64 `json:"ended_ms"`
	Elapsed int64  `json:"elapsed_ms"`
	Outcome string `json:"outcome"`
}
type AttemptTime struct {
	Step   string `json:"step"`
	Number int    `json:"number"`
	Interval
}

var ErrTimeline = errors.New("inconsistent timing records")
var runIDPattern = regexp.MustCompile("^[a-f0-9]{32}$")

// ReadTiming never initializes a missing database or upgrades a legacy schema.
// A deferred transaction pins a single WAL snapshot without taking the worker lock.
func ReadTiming(ctx context.Context, project, state, id string) (*Timing, error) {
	if !identifier.MatchString(id) {
		return nil, sql.ErrNoRows
	}
	_, fingerprint, err := loadPolicy(project, state)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(state, "state.db")
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0077 != 0 {
		return nil, errors.New("missing or unsafe state")
	}
	uri := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite3", uri.String()+"?mode=ro&_busy_timeout=5000")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	t := &Timing{ID: id, Benchmark: "unverified", Attempts: []AttemptTime{}, Resumptions: []Interval{}}
	var policy string
	err = tx.QueryRowContext(ctx, `SELECT j.state,j.run,j.confirmed,j.claimed,r.delivered,j.policy
 FROM jobs j LEFT JOIN receipts r USING(run) WHERE j.id=?`, id).Scan(&t.State, &t.Run, &t.Confirmed, &t.Claimed, &t.Delivered, &policy)
	if err != nil {
		return nil, err
	}
	t.Observed = time.Now().UnixMilli()
	t.PolicyChanged = policy != fingerprint
	if t.Run != nil {
		if err = t.readIntervals(ctx, tx); err != nil {
			return nil, err
		}
	}
	if err = t.calculate(); err != nil {
		return nil, err
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || after.Mode().Perm()&0077 != 0 {
		return nil, errors.New("state changed")
	}
	_, latest, err := loadPolicy(project, state)
	if err != nil || latest != fingerprint {
		return nil, errors.New("policy changed")
	}
	return t, nil
}

func (t *Timing) readIntervals(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT step,number,started,ended,outcome FROM attempts WHERE run=? ORDER BY rowid", *t.Run)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a AttemptTime
		if err = rows.Scan(&a.Step, &a.Number, &a.Started, &a.Ended, &a.Outcome); err != nil {
			return err
		}
		t.Attempts = append(t.Attempts, a)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var exists bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='resumptions')").Scan(&exists); err != nil || !exists {
		return err
	}
	rows, err = tx.QueryContext(ctx, "SELECT resumed,finished,outcome FROM resumptions WHERE run=? ORDER BY rowid", *t.Run)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r Interval
		if err = rows.Scan(&r.Started, &r.Ended, &r.Outcome); err != nil {
			return err
		}
		t.Resumptions = append(t.Resumptions, r)
	}
	return rows.Err()
}

// The journal records interruption at detection, so these wall times can
// include offline waiting. Never replace missing final timestamps with zero.
func (i *Interval) measure(previous, limit int64) (int64, error) {
	end := limit
	switch i.Outcome {
	case "running":
		if i.Ended != nil {
			return 0, ErrTimeline
		}
	case "ok", "interrupted", "failed":
		if i.Ended == nil {
			return 0, ErrTimeline
		}
		end = *i.Ended
	default:
		return 0, ErrTimeline
	}
	if i.Started < previous || end < i.Started || end > limit {
		return 0, ErrTimeline
	}
	i.Elapsed = end - i.Started
	return end, nil
}

func (t *Timing) calculate() error {
	end := t.Observed
	switch t.State {
	case "queued", "active", "blocked":
		if t.Delivered != nil {
			return ErrTimeline
		}
	case "delivered":
		if t.Delivered == nil || *t.Delivered > end {
			return ErrTimeline
		}
		end = *t.Delivered
	default:
		return ErrTimeline
	}
	if t.Confirmed <= 0 || t.Confirmed > end {
		return ErrTimeline
	}
	t.Total = end - t.Confirmed
	if t.State == "queued" {
		if t.Run != nil || t.Claimed != nil {
			return ErrTimeline
		}
		t.Queue = t.Total
		return nil
	}
	if t.Run == nil || !runIDPattern.MatchString(*t.Run) || t.Claimed == nil || *t.Claimed < t.Confirmed || *t.Claimed > end {
		return ErrTimeline
	}
	t.Queue = *t.Claimed - t.Confirmed
	prev := *t.Claimed
	// Validate journal order rather than sorting away a backwards clock jump.
	stages := []string{"plan", "code", "full", "private", "review", "supplement", "reassess"}
	stage, number := 0, 1
	for n := range t.Attempts {
		a := &t.Attempts[n]
		if stage >= len(stages) || a.Step != stages[stage] || a.Number != number || a.Ended == nil && (t.State != "active" || n != len(t.Attempts)-1) {
			return ErrTimeline
		}
		var err error
		if prev, err = a.measure(prev, end); err != nil {
			return err
		}
		switch a.Step {
		case "full", "private", "supplement":
			t.Verification += a.Elapsed
			if a.Step == "full" {
				t.FullAttempts++
			}
			if a.Step == "supplement" {
				t.Supplements++
			}
		default:
			t.Model += a.Elapsed
			t.ModelAttempts++
		}
		number++
		if a.Outcome == "ok" {
			stage++
			number = 1
			switch a.Step {
			case "code":
				t.Candidates++
				t.CandidateFrozen = a.Ended
			case "review", "reassess":
				t.Verdict = a.Ended
			}
		}
	}
	t.Other = t.Total - t.Queue - t.Model - t.Verification
	if t.Delivered != nil {
		if (stage != 5 && stage != 7) || number != 1 {
			return ErrTimeline
		}
		under := t.Total < 300_000
		t.Under300s = &under
	}
	// Reconciliation is a separate view of elapsed time, never a fifth
	// additive bucket. Receipt publication atomically ends recovery.
	prev = *t.Claimed
	for n := range t.Resumptions {
		r := &t.Resumptions[n]
		if r.Ended == nil && (t.State != "active" || n != len(t.Resumptions)-1) {
			return ErrTimeline
		}
		var err error
		if prev, err = r.measure(prev, end); err != nil {
			return err
		}
		t.Resumption += r.Elapsed
	}
	return nil
}
