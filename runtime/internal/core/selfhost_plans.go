package core

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Lock an inode independent of the worker, background worker, and SQLite
// journal. A planner holds it across both calls and the final INSERT, even
// during gaps in which no planning_attempts row is marked running.
func stationLock(project string, mode int) (*os.File, error) {
	path := filepath.Join(project, ".git", "refs")
	f, err := os.Open(path)
	if err != nil {
		return nil, denyStation
	}
	info, err := os.Lstat(path)
	actual, statErr := f.Stat()
	if err != nil || statErr != nil || !info.IsDir() || !os.SameFile(info, actual) || syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, denyStation
	}
	return f, nil
}

// HoldStationOperation prevents switching while a command runs. The child
// inherits the descriptor so the lock survives an interrupted controller.
func HoldStationOperation(project string) (*os.File, error) {
	return stationLock(project, syscall.LOCK_SH)
}

// Only retirement may pass orphaned planning rows. The exclusive station
// lock, never an elapsed-time threshold, establishes that planning stopped.
func WithStationDetach(ctx context.Context, project, base, policy string, detach func(string) error) error {
	return lockedStation(ctx, project, base, policy, true, func(_ *Engine, _ *regressionHistory, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT seq,step,started,input FROM planning_attempts
 WHERE outcome='running' ORDER BY seq`)
		if err != nil {
			return denyStation
		}
		defer rows.Close()
		proof := ""
		for rows.Next() {
			var seq, start int64
			var step, input string
			if rows.Scan(&seq, &step, &start, &input) != nil || seq < 1 || start < 1 || step != featurePlannerRole && step != planAuditorRole {
				return denyStation
			}
			if b, err := hex.DecodeString(input); err != nil || len(b) != 32 {
				return denyStation
			}
			proof = hash(encode([]any{proof, seq, step, start, input}))
		}
		if rows.Err() != nil {
			return denyStation
		}
		return detach(proof)
	})
}

// Keep the draft and accepted=NULL for audit. Any confirmation of an
// abandoned plan must roll back the entire enqueue transaction.
const abandonmentTable = "CREATE TABLE selfhost_abandoned(id TEXT PRIMARY KEY REFERENCES feature_plans(id),at INTEGER NOT NULL,seal TEXT NOT NULL)"
const abandonmentTrigger = `CREATE TRIGGER no_abandoned_confirmation BEFORE UPDATE OF accepted ON feature_plans
 WHEN EXISTS(SELECT 1 FROM selfhost_abandoned WHERE id=OLD.id)
 BEGIN SELECT RAISE(ABORT,'abandoned plan'); END`

type StationDraft struct {
	ID        string `json:"plan_id"`
	Abandoned int64  `json:"abandoned_ms,omitempty"`
	Seal      string `json:"seal,omitempty"`
}

func (p StationDraft) proof(policy string) string {
	return hash(encode([]any{"abandon-plan", policy, p.ID, p.Abandoned}))
}

func stationDrafts(tx *sql.Tx, policy string) ([]StationDraft, error) {
	var objects, matched int
	err := tx.QueryRow(`SELECT count(*),coalesce(sum(sql=? OR sql=?),0) FROM sqlite_master
 WHERE name IN ('selfhost_abandoned','no_abandoned_confirmation')`, abandonmentTable, abandonmentTrigger).Scan(&objects, &matched)
	if err != nil || objects != matched || objects != 0 && objects != 2 {
		return nil, denyStation
	}
	query := `SELECT id,body,0,'' FROM feature_plans WHERE accepted IS NULL ORDER BY id`
	if objects == 2 {
		var stale bool
		if tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM selfhost_abandoned a LEFT JOIN feature_plans p USING(id)
 WHERE p.id IS NULL OR p.accepted IS NOT NULL)`).Scan(&stale) != nil || stale {
			return nil, denyStation
		}
		query = `SELECT p.id,p.body,coalesce(a.at,0),coalesce(a.seal,'') FROM feature_plans p
 LEFT JOIN selfhost_abandoned a USING(id) WHERE p.accepted IS NULL ORDER BY p.id`
	}
	rows, err := tx.Query(query)
	if err != nil {
		return nil, denyStation
	}
	defer rows.Close()
	out := []StationDraft{}
	for rows.Next() {
		var p StationDraft
		var raw []byte
		var rec planRecord
		if rows.Scan(&p.ID, &raw, &p.Abandoned, &p.Seal) != nil || hash(raw) != p.ID || json.Unmarshal(raw, &rec) != nil || rec.Policy != policy || rec.Finished < rec.Started || rec.Started <= 0 {
			return nil, denyStation
		}
		if p.Abandoned != 0 || p.Seal != "" {
			if p.Abandoned < rec.Finished || p.Seal != p.proof(policy) {
				return nil, denyStation
			}
		}
		out = append(out, p)
	}
	if rows.Err() != nil {
		return nil, denyStation
	}
	return out, nil
}

// StationPlans lists only hashes and timestamps. A nonempty ID explicitly
// retires that one draft, without granting or cancelling any Feature.
func StationPlans(ctx context.Context, project, base, policy, id string) ([]StationDraft, error) {
	var out []StationDraft
	err := lockedStation(ctx, project, base, policy, true, func(e *Engine, _ *regressionHistory, tx *sql.Tx) error {
		plans, err := stationDrafts(tx, policy)
		if err != nil {
			return err
		}
		if id == "" {
			out = plans
			return nil
		}
		for _, p := range plans {
			if p.ID != id || p.Abandoned != 0 {
				continue
			}
			var exists bool
			if tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name='no_abandoned_confirmation')").Scan(&exists) != nil {
				return denyStation
			}
			if !exists {
				if _, err = tx.Exec(abandonmentTable + "; " + abandonmentTrigger); err != nil {
					return denyStation
				}
			}
			p.Abandoned = time.Now().UnixMilli()
			p.Seal = p.proof(policy)
			if _, err = tx.Exec("INSERT INTO selfhost_abandoned VALUES(?,?,?)", id, p.Abandoned, p.Seal); err != nil {
				return denyStation
			}
			if _, err = stationDrafts(tx, policy); err != nil || e.current() != nil || tx.Commit() != nil {
				return denyStation
			}
			out = []StationDraft{p}
			return nil
		}
		return denyStation
	})
	return out, err
}
