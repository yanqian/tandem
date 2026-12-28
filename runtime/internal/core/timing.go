package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Timing describes a journal snapshot. Neither Git validity nor independent
// correctness follows from recorded timestamps or a receipt row.
type Timing struct {
	derivedReview     bool
	preflightRequired bool
	selfReview        bool

	ID               string            `json:"id"`
	State            string            `json:"state"`
	Run              *string           `json:"run"`
	Benchmark        string            `json:"benchmark"`
	PolicyChanged    bool              `json:"policy_changed"`
	Confirmed        int64             `json:"confirmed_ms"`
	Claimed          *int64            `json:"claimed_ms"`
	CandidateFrozen  *int64            `json:"candidate_frozen_ms"`
	Verdict          *int64            `json:"verdict_ms"`
	Delivered        *int64            `json:"delivered_ms"`
	Observed         int64             `json:"observed_ms"`
	Early            bool              `json:"early,omitempty"`
	QueueOverlap     int64             `json:"queue_overlap_ms"`
	Queue            int64             `json:"queue_ms"`
	Model            int64             `json:"model_ms"`
	Verification     int64             `json:"verification_ms"`
	Other            int64             `json:"other_ms"`
	Total            int64             `json:"total_ms"`
	Under300s        *bool             `json:"under_300s"`
	Candidates       int               `json:"candidates"`
	CandidateTimings []CandidateTiming `json:"candidate_timings"`
	ModelAttempts    int               `json:"model_attempts"`
	FullAttempts     int               `json:"full_attempts"`
	Supplements      int               `json:"supplements"`
	Rechecks         int               `json:"rechecks"`
	ProbeCorrections int               `json:"probe_corrections,omitempty"`
	Attempts         []AttemptTime     `json:"attempts"`
	Resumptions      []Interval        `json:"resumptions"`
	Resumption       int64             `json:"resumption_ms"`
	Recoveries       []RecoveryGrant   `json:"recoveries,omitempty"`

	// ProbePreflight is included in Verification. Import repairs are
	// counted only after a successful recompile, before any candidate.
	ProbePreflight     int64 `json:"probe_preflight_ms"`
	ProbeImportRepairs int   `json:"probe_import_repairs"`
}

// CandidateTiming counts only frozen candidates. A retry of the same model
// step before a successful freeze remains visible in the attempt history.
type CandidateTiming struct {
	Number           int    `json:"number"`
	Frozen           int64  `json:"frozen_ms"`
	Verdict          *int64 `json:"verdict_ms"`
	Decision         string `json:"decision,omitempty"`
	Retries          int    `json:"retries"`
	ModelAttempts    int    `json:"model_attempts"`
	Model            int64  `json:"model_ms"`
	Verification     int64  `json:"verification_ms"`
	FullAttempts     int    `json:"full_attempts"`
	Supplements      int    `json:"supplements"`
	Rechecks         int    `json:"rechecks"`
	ProbeCorrections int    `json:"probe_corrections,omitempty"`
}

type Interval struct {
	Started int64  `json:"started_ms"`
	Ended   *int64 `json:"ended_ms"`
	Elapsed int64  `json:"elapsed_ms"`
	Outcome string `json:"outcome"`
}
type AttemptTime struct {
	collectorMissing bool
	Step             string `json:"step"`
	Number           int    `json:"number"`
	// An ok attempt can record a failed assertion or a negative verdict.
	TestFailed bool   `json:"test_failed,omitempty"`
	Decision   string `json:"decision,omitempty"`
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
	return readJournal(ctx, project, state, func(tx *sql.Tx, _ Policy, fingerprint string) (*Timing, error) {
		t := &Timing{ID: id, Benchmark: "unverified", Attempts: []AttemptTime{}, CandidateTimings: []CandidateTiming{}, Resumptions: []Interval{}}
		var policy string
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT j.state,j.run,j.confirmed,j.claimed,r.delivered,j.policy,j.snapshot
 FROM jobs j LEFT JOIN receipts r USING(run) WHERE j.id=?`, id).Scan(&t.State, &t.Run, &t.Confirmed, &t.Claimed, &t.Delivered, &policy, &raw)
		if err != nil {
			return nil, err
		}
		t.Observed = time.Now().UnixMilli()
		t.PolicyChanged = policy != fingerprint
		var s snapshot
		if t.Run != nil || raw != nil {
			if json.Unmarshal(raw, &s) != nil ||
				!s.validEdits(true) || !s.validSelfReview(true) ||
				(s.ObligationVersion != 0 && s.ObligationVersion != 1) ||
				(s.ObligationVersion == 0 && s.Contract.Engineering != nil) ||
				s.ReviewVersion != 0 && (s.ReviewVersion != 1 || s.RepairVersion != 1) ||
				s.PreflightVersion != 0 && (s.PreflightVersion != 1 || s.ReviewVersion != 1) {
				return nil, ErrTimeline
			}
			t.Early, t.derivedReview = s.Early, s.ReviewVersion == 1
			t.preflightRequired = s.PreflightVersion == 1
			t.selfReview = s.usesSelfReview()
		}
		if t.Run != nil {
			if err = t.readIntervals(ctx, tx, s); err != nil {
				return nil, err
			}
		}
		if err = t.calculate(); err != nil {
			return nil, err
		}
		return t, nil
	})
}

// A single deferred, read-only WAL transaction gives all report rows the
// same view without taking the worker lock or initializing missing state.
func readJournal[T any](ctx context.Context, project, state string, query func(*sql.Tx, Policy, string) (*T, error)) (*T, error) {
	p, fingerprint, err := loadPolicy(project, state)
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
	report, err := query(tx, p, fingerprint)
	if err != nil {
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
	return report, nil
}

func (t *Timing) readIntervals(ctx context.Context, tx *sql.Tx, s snapshot) error {
	rows, err := tx.QueryContext(ctx, `SELECT a.step,a.number,a.started,a.ended,a.outcome,r.value,
 CASE WHEN a.outcome='failed' AND (a.step='private' OR a.step LIKE 'private.%') THEN a.detail END
 FROM attempts a LEFT JOIN results r
 ON a.run=r.run AND a.step=r.step AND a.number=r.attempt
 AND a.step NOT IN ('plan','code') AND a.step NOT LIKE 'repair.%'
 WHERE a.run=? ORDER BY a.rowid`, *t.Run)
	if err != nil {
		return err
	}
	defer rows.Close()
	var amended, fixtureAmended bool
	var criterion string
	var absent []string
	for rows.Next() {
		var a AttemptTime
		var raw, detail []byte
		if err = rows.Scan(&a.Step, &a.Number, &a.Started, &a.Ended, &a.Outcome, &raw, &detail); err != nil {
			return err
		}
		// Carry only fixed labels, counters and the check failure bit across
		// the reporting boundary, never source or model explanations.
		kind, _, _ := strings.Cut(a.Step, ".")
		if len(detail) > 0 && s.ObligationVersion == 1 && s.Policy.CLI == "" {
			var f privateFailure
			if json.Unmarshal(detail, &f) == nil && f.Class == collectorMissing && len(f.Output) == 0 {
				a.collectorMissing = true
				absent = append(absent, hash(detail))
			}
		}
		if a.Outcome == "ok" {
			switch kind {
			case "collection":
				step := "private" + strings.TrimPrefix(a.Step, "collection")
				expected := collectionDecision{step, "INCONCLUSIVE", collectorMissing, absent}
				if len(absent) != 2 || string(raw) != string(encode(expected)) {
					return ErrTimeline
				}
				a.Decision = expected.Verdict
			case "fixture":
				v, err := decodeFixture(raw, s.Contract)
				if err != nil || !t.selfReview {
					return ErrTimeline
				}
				a.Decision = v.Decision
				fixtureAmended = v.Decision == "AMEND"
			case "preflight":
				if !t.preflightRequired || len(raw) == 0 {
					return ErrTimeline
				}
				v, err := decodePreflight(raw, s.Contract)
				if err != nil {
					return ErrTimeline
				}
				if v.Revised != "" {
					t.ProbeImportRepairs++
				}
			case "full", "private", "corrected", "supplement", "recheck":
				if len(raw) == 0 || t.derivedReview && validateCheck(raw, a.Step, s.Contract) != nil {
					return ErrTimeline
				}
				if kind == "full" {
					absent = nil
				}
				if kind == "corrected" {
					amended = true
				}
				a.TestFailed = failedCheck(raw)
			case "diagnose", "confirm":
				var v struct {
					Action    string `json:"action"`
					Criterion string `json:"criterion"`
				}
				if json.Unmarshal(raw, &v) != nil {
					return ErrTimeline
				}
				if kind == "diagnose" && v.Action == "AMEND" {
					criterion = v.Criterion
				}
				a.Decision = v.Action
			case "review", "reassess", "reconsider":
				if t.derivedReview {
					v, err := decodeReview(raw, s.Contract, s)
					if err != nil || (v.FixtureReview != nil) != fixtureAmended ||
						fixtureAmended && !fixtureEvidence(v.FixtureReview.Evidence, s.Contract) ||
						(v.DiagnosticReview != nil) != (kind == "reconsider") ||
						(v.ImportReview != nil) != (t.ProbeImportRepairs > 0) ||
						(v.Revision != nil) != amended || amended && validateRevision(v, criterion) != nil {
						return ErrTimeline
					}
					a.Decision = v.Verdict
					break
				}
				var v struct {
					Verdict string `json:"verdict"`
				}
				if json.Unmarshal(raw, &v) != nil || !validDecision(v.Verdict) {
					return ErrTimeline
				}
				a.Decision = v.Verdict
			}
		}
		t.Attempts = append(t.Attempts, a)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	grants, err := readGrants(tx, *t.Run)
	if err != nil {
		return ErrTimeline
	}
	for _, g := range grants {
		t.Recoveries = append(t.Recoveries, g.RecoveryGrant)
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
	// Explicit grants are instantaneous decisions between actual attempts.
	// Validate the step before exposing any field from the private journal.
	pos := 0
	for _, g := range t.Recoveries {
		if t.Claimed == nil || g.Authorized < *t.Claimed || g.Authorized > end {
			return ErrTimeline
		}
		for pos < len(t.Attempts) && (t.Attempts[pos].Step != g.Step || t.Attempts[pos].Number != g.Attempt) {
			pos++
		}
		if pos == len(t.Attempts) || t.Attempts[pos].Outcome != "failed" || t.Attempts[pos].Ended == nil || *t.Attempts[pos].Ended > g.Authorized {
			return ErrTimeline
		}
		pos++
		if pos < len(t.Attempts) && (t.Attempts[pos].Started < g.Authorized || t.Attempts[pos].Step != g.Step) {
			return ErrTimeline
		}
	}
	if t.State == "queued" {
		if (t.Run != nil) != t.Early || t.Claimed != nil || t.Early && !runIDPattern.MatchString(*t.Run) {
			return ErrTimeline
		}
		t.Queue = t.Total
		if t.Early {
			return t.measureAttempts(end)
		}
		return nil
	}
	if t.Run == nil || !runIDPattern.MatchString(*t.Run) || t.Claimed == nil || *t.Claimed < t.Confirmed || *t.Claimed > end {
		return ErrTimeline
	}
	t.Queue = *t.Claimed - t.Confirmed
	if err := t.measureAttempts(end); err != nil {
		return err
	}
	t.Other = t.Total - t.Queue - t.Model - t.Verification + t.QueueOverlap
	if t.Delivered != nil {
		under := t.Total < 300_000
		t.Under300s = &under
	}
	// Reconciliation is a separate view of elapsed time, never a fifth
	// additive bucket. Receipt publication atomically ends recovery.
	prev := *t.Claimed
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

// Walk the journal in insertion order. Only a successful freeze creates a
// candidate and only an independent rejection permits a new repair round.
func (t *Timing) measureAttempts(end int64) error {
	claim := end
	if t.Claimed != nil {
		claim = *t.Claimed
	}
	prev := claim
	if t.Early {
		prev = t.Confirmed
	}
	step, round, number := "plan", 0, 1
	var required []int // candidate numbers with a supplementary probe
	var pending []int
	var current *CandidateTiming
	// A confirmed correction can replace only this candidate's private
	// observation. Full and supplementary failures survive until a new freeze.
	var failed, privateFailed, approved, diagnosed bool
	missing := 0
	afterPrivate := func() string {
		if len(pending) != 0 {
			return "recheck"
		}
		return "review"
	}
	for n := range t.Attempts {
		a := &t.Attempts[n]
		expected := stepName(step, round)
		if step == "recheck" {
			expected = recheckName(round, pending[0])
		}
		if step != "plan" && (t.Claimed == nil || a.Started < claim) {
			return ErrTimeline
		}
		if step == "" || round > maxRepairs || a.Step != expected || a.Number != number ||
			a.Ended == nil && ((t.State != "active" && t.State != "queued") || n != len(t.Attempts)-1) {
			return ErrTimeline
		}
		var err error
		if prev, err = a.measure(prev, end); err != nil {
			return err
		}
		if step == "plan" && a.Started < claim {
			t.QueueOverlap += min(prev, claim) - a.Started
		}
		// Keep the cost of failed coding attempts, but count the candidate
		// only once coding has actually frozen a new tree.
		if (step == "code" || step == "repair") && number == 1 {
			current = &CandidateTiming{Number: round + 1}
		}
		if current != nil && number > 1 {
			current.Retries++
		}
		switch step {
		case "preflight":
			// Only interruptions can resume. The one allowed import repair
			// and recompile are both part of this attempt.
			if a.Outcome == "failed" && n != len(t.Attempts)-1 {
				return ErrTimeline
			}
			t.ProbePreflight += a.Elapsed
			t.Verification += a.Elapsed
		case "full", "private", "corrected", "supplement", "recheck", "collection":
			current.Verification += a.Elapsed
			t.Verification += a.Elapsed
			switch step {
			case "full":
				t.FullAttempts++
				current.FullAttempts++
			case "recheck":
				t.Rechecks++
				current.Rechecks++
			case "supplement":
				t.Supplements++
				current.Supplements++
			}
		default:
			t.Model += a.Elapsed
			t.ModelAttempts++
			if current != nil {
				current.Model += a.Elapsed
				current.ModelAttempts++
			}
		}
		if a.Outcome != "ok" {
			if step == "private" && !failed && a.Outcome == "failed" {
				if !a.collectorMissing {
					missing = -1
				} else if missing >= 0 {
					missing++
				}
				if missing == 2 {
					step, number = "collection", 1
					continue
				}
			}
			number++
			continue
		}
		number = 1
		switch step {
		case "plan":
			step = "code"
			if t.preflightRequired {
				step = "preflight"
				if t.selfReview && n+1 < len(t.Attempts) && t.Attempts[n+1].Step == "fixture" {
					step = "fixture"
				}
			}
		case "fixture":
			switch a.Decision {
			case "AMEND", "KEEP":
				step = "preflight"
			case "INCONCLUSIVE":
				step = ""
			default:
				return ErrTimeline
			}
		case "preflight":
			step = "code"
		case "code", "repair":
			failed, privateFailed = false, false
			t.Candidates++
			t.CandidateFrozen, t.Verdict = a.Ended, nil
			current.Frozen = *a.Ended
			t.CandidateTimings = append(t.CandidateTimings, *current)
			current = &t.CandidateTimings[round]
			step = "full"
		case "collection":
			if a.Decision != "INCONCLUSIVE" {
				return ErrTimeline
			}
			t.Verdict = a.Ended
			current.Verdict, current.Decision = a.Ended, a.Decision
			step = ""
		case "full":
			missing = 0
			failed = a.TestFailed
			step = "private"
		case "private":
			privateFailed = a.TestFailed
			pending = required
			step = afterPrivate()
			if t.derivedReview && !failed && privateFailed && !diagnosed &&
				n+1 < len(t.Attempts) && t.Attempts[n+1].Step == stepName("diagnose", round) {
				step = "diagnose"
				diagnosed = true
			}
		case "diagnose", "confirm":
			switch a.Decision {
			case "AMEND":
				if step == "diagnose" {
					step = "confirm"
				} else {
					step = "corrected"
				}
			case "KEEP":
				if step == "diagnose" {
					step = afterPrivate()
				} else {
					step = ""
				}
			case "UNRESOLVED":
				step = ""
			default:
				return ErrTimeline
			}
		case "corrected":
			privateFailed = a.TestFailed
			t.ProbeCorrections++
			current.ProbeCorrections++
			step = afterPrivate()
		case "recheck":
			failed = failed || a.TestFailed
			pending = pending[1:]
			step = afterPrivate()
		case "supplement":
			failed = failed || a.TestFailed
			required = append(required, round+1)
			step = "reassess"
		case "review", "reassess", "reconsider":
			contradiction := t.derivedReview && a.Decision == "PASS" && (failed || privateFailed)
			if contradiction {
				a.Decision = "INCONCLUSIVE"
			}
			t.Verdict = a.Ended
			current.Verdict, current.Decision = a.Ended, a.Decision
			switch a.Decision {
			case "PASS":
				approved = !failed && !privateFailed
				step = ""
			case "REJECT":
				if t.selfReview && step != "reconsider" && !failed && !privateFailed && n+1 < len(t.Attempts) && t.Attempts[n+1].Step == stepName("reconsider", round) {
					step = "reconsider"
					continue
				}
				step = "repair"
				round++
			case "INCONCLUSIVE":
				if step == "review" && !contradiction {
					step = "supplement"
				} else {
					step = ""
				}
			default:
				return ErrTimeline
			}
		}
	}
	if t.Delivered != nil && !approved {
		return ErrTimeline
	}
	return nil
}
