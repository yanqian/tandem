package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"
)

type run struct {
	e        *Engine
	s        snapshot
	cursor   int
	prev     string
	readonly bool
}
type record struct {
	Previous, Step, Input, Output, Events string
	Attempt                               int
}
type action func(context.Context) ([]byte, []byte, error)
type checked func([]byte) error
type rejection struct{ why string }

func (r rejection) Error() string { return r.why }

func (r *run) task(ctx context.Context, name string, input any, tries int, work action, validate checked) error {
	r.cursor++
	key := hash(encode(input))
	id := r.s.Run
	db := r.e.db
	var label, stored, seal, outcome string
	var result, events []byte
	var n int
	err := db.QueryRow(`SELECT r.step,r.input,r.value,r.seal,r.attempt,a.events,a.outcome
 FROM results r JOIN attempts a ON a.run=r.run AND a.step=r.step AND a.number=r.attempt
 WHERE r.run=? AND r.position=?`, id, r.cursor).Scan(&label, &stored, &result, &seal, &n, &events, &outcome)
	sum := func() string { return hash(encode(record{r.prev, name, key, hash(result), hash(events), n})) }
	if err == nil {
		if label != name || key != stored || sum() != seal || outcome != "ok" || validate(result) != nil {
			return errors.New("changed task or evidence: " + name)
		}
		r.prev = seal
		return nil
	}
	if err != sql.ErrNoRows {
		return err
	}
	if r.readonly {
		return errors.New("missing task evidence: " + name)
	}
	var existing, successes int
	if err = db.QueryRow("SELECT (SELECT count(*) FROM results WHERE run=?), (SELECT count(*) FROM attempts WHERE run=? AND outcome='ok')", id, id).Scan(&existing, &successes); err != nil {
		return err
	}
	if successes != existing || existing != r.cursor-1 {
		return errors.New("non-contiguous task journal")
	}
	if err = db.QueryRow("SELECT count(*) FROM attempts WHERE run=? AND step=? AND outcome='failed'", id, name).Scan(&n); err != nil {
		return err
	}
	for failed := n; failed < tries; failed++ {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = r.e.current(); err != nil {
			return err
		}
		if err = db.QueryRow("SELECT coalesce(max(number),0)+1 FROM attempts WHERE run=? AND step=?", id, name).Scan(&n); err != nil {
			return err
		}
		if err = startAttempt(ctx, db, id, name, n); err != nil {
			return err
		}
		result, events, err = boundedAction(ctx, work, 240*time.Second, time.Now)
		if boundaryErr := r.e.current(); boundaryErr != nil {
			return boundaryErr
		}
		if err == nil {
			err = validate(result)
		}
		if err != nil {
			kind := "failed"
			if ctx.Err() != nil {
				kind = "interrupted"
			}
			// Failure detail never enters public status or the coding handoff.
			if _, saveErr := db.Exec("UPDATE attempts SET ended=?,outcome=?,detail=?,events=? WHERE run=? AND step=? AND number=?", time.Now().UnixMilli(), kind, err.Error()+"\n"+string(result), events, id, name, n); saveErr != nil {
				return saveErr
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		seal = sum()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = tx.Exec("UPDATE attempts SET ended=?,outcome='ok',events=? WHERE run=? AND step=? AND number=?", time.Now().UnixMilli(), events, id, name, n); err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO results(run,position,step,attempt,input,value,seal) VALUES(?,?,?,?,?,?,?)", id, r.cursor, name, n, key, result, seal); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		r.prev = seal
		return nil
	}
	return rejection{fmt.Sprintf("%s failed; see private attempt log", name)}
}

func startAttempt(ctx context.Context, db *sql.DB, id, name string, n int) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if err = finishRecovery(tx, id, "ok", now); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO attempts(run,step,number,started,outcome) VALUES (?,?,?,?,'running')", id, name, n, now); err != nil {
		return err
	}
	return tx.Commit()
}

// The adapter rejects malformed JSON and repeated keys. Compare the decoded
// shape to a typed round trip too: aliases, missing and extra keys fail closed.
func hasNull(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case map[string]any:
		for _, v := range x {
			if hasNull(v) {
				return true
			}
		}
	case []any:
		for _, v := range x {
			if hasNull(v) {
				return true
			}
		}
	}
	return false
}
func exact(raw []byte, dst any) error {
	var provided, canonical any
	if json.Unmarshal(raw, dst) != nil || json.Unmarshal(raw, &provided) != nil || json.Unmarshal(encode(dst), &canonical) != nil || hasNull(provided) || !reflect.DeepEqual(provided, canonical) {
		return errors.New("invalid structured role response")
	}
	return nil
}

type obj map[string]any

var str = obj{"type": "string"}

func schema(fields obj) obj {
	required := make([]string, 0, len(fields))
	for k := range fields {
		required = append(required, k)
	}
	// Stable schema identity is required across worker restarts.
	slices.Sort(required)
	return obj{"type": "object", "additionalProperties": false, "required": required, "properties": fields}
}
func list(item obj) obj { return obj{"type": "array", "items": item} }
func (r *run) role(ctx context.Context, step, instructions string, params, shape obj, check checked) error {
	request := encode(obj{"version": 1, "role": step, "contract": r.s.Contract, "instructions": instructions, "materials": params})
	spec := encode(shape)
	return r.task(ctx, step, obj{"request": hash(request), "schema": hash(spec), "model": r.s.Policy.Model}, 2,
		func(ctx context.Context) ([]byte, []byte, error) { return r.e.agent.Call(ctx, request, spec) }, check)
}
