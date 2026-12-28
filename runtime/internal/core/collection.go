package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"tandem.local/runtime/internal/gocheck"
)

const (
	collectorMissing = "collector_unavailable"
	collectionIssue  = "INCONCLUSIVE: private collector unavailable"
)

var errCollectionGap = errors.New(collectionIssue)

// This is a harness decision. It supplies no reviewer, assertion result,
// finding or evidence about the correctness of the candidate.
type collectionDecision struct {
	Step     string   `json:"step"`
	Verdict  string   `json:"verdict"`
	Reason   string   `json:"reason"`
	Failures []string `json:"failures"`
}

// Only an unbroken sequence of missing-input errors on this same frozen
// check is eligible. Interruptions remain in the sealed attempt journal,
// but are not observations or failed attempts.
func (r *run) missingInputs(name, binding string) ([]string, error) {
	rows, err := r.e.db.Query(`SELECT detail FROM attempts
 WHERE run=? AND step=? AND outcome='failed' ORDER BY number`, r.s.Run, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var failures []string
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var f privateFailure
		if json.Unmarshal(raw, &f) != nil {
			return nil, errRecovery
		}
		if f.Class != collectorMissing {
			break
		}
		if f.Binding != binding || len(f.Output) != 0 || len(failures) >= 2 {
			return nil, errRecovery
		}
		failures = append(failures, hash(raw))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return failures, nil
}

// A missing checkout permits only a negative presence observation. Keep
// verifying the receipt bindings and outstanding regressions in private
// state. Only the normal Git and dependency checks can authorize execution.
func (r *run) collectionBase(ctx context.Context) error {
	root := gocheck.CheckCollectorRoot(r.e.repo.Dir)
	if root == nil {
		return r.e.recoveryBase(ctx, r.s)
	}
	if !gocheck.CollectorUnavailable(root) {
		return root
	}
	tx, err := r.e.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	h, err := readRegression(tx)
	if err != nil {
		return err
	}
	tip := ""
	seals := map[string]string{}
	for _, receipt := range h.queue {
		if receipt.s.Tip != tip {
			return errRecovery
		}
		tip = receipt.view.Revision
		seals[receipt.view.ID] = receipt.seal
	}
	if tip != r.s.Tip || len(r.s.Upstream) != len(r.s.Contract.Depends) {
		return errRecovery
	}
	affected := h.impact()
	for _, id := range r.s.Contract.Depends {
		if affected[id] || seals[id] == "" || seals[id] != r.s.Upstream[id] {
			return errRecovery
		}
	}
	return root
}

// Full has already passed. A lost input mount grants one retry only for
// the primary private check. Neither model calls nor Full are repeated.
func (r *run) collect(ctx context.Context, name string, input obj, work action, validate checked) error {
	binding := r.taskBinding(name, hash(encode(input)))
	cursor := r.cursor
	previous := -1
	for {
		failures, err := r.missingInputs(name, binding)
		if err != nil {
			return err
		}
		if len(failures) > 0 {
			if _, err = verifyAttempts(r.e.db, r.s.Run); err != nil {
				return err
			}
		}
		if len(failures) == previous {
			return rejection{name + " failed; see private attempt log"}
		}
		previous = len(failures)
		// Advance the result cursor once, even when the same task is retried.
		r.cursor = cursor
		if len(failures) == 2 {
			if !r.readonly {
				if err = r.collectionBase(ctx); err != nil && !gocheck.CollectorUnavailable(err) {
					return err
				}
			}
			decision := collectionDecision{name, "INCONCLUSIVE", collectorMissing, failures}
			raw := encode(decision)
			step := "collection" + strings.TrimPrefix(name, "private")
			err = r.task(ctx, step, obj{"check": input, "failures": failures}, 1,
				func(context.Context) ([]byte, []byte, error) { return raw, nil, nil },
				func(result []byte) error {
					if !bytes.Equal(result, raw) {
						return errRecovery
					}
					return nil
				})
			if err != nil {
				return err
			}
			return errCollectionGap
		}
		attempt := work
		if len(failures) == 1 {
			attempt = func(ctx context.Context) ([]byte, []byte, error) {
				if err := r.collectionBase(ctx); err != nil {
					return nil, nil, err
				}
				return work(ctx)
			}
		}
		err = r.task(ctx, name, input, 1+len(failures), attempt, validate)
		var blocked rejection
		if !errors.As(err, &blocked) {
			return err
		}
	}
}
