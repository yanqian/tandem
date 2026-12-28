package core

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// Queue summarizes the journal. Ready projects the scheduler's dependency
// and priority rules only. It never authorizes a claim or verifies Git.
type Queue struct {
	Observed  int64      `json:"observed_ms"`
	Total     int        `json:"total"`
	Queued    int        `json:"queued"`
	Waiting   int        `json:"waiting"`
	Blocked   int        `json:"blocked"`
	Delivered int        `json:"delivered"`
	Active    *string    `json:"active"`
	Ready     []string   `json:"ready"`
	MaxQueue  int64      `json:"max_queue_ms"`
	Jobs      []QueueJob `json:"jobs"`
}

type QueueJob struct {
	ID         string   `json:"id"`
	State      string   `json:"state"`
	Early      bool     `json:"early,omitempty"`
	Priority   int      `json:"priority"`
	Confirmed  int64    `json:"confirmed_ms"`
	Claimed    *int64   `json:"claimed_ms"`
	Delivered  *int64   `json:"delivered_ms"`
	Queue      int64    `json:"queue_ms"`
	Processing *int64   `json:"processing_ms"`
	Total      int64    `json:"total_ms"`
	WaitingOn  []string `json:"waiting_on"`
}

func ReadQueue(ctx context.Context, project, state string) (*Queue, error) {
	return readJournal(ctx, project, state, func(tx *sql.Tx, p Policy, fingerprint string) (*Queue, error) {
		affected, err := regressionImpact(tx)
		if err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT j.id,j.state,j.priority,j.confirmed,j.claimed,r.delivered,j.run,j.contract,j.policy,j.snapshot
 FROM jobs j LEFT JOIN receipts r USING(run) ORDER BY j.seq`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		q := &Queue{Ready: []string{}, Jobs: []QueueJob{}}
		seen := map[string]QueueJob{}
		for rows.Next() {
			if q.Observed == 0 {
				q.Observed = time.Now().UnixMilli()
			}
			var job QueueJob
			var raw, snap []byte
			var contract Contract
			var run *string
			var policy string
			if err = rows.Scan(&job.ID, &job.State, &job.Priority, &job.Confirmed, &job.Claimed, &job.Delivered, &run, &raw, &policy, &snap); err != nil {
				return nil, err
			}
			if json.Unmarshal(raw, &contract) != nil || contract.validate() != nil || job.ID != contract.ID || !bytes.Equal(encode(contract), raw) {
				return nil, errors.New("invalid queue contract")
			}
			if job.State == "queued" || job.State == "active" {
				if err := verifyConfirmation(tx, job.ID, job.Confirmed, policy, raw); err != nil {
					return nil, err
				}
				if _, err := contract.scope(p); err != nil || policy != fingerprint {
					return nil, errors.New("queue policy changed")
				}
			}
			job.WaitingOn = []string{}
			// Dependencies must have been registered before this entry. A blocked
			// predecessor holds its dependents in the queue without blocking others.
			for _, id := range contract.Depends {
				dep, exists := seen[id]
				if !exists {
					return nil, errors.New("missing prior dependency")
				}
				if dep.Delivered == nil || job.State == "queued" && affected[id] {
					job.WaitingOn = append(job.WaitingOn, id)
				} else if job.Claimed != nil && *job.Claimed < *dep.Delivered {
					return nil, ErrTimeline
				}
			}
			if job.State == "queued" && (run != nil || snap != nil) {
				var planned snapshot
				if run == nil || !runIDPattern.MatchString(*run) || json.Unmarshal(snap, &planned) != nil || !planned.Early || planned.Run != *run ||
					planned.Confirmation != confirmation(job.ID, job.Confirmed, policy, raw) || !bytes.Equal(encode(planned.Contract), raw) ||
					!bytes.Equal(encode(planned.beforeClaim()), snap) || len(contract.Depends) != 0 {
					return nil, errors.New("invalid planning reservation")
				}
				job.Early = true
			}
			if err = q.appendJob(job, run); err != nil {
				return nil, err
			}
			seen[job.ID] = job
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if q.Observed == 0 {
			q.Observed = time.Now().UnixMilli()
		}
		// Equal priorities keep the original SQLite registration sequence.
		slices.SortStableFunc(q.Ready, func(a, b string) int { return cmp.Compare(seen[b].Priority, seen[a].Priority) })
		return q, nil
	})
}

func (q *Queue) appendJob(j QueueJob, run *string) error {
	end := q.Observed
	if j.Delivered != nil {
		end = *j.Delivered
	}
	if j.Confirmed <= 0 || j.Confirmed > end || end > q.Observed || (j.State == "delivered") != (j.Delivered != nil) {
		return ErrTimeline
	}
	j.Total = end - j.Confirmed
	if j.State == "queued" {
		if (run != nil) != j.Early || j.Claimed != nil {
			return ErrTimeline
		}
		j.Queue = j.Total
		q.Queued++
		q.MaxQueue = max(j.Queue, q.MaxQueue)
		if len(j.WaitingOn) == 0 {
			q.Ready = append(q.Ready, j.ID)
		} else {
			q.Waiting++
		}
	} else {
		if run == nil || !runIDPattern.MatchString(*run) || j.Claimed == nil || *j.Claimed < j.Confirmed || *j.Claimed > end || len(j.WaitingOn) > 0 {
			return ErrTimeline
		}
		j.Queue = *j.Claimed - j.Confirmed
		switch j.State {
		case "delivered":
			q.Delivered++
		case "active":
			if q.Active != nil {
				return ErrTimeline
			}
			q.Active = &j.ID
		case "blocked":
			q.Blocked++
		default:
			return ErrTimeline
		}
		// A blocked job has no authoritative timestamp for the end of service.
		if j.State != "blocked" {
			processing := end - *j.Claimed
			j.Processing = &processing
		}
	}
	q.Total++
	q.Jobs = append(q.Jobs, j)
	return nil
}
