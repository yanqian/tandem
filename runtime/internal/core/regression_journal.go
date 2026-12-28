package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

type RegressionReport struct {
	Commits  []RegressionCommit `json:"commits"`
	Affected []string           `json:"affected"`
}

type RegressionCommit struct {
	ID         string   `json:"id"`
	Revision   string   `json:"revision"`
	State      string   `json:"state"`
	Attempts   int      `json:"attempts"`
	Started    int64    `json:"started_ms,omitempty"`
	Ended      int64    `json:"ended_ms,omitempty"`
	Checks     int      `json:"checks"`
	Failed     []string `json:"failed,omitempty"`
	FullFailed bool     `json:"full_failed,omitempty"`
	FixedBy    string   `json:"fixed_by,omitempty"`
}

// A suite is identified by its originating receipt (through the ordered
// prefix), the precise check in the final candidate, and the probe digest.
type regressionCase struct {
	Owner, Step, Source string
}
type regressionInput struct {
	Revision, Receipt, Prefix, Runtime, Policy, Tool string
	Suites                                           []regressionCase
}
type regressionResult struct {
	Outcome, Log, Detail string
}

// Rows are append-only. A terminal event binds the exact start through
// Previous. A resolution binds two sealed executions without changing either.
type regressionEvent struct {
	Seq                  int
	Previous, Run, State string
	At                   int64
	Input                *regressionInput   `json:",omitempty"`
	Results              []regressionResult `json:",omitempty"`
	Failure, Fix         string             `json:",omitempty"`
}
type regressionReceipt struct {
	s            snapshot
	intent       binding
	seal, prefix string
	delivered    int64
	view         RegressionCommit
	input        *regressionInput
	last         string
}
type regressionHistory struct {
	queue     []*regressionReceipt
	byRun     map[string]*regressionReceipt
	contracts map[string]Contract
	partial   []regressionResult
	open      *regressionReceipt
	seq       int
	head      string
}

var errRegression = errors.New("incomplete or changed regression evidence")

func readRegression(q reader) (*regressionHistory, error) {
	h := &regressionHistory{byRun: map[string]*regressionReceipt{}, contracts: map[string]Contract{}}
	rows, err := q.Query(`SELECT j.snapshot, j.id, r.run,r.revision, r.delivered, r.seal,i.body
 FROM receipts r JOIN intents i USING(run) JOIN jobs j USING(run) WHERE j.state='delivered' ORDER BY r.seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prefix := ""
	for rows.Next() {
		var raw, body []byte
		var run string
		r := new(regressionReceipt)
		if err = rows.Scan(&raw, &r.view.ID, &run, &r.view.Revision, &r.delivered, &r.seal, &body); err != nil {
			return nil, err
		}
		if json.Unmarshal(raw, &r.s) != nil || json.Unmarshal(body, &r.intent) != nil || r.intent.Run != run || r.s.Run != run || r.s.Contract.ID != r.view.ID ||
			r.intent.Git.Commit != r.view.Revision || r.intent.Snapshot != hash(raw) || r.seal != hash(body) || !identifier.MatchString(r.view.ID) || !runIDPattern.MatchString(run) {
			return nil, errRegression
		}
		r.prefix = hash(encode([]string{prefix, r.seal}))
		prefix = r.prefix
		r.view.State = "pending"
		h.queue = append(h.queue, r)
		h.byRun[run] = r
		h.contracts[r.view.ID] = r.s.Contract
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	// M9 and earlier journals have receipts, but no regression schema.
	// A partial schema indicates damage and must never look like a fresh queue.
	var tables int
	if err = q.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('regression_attempts','regression_head')").Scan(&tables); err != nil {
		return nil, err
	}
	if tables == 0 {
		return h, nil
	}
	if tables != 2 {
		return nil, errRegression
	}
	var storedSeq int
	var storedHead string
	if err = q.QueryRow("SELECT seq,seal FROM regression_head WHERE id=1").Scan(&storedSeq, &storedHead); err != nil {
		return nil, errRegression
	}
	rows, err = q.Query("SELECT seq,run,body,seal FROM regression_attempts ORDER BY seq")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n int
		var run, seal string
		var raw []byte
		var ev regressionEvent
		if err = rows.Scan(&n, &run, &raw, &seal); err != nil {
			return nil, err
		}
		if n != h.seq+1 || hash(raw) != seal || json.Unmarshal(raw, &ev) != nil || !bytes.Equal(raw, encode(ev)) || ev.Seq != n || ev.Run != run || ev.Previous != h.head || !h.accept(ev, seal) {
			return nil, errRegression
		}
		h.seq, h.head = n, seal
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if storedSeq != h.seq || storedHead != h.head {
		return nil, errRegression
	}
	return h, nil
}

// Replay the state machine as well as the seal chain. In particular neither
// a second start nor a subsequent success can replace an observed failure.
func (h *regressionHistory) accept(ev regressionEvent, seal string) bool {
	r := h.byRun[ev.Run]
	if r == nil || ev.At < r.delivered || ev.At < r.view.Ended {
		return false
	}
	v := &r.view
	if ev.State == "resolved" {
		if h.open != nil || v.State != "failed" || v.FixedBy != "" || ev.Failure != r.last || ev.Input != nil || len(ev.Results) != 0 {
			return false
		}
		for _, fix := range h.queue {
			if fix.last == ev.Fix && fix.view.State == "passed" && fix.view.Ended <= ev.At && fix.view.Ended >= v.Ended && fix.delivered >= r.delivered && coversFailure(r.input, fix.input) {
				v.FixedBy = fix.view.Revision
				return true
			}
		}
		return false
	}
	if ev.Failure != "" || ev.Fix != "" {
		return false
	}
	if ev.State == "running" {
		x := ev.Input
		if h.open != nil || v.State == "failed" || x == nil || len(ev.Results) != 0 || x.Revision != v.Revision || x.Receipt != r.seal || x.Prefix != r.prefix ||
			x.Runtime == "" || x.Policy == "" || x.Tool == "" || len(x.Suites) < 2 || x.Suites[0] != (regressionCase{Owner: v.ID, Step: "full"}) {
			return false
		}
		h.open = r
		r.input = x
		v.State, v.Started, v.Ended, v.Checks = "running", ev.At, 0, 0
		v.Attempts++
		return true
	}
	if h.open != r || ev.Input != nil || ev.At < v.Started || len(h.partial)+len(ev.Results) > len(r.input.Suites) {
		return false
	}
	// A confirmed assertion is journalled before the next suite can
	// start. A process death during later probes cannot erase it.
	results := append(h.partial, ev.Results...)
	if ev.State == "interrupted" {
		if len(results) != 0 {
			return false
		}
	} else {
		state := "passed"
		if len(results) < len(r.input.Suites) {
			state = "inconclusive"
		}
		for i, result := range results {
			suite := r.input.Suites[i]
			owner, ok := h.contracts[suite.Owner]
			if !ok {
				return false
			}
			switch result.Outcome {
			case "failed":
				if result.Detail != "" || validateCheck([]byte(negative+result.Log), suite.Step, owner) != nil {
					return false
				}
				state = "failed"
				if i == 0 {
					v.FullFailed = true
				}
				if !slices.Contains(v.Failed, suite.Owner) {
					v.Failed = append(v.Failed, suite.Owner)
				}
			case "passed":
				if result.Detail != "" || strings.HasPrefix(result.Log, negative) || validateCheck([]byte(result.Log), suite.Step, owner) != nil {
					return false
				}
			case "inconclusive":
				if result.Detail == "" {
					return false
				}
				if state != "failed" {
					state = "inconclusive"
				}
			default:
				return false
			}
		}
		if ev.State == "assertion" {
			if len(ev.Results) == 0 || results[len(results)-1].Outcome != "failed" {
				return false
			}
			h.partial = results
			v.State, v.Checks = "failed", len(results)
			return true
		}
		if state != ev.State {
			return false
		}
	}
	v.State, v.Ended, v.Checks = ev.State, ev.At, len(results)
	h.partial = nil
	r.last = seal
	h.open = nil
	return true
}

// Full covers all persistent tests. The private suite list of a later
// delivery must contain the entire immutable prefix of the failed version.
func coversFailure(failed, fix *regressionInput) bool {
	return failed != nil && fix != nil && len(fix.Suites) > len(failed.Suites) && bytes.Equal(encode(failed.Suites[1:]), encode(fix.Suites[1:len(failed.Suites)]))
}

func (h *regressionHistory) append(ctx context.Context, db *sql.DB, ev regressionEvent) error {
	ev.Seq, ev.Previous, ev.At = h.seq+1, h.head, time.Now().UnixMilli()
	body := encode(ev)
	seal := hash(body)
	if !h.accept(ev, seal) {
		return errRegression
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE regression_head SET seq=?,seal=? WHERE id=1 AND seq=? AND seal=?", ev.Seq, seal, h.seq, h.head)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errRegression
	}
	if _, err = tx.Exec("INSERT INTO regression_attempts(seq,run,body,seal) VALUES(?,?,?,?)", ev.Seq, ev.Run, body, seal); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	h.seq, h.head = ev.Seq, seal
	return nil
}

func (h *regressionHistory) impact() map[string]bool {
	bad := map[string]bool{}
	for i, r := range h.queue {
		if r.view.State != "failed" || r.view.FixedBy != "" {
			continue
		}
		bad[r.view.ID] = true
		if r.view.FullFailed {
			// The public Full transcript has no trusted mapping to owners.
			for _, earlier := range h.queue[:i] {
				bad[earlier.view.ID] = true
			}
		}
		for _, id := range r.view.Failed {
			bad[id] = true
		}
	}
	// Receipt order is topological, even when queue priorities changed.
	for _, r := range h.queue {
		for _, dep := range r.s.Contract.Depends {
			if bad[dep] {
				bad[r.view.ID] = true
			}
		}
	}
	return bad
}

func regressionImpact(tx *sql.Tx) (map[string]bool, error) {
	h, err := readRegression(tx)
	if err != nil {
		return nil, err
	}
	return h.impact(), nil
}

func ReadRegressionStatus(ctx context.Context, project, state string) (*RegressionReport, error) {
	e, err := open(project, state, true)
	if err != nil {
		return nil, err
	}
	defer e.Close()
	return e.RegressionStatus(ctx)
}

func (e *Engine) RegressionStatus(ctx context.Context) (*RegressionReport, error) {
	if err := e.current(); err != nil {
		return nil, err
	}
	return readJournal(ctx, e.repo.Dir, e.state, func(tx *sql.Tx, _ Policy, _ string) (*RegressionReport, error) {
		h, err := readRegression(tx)
		if err != nil {
			return nil, err
		}
		report := &RegressionReport{Commits: []RegressionCommit{}, Affected: []string{}}
		bad := h.impact()
		tool, _ := regressionTool()
		for _, r := range h.queue {
			v := r.view
			if v.State == "passed" && (r.input.Runtime != e.runtimeID || r.input.Policy != e.fingerprint || r.input.Tool != tool) {
				v.State = "stale"
			}
			report.Commits = append(report.Commits, v)
			if bad[v.ID] {
				report.Affected = append(report.Affected, v.ID)
			}
		}
		return report, nil
	})
}
