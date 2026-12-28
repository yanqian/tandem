package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"tandem.local/runtime/internal/codex"
	"tandem.local/runtime/internal/gocheck"
)

// Authorizations are not model calls or check attempts. They have their own
// rows but are bound into the attempt head and hence the delivery receipt.
const recoveryDDL = `
CREATE TABLE IF NOT EXISTS recovery_grants(
 run TEXT NOT NULL,step TEXT NOT NULL,attempt INTEGER NOT NULL,
 authorized INTEGER NOT NULL,class TEXT NOT NULL,action TEXT NOT NULL,binding TEXT NOT NULL,
 PRIMARY KEY(run,step),
 FOREIGN KEY(run,step,attempt) REFERENCES attempts(run,step,number)
);`

const (
	retryStep    = "retry"
	replaceAgent = "replace-agent"
)

var errRecovery = errors.New("recovery requires intact evidence and the authorized action for the blocked step")

// Recovery contains only validated public identifiers, fixed labels and
// counts. In particular, neither errors nor raw attempt output are returned.
type Recovery struct {
	ID         string `json:"id"`
	Run        string `json:"run"`
	State      string `json:"state"`
	Confirmed  int64  `json:"confirmed_ms"`
	Claimed    int64  `json:"claimed_ms"`
	Step       string `json:"step"`
	Attempt    int    `json:"attempt"`
	Retained   int    `json:"retained_steps"`
	Class      string `json:"class"`
	Action     string `json:"action,omitempty"`
	Authorized bool   `json:"authorized"`
}

type RecoveryGrant struct {
	Step       string `json:"step"`
	Attempt    int    `json:"after_attempt"`
	Authorized int64  `json:"authorized_ms"`
	Class      string `json:"class"`
	Action     string `json:"action"`
}

type recoveryGrant struct {
	RecoveryGrant
	Binding string
}

func readGrants(q reader, run string) ([]recoveryGrant, error) {
	var exists bool
	if err := q.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='recovery_grants')").Scan(&exists); err != nil || !exists {
		return nil, err // A legacy read-only journal has no grants.
	}
	rows, err := q.Query("SELECT step,attempt,authorized,class,action,binding FROM recovery_grants WHERE run=? ORDER BY rowid", run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var grants []recoveryGrant
	for rows.Next() {
		var g recoveryGrant
		if err := rows.Scan(&g.Step, &g.Attempt, &g.Authorized, &g.Class, &g.Action, &g.Binding); err != nil {
			return nil, err
		}
		if g.Attempt <= 0 || g.Authorized <= 0 || g.Action == "" || g.Action != recoveryAction(g.Step, g.Class) {
			return nil, errRecovery
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

func recoveryDigest(q reader, run, head string) (string, error) {
	grants, err := readGrants(q, run)
	if err != nil {
		return "", err
	}
	if len(grants) == 0 {
		return head, nil
	}
	return hash(encode(struct {
		Attempts string
		Grants   []recoveryGrant
	}{head, grants})), nil
}

// Record the failure type at the trusted boundary. Never infer intent from
// model text, stderr, a candidate's logs or the public issue description.
type privateFailure struct {
	Class, Binding, Detail string
	Output                 []byte
}

func failureClass(step string, validation bool, err error, result, events []byte) string {
	if isModelStep(step) {
		switch {
		case validation:
			return "agent_response"
		case codex.RateLimited(events):
			return "rate_limited"
		case errors.Is(err, context.DeadlineExceeded):
			return "agent_timeout"
		default:
			return "agent_execution"
		}
	}
	// A preflight embeds the one permitted import correction and recompile.
	// Never grant a second correction or reinterpret an incomplete transcript.
	if step == "preflight" {
		return "private_compilation"
	}
	if !validation && len(result) == 0 && gocheck.CollectorUnavailable(err) {
		return collectorMissing
	}
	if !validation && errors.Is(err, context.DeadlineExceeded) && !failedCheck(result) && !bytes.Contains(result, []byte("FAIL")) {
		return "check_timeout"
	}
	return "check_incomplete"
}

func recoveryAction(step, class string) string {
	if isModelStep(step) {
		switch class {
		case "agent_response", "agent_execution", "agent_timeout":
			return replaceAgent
		case "rate_limited":
			return retryStep
		}
	} else if step != "preflight" && class == "check_timeout" {
		return retryStep
	}
	return ""
}

// A lookahead plan may have failed before claim. Its inputs depend only on
// the pre-claim snapshot. All grants additionally bind the claimed snapshot.
func (r *run) taskBinding(step, key string) string {
	return hash(encode(struct{ Run, Step, Previous, Input string }{r.s.Run, step, r.prev, key}))
}
func grantBinding(s snapshot, claimed int64, task string) string {
	return hash(encode(struct {
		Snapshot, Task string
		Claimed        int64
	}{hash(encode(s)), task, claimed}))
}

type missingTask struct {
	step, key string
	tries     int
}

func (m missingTask) Error() string { return "missing task evidence: " + m.step }

func (r *run) grant(step string) (*recoveryGrant, error) {
	if r.grants == nil {
		list, err := readGrants(r.e.db, r.s.Run)
		if err != nil {
			return nil, err
		}
		r.grants = make(map[string]*recoveryGrant)
		for i := range list {
			r.grants[list[i].Step] = &list[i]
		}
	}
	return r.grants[step], nil
}

// Reconstruct the exact failed frontier even on receipt replay. The one
// extra chance belongs to that step alone; interruptions consume no budget.
func (r *run) checkGrant(g *recoveryGrant, task string, tries int) error {
	var claimed, ended int64
	var failed int
	var raw []byte
	err := r.e.db.QueryRow(`SELECT j.claimed,a.ended,a.detail,
 (SELECT count(*) FROM attempts x WHERE x.run=a.run AND x.step=a.step AND x.outcome='failed' AND x.number<=a.number)
 FROM attempts a JOIN jobs j USING(run)
 WHERE a.run=? AND a.step=? AND a.number=? AND a.outcome='failed'`, r.s.Run, g.Step, g.Attempt).Scan(&claimed, &ended, &raw, &failed)
	var f privateFailure
	if err != nil || failed != tries || g.Authorized < claimed || g.Authorized < ended || g.Binding != grantBinding(r.s, claimed, task) ||
		json.Unmarshal(raw, &f) != nil || f.Binding != task || f.Class != g.Class {
		return errRecovery
	}
	return nil
}

// ReadRecovery never opens a write connection, prepares an agent, or invokes
// a check. It shares the project lock with the worker to pin Git and SQLite.
func ReadRecovery(ctx context.Context, project, state, id string) (*Recovery, error) {
	e, err := open(project, state, true)
	if err != nil {
		return nil, err
	}
	defer e.Close()
	v, err := e.Recovery(ctx, id)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func (e *Engine) Recovery(ctx context.Context, id string) (Recovery, error) {
	return e.recoverRun(ctx, id, "")
}

// Recover only authorizes the next worker. No external effect can occur
// between authorization and setting the same Run active.
func (e *Engine) Recover(ctx context.Context, id, action string) (Recovery, error) {
	if action != retryStep && action != replaceAgent {
		return Recovery{}, errRecovery
	}
	return e.recoverRun(ctx, id, action)
}

func (e *Engine) recoverRun(ctx context.Context, id, action string) (Recovery, error) {
	var zero Recovery
	if !identifier.MatchString(id) {
		return zero, errRecovery
	}
	lock, err := e.lock()
	if err != nil {
		return zero, err
	}
	defer releaseWorkerLock(lock)
	if err = e.current(); err != nil {
		return zero, err
	}
	s, err := e.boundRun("blocked", id)
	if err == sql.ErrNoRows && action == "" {
		return e.inspectStopped(ctx, id)
	}
	if err != nil || s.Contract.validate() != nil || !runIDPattern.MatchString(s.Run) {
		return zero, errRecovery
	}
	if err = e.recoveryBase(ctx, s); err != nil {
		return zero, err
	}
	seal, err := verifyAttempts(e.db, s.Run)
	if err != nil {
		return zero, err
	}
	t, err := ReadTiming(ctx, e.repo.Dir, e.state, id)
	if err != nil || t.State != "blocked" || t.Claimed == nil || len(t.Attempts) == 0 {
		return zero, errRecovery
	}
	last := t.Attempts[len(t.Attempts)-1]
	out := Recovery{ID: id, Run: s.Run, Confirmed: s.Confirmed, Claimed: *t.Claimed, State: "blocked", Step: last.Step, Attempt: last.Number}
	var issue string
	var successes int
	err = e.db.QueryRowContext(ctx, `SELECT issue,(SELECT count(*) FROM results WHERE run=j.run),
 (SELECT count(*) FROM attempts WHERE run=j.run AND outcome='ok')
 FROM jobs j WHERE j.run=? AND NOT EXISTS (SELECT 1 FROM intents WHERE run=j.run)
 AND NOT EXISTS (SELECT 1 FROM receipts WHERE run=j.run)`, s.Run).Scan(&issue, &out.Retained, &successes)
	if err != nil || successes != out.Retained {
		return zero, errRecovery
	}

	// Walk the original state machine up to exactly one missing operation.
	// A valid terminal decision is never an invitation to ask another agent.
	r := run{e: e, s: s, readonly: true}
	_, err = r.pipeline(ctx)
	var reject rejection
	var missing missingTask
	var binding string
	switch {
	case errors.As(err, &reject):
		if r.cursor != successes || reject.why != issue || last.Outcome != "ok" {
			return zero, errRecovery
		}
		switch reject.why {
		case "independent rejection after three repairs; inspect retained evidence":
			out.Class = "repair_budget_exhausted"
		case "independent rejection without a confirmed repair target", "unverified repair target":
			out.Class = "independent_rejection"
		case collectionIssue:
			out.Class = collectorMissing
		case "independent verdict: INCONCLUSIVE", "unusable supplementary probe":
			out.Class = "inconclusive"
		default:
			out.Class = "verification_blocked"
		}
	case errors.As(err, &missing):
		if missing.step != last.Step || last.Outcome != "failed" || r.cursor != successes+1 ||
			issue != missing.step+" failed; see private attempt log" {
			return zero, errRecovery
		}
		var raw []byte
		var failed int
		err = e.db.QueryRowContext(ctx, `SELECT detail,(SELECT count(*) FROM attempts WHERE run=? AND step=? AND outcome='failed')
 FROM attempts WHERE run=? AND step=? AND number=?`, s.Run, last.Step, s.Run, last.Step, last.Number).Scan(&raw, &failed)
		var f privateFailure
		if err != nil || failed != missing.tries || json.Unmarshal(raw, &f) != nil || f.Binding != r.taskBinding(last.Step, missing.key) {
			return zero, errRecovery
		}
		out.Class = f.Class
		out.Action = recoveryAction(last.Step, f.Class)
		if out.Action == "" && f.Class != "private_compilation" && f.Class != "check_incomplete" && f.Class != collectorMissing {
			return zero, errRecovery
		}
		if r.grants[last.Step] != nil {
			out.Action = ""
			out.Class = "recovery_exhausted"
		}
		binding = grantBinding(s, out.Claimed, f.Binding)
	default:
		return zero, errRecovery
	}
	if action == "" {
		return out, nil
	}
	if action != out.Action {
		return zero, errRecovery
	}
	if err = e.current(); err != nil {
		return zero, err
	}
	err = mutateAttempts(ctx, e.db, s.Run, func(tx *sql.Tx) error {
		if err := recoveryDependencies(tx, s); err != nil {
			return err
		}
		var unchanged bool
		if err := tx.QueryRow(`SELECT seal=? FROM attempt_heads WHERE run=?`, seal, s.Run).Scan(&unchanged); err != nil || !unchanged {
			return errRecovery
		}
		now := time.Now().UnixMilli()
		if now < t.Observed {
			return ErrTimeline
		}
		res, err := tx.Exec(`UPDATE jobs SET state='active',issue=''
 WHERE run=? AND state='blocked' AND issue=? AND snapshot=? AND claimed=? AND confirmed=? AND contract=? AND policy=?
 AND NOT EXISTS (SELECT 1 FROM jobs WHERE state='active')
 AND NOT EXISTS (SELECT 1 FROM intents WHERE run=jobs.run)`,
			s.Run, issue, encode(s), out.Claimed, s.Confirmed, encode(s.Contract), s.PolicyHash)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errRecovery
		}
		_, err = tx.Exec(`INSERT INTO recovery_grants(run,step,attempt,authorized,class,action,binding)
 VALUES (?,?,?,?,?,?,?)`, s.Run, out.Step, out.Attempt, now, out.Class, out.Action, binding)
		return err
	})
	if err != nil {
		return zero, err
	}
	out.State, out.Authorized = "active", true
	return out, nil
}

// The project lock excludes another worker. The separate regression lane
// may still invalidate an upstream result, including after authorization.
func (e *Engine) recoveryBase(ctx context.Context, s snapshot) error {
	head, err := e.repo.Head(ctx)
	if err != nil || head != s.Head {
		return errRecovery
	}
	tip, deps, err := e.history(ctx, true)
	if err != nil || tip != s.Tip || len(s.Upstream) != len(s.Contract.Depends) ||
		(tip == "" && s.Base != head) || (tip != "" && s.Base != tip) {
		return errRecovery
	}
	for _, dep := range s.Contract.Depends {
		if deps[dep] == "" || deps[dep] != s.Upstream[dep] {
			return errRecovery
		}
	}
	if len(s.Contract.Depends) == 0 {
		return nil
	}
	tx, err := e.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return recoveryDependencies(tx, s)
}

func recoveryDependencies(tx *sql.Tx, s snapshot) error {
	affected, err := regressionImpact(tx)
	if err != nil {
		return err
	}
	for _, dep := range s.Contract.Depends {
		if affected[dep] {
			return errRecovery
		}
	}
	return nil
}

// An active row alone says nothing about liveness. The caller already holds
// the project lock. Only the worker may reconcile an unfinished operation,
// including an update-ref that took effect just before process death.
func (e *Engine) inspectStopped(ctx context.Context, id string) (Recovery, error) {
	var zero Recovery
	s, err := e.boundRun("active", id)
	if err != nil || s.Contract.validate() != nil || !runIDPattern.MatchString(s.Run) {
		return zero, errRecovery
	}
	if _, err = verifyAttempts(e.db, s.Run); err != nil {
		return zero, err
	}
	t, err := ReadTiming(ctx, e.repo.Dir, e.state, id)
	if err != nil || t.State != "active" || t.Claimed == nil {
		return zero, errRecovery
	}
	out := Recovery{ID: id, Run: s.Run, State: "active", Confirmed: s.Confirmed, Claimed: *t.Claimed, Action: "resume", Step: "delivery", Class: "delivery_pending"}
	var body []byte
	var successes int
	err = e.db.QueryRowContext(ctx, `SELECT (SELECT body FROM intents WHERE run=j.run),
 (SELECT count(*) FROM results WHERE run=j.run),(SELECT count(*) FROM attempts WHERE run=j.run AND outcome='ok')
 FROM jobs j WHERE j.run=? AND NOT EXISTS (SELECT 1 FROM receipts WHERE run=j.run)`, s.Run).Scan(&body, &out.Retained, &successes)
	if err != nil || successes != out.Retained {
		return zero, errRecovery
	}
	if body != nil {
		var b binding
		head, err := e.repo.Head(ctx)
		if err != nil || head != s.Head || json.Unmarshal(body, &b) != nil || e.verifyActive(ctx, s, b) != nil {
			return zero, errRecovery
		}
		tip, err := e.repo.Tip(ctx)
		if err != nil || (tip != s.Tip && tip != b.Git.Commit) {
			return zero, errRecovery
		}
		if tip == b.Git.Commit {
			out.Class = "receipt_pending"
		}
		return out, nil
	}
	if err = e.recoveryBase(ctx, s); err != nil {
		return zero, err
	}
	r := run{e: e, s: s, readonly: true}
	_, err = r.pipeline(ctx)
	var missing missingTask
	var reject rejection
	switch {
	case errors.As(err, &missing) && r.cursor == successes+1:
		out.Step, out.Class = missing.step, "resume_pending"
		if n := len(t.Attempts); n != 0 {
			last := t.Attempts[n-1]
			if last.Outcome != "ok" {
				if last.collectorMissing && out.Step == "collection"+strings.TrimPrefix(last.Step, "private") {
					out.Class = "decision_pending"
					return out, nil
				}
				if last.Step != out.Step {
					return zero, errRecovery
				}
				out.Attempt = last.Number
				if last.Outcome == "interrupted" || last.Outcome == "running" {
					out.Class = "interrupted"
				}
			}
		}
	case errors.As(err, &reject) && r.cursor == successes:
		out.Step, out.Class = "decision", "decision_pending"
	case err == nil && r.cursor == successes:
	default:
		return zero, errRecovery
	}
	return out, nil
}
