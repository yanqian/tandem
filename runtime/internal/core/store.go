package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"tandem.local/runtime/internal/awake"
	"tandem.local/runtime/internal/codex"
	"tandem.local/runtime/internal/gitstore"
	"tandem.local/runtime/internal/gocheck"
)

const ddl = `
CREATE TABLE IF NOT EXISTS jobs(
 seq INTEGER PRIMARY KEY, id TEXT NOT NULL UNIQUE, contract BLOB NOT NULL,
 confirmed INTEGER NOT NULL, priority INTEGER NOT NULL, policy TEXT NOT NULL,
 state TEXT NOT NULL DEFAULT 'queued', run TEXT UNIQUE, snapshot BLOB, claimed INTEGER,
 issue TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS confirmations(id TEXT PRIMARY KEY REFERENCES jobs(id),seal TEXT NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS single_worker ON jobs(state) WHERE state='active';
CREATE TABLE IF NOT EXISTS resumptions(
 run TEXT NOT NULL REFERENCES jobs(run), resumed INTEGER NOT NULL, finished INTEGER,
 outcome TEXT NOT NULL CHECK(outcome IN ('running','ok','failed','interrupted'))
);
CREATE UNIQUE INDEX IF NOT EXISTS open_resumption ON resumptions(run) WHERE outcome='running';
CREATE TABLE IF NOT EXISTS attempt_heads(
 run TEXT PRIMARY KEY REFERENCES jobs(run), seal TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS attempts(
 run TEXT NOT NULL, step TEXT NOT NULL, number INTEGER NOT NULL,
 started INTEGER NOT NULL, ended INTEGER, outcome TEXT NOT NULL, detail TEXT,
 events BLOB, PRIMARY KEY(run,step,number)
);
CREATE TABLE IF NOT EXISTS results(
 run TEXT NOT NULL, position INTEGER NOT NULL, step TEXT NOT NULL, attempt INTEGER NOT NULL,
 input TEXT NOT NULL, value BLOB NOT NULL, seal TEXT NOT NULL,
 PRIMARY KEY(run,position), UNIQUE(run,step),
 FOREIGN KEY(run,step,attempt) REFERENCES attempts(run,step,number)
);
CREATE TABLE IF NOT EXISTS intents(
 run TEXT PRIMARY KEY REFERENCES jobs(run), body BLOB NOT NULL, seal TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS receipts(
 seq INTEGER PRIMARY KEY, run TEXT NOT NULL UNIQUE REFERENCES intents(run),
 revision TEXT NOT NULL UNIQUE, seal TEXT NOT NULL, delivered INTEGER NOT NULL
);` + recoveryDDL + regressionDDL + planningDDL

type subscription interface {
	Check(context.Context) error
	Call(context.Context, []byte, []byte) ([]byte, []byte, error)
}
type checks interface {
	CompileProbe(context.Context, string) (string, error)
	Check(context.Context) error
	Run(context.Context, map[string]string, string) (string, error)
}
type Engine struct {
	// KeepAwake applies to claimed work only. It never changes system preferences.
	KeepAwake    bool
	acquireAwake func() (func() error, error)
	db           *sql.DB
	state        string
	policy       Policy
	fingerprint  string
	dbInfo       os.FileInfo
	runtimeID    string
	repo         gitstore.Repo
	agent        subscription
	tests        checks
	afterPublish func() // Process-death test hook, no CLI bypass.
}

func Open(project, state string) (*Engine, error) { return open(project, state, false) }
func open(project, state string, readOnly bool) (*Engine, error) {
	p, h, err := loadPolicy(project, state)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(state, "state.db")
	if st, err := os.Lstat(file); err == nil && (!st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0) {
		return nil, errors.New("state.db must be a private regular file")
	}
	flags := os.O_RDWR | os.O_CREATE
	if readOnly {
		flags = os.O_RDONLY
	}
	f, err := os.OpenFile(file, flags, 0600)
	if err != nil {
		return nil, err
	}
	info, statErr := f.Stat()
	f.Close()
	if statErr != nil {
		return nil, statErr
	}
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	binary, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: file}
	opt := "?_foreign_keys=on&_journal_mode=WAL&_synchronous=FULL&_txlock=immediate&_busy_timeout=5000"
	if readOnly {
		opt = "?mode=ro&_busy_timeout=5000"
	}
	db, err := sql.Open("sqlite3", u.String()+opt)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if !readOnly {
		_, err = db.Exec(ddl)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	engine := &Engine{acquireAwake: awake.Acquire, db: db, dbInfo: info, runtimeID: hash(binary), state: state, policy: p, fingerprint: h, repo: gitstore.Repo{Dir: project, Workspace: p.CLI != ""}, agent: codex.Client{Project: project, State: state, Model: p.Model}, tests: gocheck.Runner{Project: project, State: state}}
	if p.CLI != "" {
		engine.tests = gocheck.Workspace{SelfHost: p.SelfHost, Runner: gocheck.Runner{Project: project, State: state}, Entry: p.CLI, Target: p.Target, Base: p.Baseline, Allow: p.Allow}
	}
	if err = engine.current(); err != nil {
		db.Close()
		return nil, err
	}
	return engine, nil
}
func (e *Engine) Close() error { return e.db.Close() }
func (e *Engine) current() error {
	info, err := os.Lstat(filepath.Join(e.state, "state.db"))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || !os.SameFile(e.dbInfo, info) {
		return errors.New("state file identity or permissions changed")
	}
	_, h, err := loadPolicy(e.repo.Dir, e.state)
	if err != nil {
		return err
	}
	if h != e.fingerprint {
		return errors.New("policy changed; restore approved configuration")
	}
	return nil
}
func (e *Engine) Doctor(ctx context.Context) error {
	if err := e.current(); err != nil {
		return err
	}
	head, err := e.repo.Head(ctx)
	if err != nil {
		return err
	}
	if _, err = e.repo.Files(ctx, head); err != nil {
		return err
	}
	if err = e.tests.Check(ctx); err != nil {
		return err
	}
	return e.agent.Check(ctx)
}
func (e *Engine) Add(ctx context.Context, c Contract, priority int) error {
	now := time.Now().UnixMilli()
	if _, err := c.scope(e.policy); err != nil {
		return err
	}
	if err := c.validate(); err != nil {
		return err
	}
	if err := e.current(); err != nil {
		return err
	}
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkTestReservations(ctx, tx, []Contract{c}); err != nil {
		return err
	}
	if err := e.insertContract(tx, c, priority, now); err != nil {
		return err
	}
	return tx.Commit()
}
func (e *Engine) insertContract(tx *sql.Tx, c Contract, priority int, now int64) error {
	var err error
	for _, dep := range c.Depends {
		var n int
		if err := tx.QueryRow("SELECT count(*) FROM jobs WHERE id=?", dep).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("dependency %s must be registered first", dep)
		}
	}
	if _, err = tx.Exec("INSERT INTO jobs(id,contract,confirmed,priority,policy) VALUES (?,?,?,?,?)", c.ID, encode(c), now, priority, e.fingerprint); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO confirmations(id,seal) VALUES (?,?)", c.ID, confirmation(c.ID, now, e.fingerprint, encode(c))); err != nil {
		return err
	}
	return nil
}
func (e *Engine) Prioritize(id string, priority int) error {
	res, err := e.db.Exec("UPDATE jobs SET priority=? WHERE id=? AND state='queued'", priority, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("only queued features may change priority")
	}
	return nil
}

type Status struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Priority  int    `json:"priority"`
	Confirmed int64  `json:"confirmed_ms"`
	Run       string `json:"run,omitempty"`
	Claimed   int64  `json:"claimed_ms,omitempty"`
	Step      string `json:"step,omitempty"`
	Attempts  int    `json:"attempts"`
	Issue     string `json:"issue,omitempty"`
	Revision  string `json:"revision,omitempty"`
	Delivered int64  `json:"delivered_ms,omitempty"`
	Elapsed   int64  `json:"elapsed_ms,omitempty"`
}

func (e *Engine) Status() ([]Status, error) {
	rows, err := e.db.Query(`SELECT j.id,state,priority,confirmed,coalesce(j.run,''),coalesce(claimed,0),
 coalesce((SELECT step FROM attempts a WHERE a.run=j.run ORDER BY rowid DESC LIMIT 1),''),
 (SELECT count(*) FROM attempts a WHERE a.run=j.run),issue,coalesce(revision,''),coalesce(delivered,0)
 FROM jobs j LEFT JOIN receipts r ON j.run=r.run ORDER BY j.seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Status{}
	for rows.Next() {
		var s Status
		if err = rows.Scan(&s.ID, &s.State, &s.Priority, &s.Confirmed, &s.Run, &s.Claimed, &s.Step, &s.Attempts, &s.Issue, &s.Revision, &s.Delivered); err != nil {
			return nil, err
		}
		if s.Delivered != 0 {
			s.Elapsed = s.Delivered - s.Confirmed
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

type snapshot struct {
	ConstrainedEdits                 bool   `json:"constrained_edits,omitempty"`
	SelfReviewVersion                int    `json:"self_review_version,omitempty"`
	ObligationVersion                int    `json:"obligation_version,omitempty"`
	Early                            bool   `json:"early,omitempty"`
	Confirmation                     string `json:"confirmation,omitempty"`
	PreflightVersion                 int    `json:"preflight_version,omitempty"`
	ReviewVersion                    int    `json:"review_version,omitempty"`
	RepairVersion                    int    `json:"repair_version,omitempty"`
	Runtime                          string `json:"runtime,omitempty"`
	Run, Head, Tip, Base, PolicyHash string
	Policy                           Policy
	Contract                         Contract
	Confirmed                        int64
	Upstream                         map[string]string
}

func (e *Engine) lock() (*os.File, error) {
	// Lock the Git directory inode. Aliases of a case-insensitive path
	// and independently opened state directories share this same lock.
	f, err := os.Open(filepath.Join(e.repo.Dir, ".git"))
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("project worker already active")
	}
	return f, nil
}
func (e *Engine) active() (snapshot, error) { return e.boundRun("active", "") }
func (e *Engine) boundRun(state, want string) (snapshot, error) {
	var raw, contract []byte
	var run, id, policy string
	var t int64
	var s snapshot
	err := e.db.QueryRow("SELECT snapshot,run,id,contract,policy,confirmed FROM jobs WHERE state=? AND (?='' OR id=?)", state, want, want).Scan(&raw, &run, &id, &contract, &policy, &t)
	if err != nil {
		return s, err
	}
	if json.Unmarshal(raw, &s) != nil || !bytes.Equal(raw, encode(s)) || s.ConstrainedEdits != e.policy.LocalEdits || s.SelfReviewVersion != selfReviewVersion(e.policy) || s.ObligationVersion != 1 || s.RepairVersion != 1 || s.ReviewVersion != 1 || s.PreflightVersion != 1 || s.Runtime != e.runtimeID || s.Run != run || s.Contract.ID != id || string(encode(s.Contract)) != string(contract) || s.PolicyHash != policy || s.Confirmed != t || string(encode(e.policy)) != string(encode(s.Policy)) || policy != e.fingerprint {
		return s, errors.New("active run no longer matches approved policy or contract")
	}
	if s.Confirmation != confirmation(id, t, policy, contract) || verifyConfirmation(e.db, id, t, policy, contract) != nil {
		return s, errors.New("active contract changed")
	}
	if _, err = s.Contract.scope(s.Policy); err != nil {
		return s, err
	}
	return s, nil
}
func (e *Engine) claim(ctx context.Context) (snapshot, error) {
	var s snapshot
	var count int
	if err := e.db.QueryRow("SELECT count(*) FROM jobs WHERE state='queued'").Scan(&count); err != nil || count == 0 {
		return s, err
	}
	head, err := e.repo.Head(ctx)
	if err != nil {
		return s, err
	}
	tip, dependencies, err := e.history(ctx, true)
	if err != nil {
		return s, err
	}
	if tip != "" {
		var previous []byte
		if err = e.db.QueryRow("SELECT snapshot FROM jobs JOIN receipts USING(run) WHERE revision=?", tip).Scan(&previous); err != nil {
			return s, err
		}
		var last snapshot
		if json.Unmarshal(previous, &last) != nil || head != last.Head && head != tip {
			return s, errors.New("checkout diverged from the delivery chain")
		}
	}
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return s, err
	}
	defer tx.Rollback()
	affected, err := regressionImpact(tx)
	if err != nil {
		return s, err
	}
	rows, err := tx.Query("SELECT id,contract,policy,confirmed,run,snapshot FROM jobs WHERE state='queued' ORDER BY priority DESC,seq")
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, policy string
		var raw, reserved []byte
		var pending *string
		var confirmed int64
		if err := rows.Scan(&id, &raw, &policy, &confirmed, &pending, &reserved); err != nil {
			return s, err
		}
		var contract Contract
		if json.Unmarshal(raw, &contract) != nil || contract.validate() != nil || id != contract.ID || !bytes.Equal(raw, encode(contract)) {
			return s, errors.New("invalid queued contract")
		}
		if err := verifyConfirmation(tx, id, confirmed, policy, raw); err != nil {
			return s, err
		}
		if _, err := contract.scope(e.policy); err != nil {
			return s, err
		}
		upstream := map[string]string{}
		for _, dep := range contract.Depends {
			if seal := dependencies[dep]; seal != "" && !affected[dep] {
				upstream[dep] = seal
			}
		}
		if len(upstream) != len(contract.Depends) {
			continue
		}
		if policy != e.fingerprint {
			return s, errors.New("queued policy changed; restore the approved configuration")
		}
		if pending != nil {
			if len(contract.Depends) != 0 || !runIDPattern.MatchString(*pending) {
				return s, errors.New("invalid planning reservation")
			}
			s = snapshot{ConstrainedEdits: e.policy.LocalEdits, SelfReviewVersion: selfReviewVersion(e.policy), Early: true, Confirmation: confirmation(id, confirmed, policy, raw), ObligationVersion: 1, RepairVersion: 1, ReviewVersion: 1, PreflightVersion: 1, Runtime: e.runtimeID, Run: *pending, PolicyHash: policy, Policy: e.policy, Contract: contract, Confirmed: confirmed, Upstream: upstream}
			if !bytes.Equal(reserved, encode(s)) {
				return s, errors.New("changed planning reservation")
			}
			if _, err = verifyAttempts(tx, s.Run); err != nil {
				return s, err
			}
		} else {
			if reserved != nil {
				return s, errors.New("lost planning reservation")
			}
			s, err = e.newRun(contract, confirmed)
			if err != nil {
				return s, err
			}
		}
		s.Head, s.Tip, s.Base, s.Upstream = head, tip, tip, upstream
		if tip == "" {
			s.Base = head
		}
		break
	}
	if err = rows.Err(); err != nil {
		return s, err
	}
	if err = rows.Close(); err != nil {
		return s, err
	}
	if s.Run == "" {
		return s, nil
	}
	result, err := tx.Exec("UPDATE jobs SET state='active',snapshot=?,run=?,claimed=? WHERE id=? AND state='queued'", encode(s), s.Run, time.Now().UnixMilli(), s.Contract.ID)
	if err != nil {
		return s, err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return s, errors.New("lost claim")
	}
	if !s.Early {
		if _, err = tx.Exec("INSERT INTO attempt_heads(run,seal) VALUES (?,?)", s.Run, hash([]byte(s.Run))); err != nil {
			return s, err
		}
	}
	return s, tx.Commit()
}
