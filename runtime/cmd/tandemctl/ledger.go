package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

const cli = "runtime/cmd/tandem"

var (
	bad      = errors.New("invalid or changed controller state")
	busy     = errors.New("workstation or controller busy")
	digest   = regexp.MustCompile("^[a-f0-9]{64}$")
	revision = regexp.MustCompile("^[a-f0-9]{40}$")
)

// The selected version is derived from the last sealed record. Never
// maintain a second mutable pointer that can diverge after a crash.
type entry struct {
	Action, Version, Project, Base, Revision, Policy, Receipt string
	Previous, Seal                                            string
	Regression                                                string `json:",omitempty"`
	Interrupted                                               string `json:",omitempty"`
}

type store struct {
	dir           string
	lock          *os.File
	log           []entry
	active        *entry
	versions      map[string]entry
	current, head string
}

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func encode(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func exclusive(dir string) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, bad
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, busy
	}
	return f, nil
}

func private(path string, mode os.FileMode) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != mode {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Geteuid()) && (info.IsDir() || st.Nlink == 1)
}

func real(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && filepath.IsAbs(path) && path == resolved
}

func openStore(dir string, init bool) (*store, error) {
	if init {
		if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return nil, bad
		}
	}
	if !real(dir) || !private(dir, os.ModeDir|0700) {
		return nil, bad
	}
	f, err := exclusive(dir)
	if err != nil {
		return nil, err
	}
	s := &store{dir: dir, lock: f, versions: map[string]entry{}}
	if init {
		names, err := os.ReadDir(dir)
		if err == nil && len(names) == 0 {
			return s, nil
		}
	} else if s.load() == nil {
		return s, nil
	}
	f.Close()
	return nil, bad
}

func (s *store) binary(hash string) string { return filepath.Join(s.dir, "tandem-"+hash) }

func (s *store) checkBinary(hash string) error {
	path := s.binary(hash)
	if !digest.MatchString(hash) || !private(path, 0500) {
		return bad
	}
	b, err := os.ReadFile(path)
	if err != nil || sum(b) != hash {
		return bad
	}
	return nil
}

func (s *store) load() error {
	p := filepath.Join(s.dir, "history.json")
	if !private(p, 0600) {
		return bad
	}
	raw, err := os.ReadFile(p)
	var ledger struct {
		Events []entry
		Head   string
	}
	if err != nil || json.Unmarshal(raw, &ledger) != nil || !bytes.Equal(encode(ledger), raw) || len(ledger.Events) == 0 {
		return bad
	}
	for _, v := range ledger.Events {
		if err = s.apply(v); err != nil {
			return err
		}
	}
	if ledger.Head != s.head {
		return bad
	}
	for hash := range s.versions {
		if s.checkBinary(hash) != nil {
			return bad
		}
	}
	return nil
}

func (s *store) apply(v entry) error {
	copy := v
	copy.Seal = ""
	if v.Previous != s.head || v.Seal != sum(encode(copy)) || !digest.MatchString(v.Version) {
		return bad
	}
	if v.Action != "promote" && v.Regression != "" || v.Interrupted != "" && (v.Action != "retire" || !digest.MatchString(v.Interrupted)) {
		return bad
	}
	_, known := s.versions[v.Version]
	switch v.Action {
	case "bootstrap":
		if len(s.log) != 0 || !filepath.IsAbs(v.Project) || v.Base+v.Revision+v.Policy+v.Receipt != "" {
			return bad
		}
		s.versions[v.Version] = v
	case "init":
		if !known || s.active != nil || v.Version != s.current || !revision.MatchString(v.Base) || !digest.MatchString(v.Policy) || !filepath.IsAbs(v.Project) || v.Revision+v.Receipt != "" {
			return bad
		}
		if from := s.versions[v.Version].Revision; from != "" && v.Base != from {
			return bad
		}
		for _, previous := range s.log {
			if previous.Project == v.Project {
				return bad
			}
		}
		s.active = &v
	case "promote":
		if s.active == nil || known || v.Project != s.active.Project || v.Base != s.active.Base || v.Policy != s.active.Policy || !revision.MatchString(v.Revision) || v.Revision == v.Base || !digest.MatchString(v.Receipt) || !digest.MatchString(v.Regression) {
			return bad
		}
		s.versions[v.Version] = v
		s.active = nil
	case "retire":
		if s.active == nil || v.Project != s.active.Project || v.Base != s.active.Base || v.Policy != s.active.Policy || v.Version != s.current || v.Revision+v.Receipt != "" {
			return bad
		}
		s.active = nil
	case "rollback":
		if s.active != nil || !known || v.Version == s.current || v.Project+v.Base+v.Revision+v.Policy+v.Receipt != "" {
			return bad
		}
		// Only move to an ancestor of the current development line.
		from := s.current
		for i := len(s.log) - 1; i > 0 && from != v.Version; i-- {
			if s.log[i].Action == "promote" && s.log[i].Version == from {
				from = s.log[i-1].Version
			}
		}
		if from != v.Version {
			return bad
		}
	default:
		return bad
	}
	s.log = append(s.log, v)
	s.current, s.head = v.Version, v.Seal
	return nil
}

func (s *store) publish(name string, body []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(s.dir, ".pending-")
	if err != nil {
		return bad
	}
	defer os.Remove(f.Name())
	_, err = f.Write(body)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if f.Close() != nil || err != nil || os.Rename(f.Name(), name) != nil || s.lock.Sync() != nil {
		return bad
	}
	return nil
}

func (s *store) record(v entry) error {
	v.Previous = s.head
	v.Seal = sum(encode(v))
	if err := s.apply(v); err != nil {
		return err
	}
	return s.publish(filepath.Join(s.dir, "history.json"), encode(struct {
		Events []entry
		Head   string
	}{s.log, s.head}), 0600)
}

func (s *store) freeze(raw []byte, v entry) error {
	info, err := buildinfo.Read(bytes.NewReader(raw))
	if err != nil || info.Path != "tandem.local/runtime/cmd/tandem" || info.Main.Path != "tandem.local/runtime" || !digest.MatchString(v.Version) || sum(raw) != v.Version {
		return bad
	}
	if _, exists := s.versions[v.Version]; exists {
		return bad
	}
	path := s.binary(v.Version)
	if _, err = os.Lstat(path); os.IsNotExist(err) {
		if s.publish(path, raw, 0500) != nil {
			return bad
		}
	}
	if s.checkBinary(v.Version) != nil {
		return bad
	}
	return s.record(v)
}
