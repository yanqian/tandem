package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func initial(t *testing.T) *store {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	s, err := openStore(filepath.Join(root, "private"), true)
	must(t, err)
	t.Cleanup(func() { s.lock.Close() })
	return s
}

// Unit tests below insert controlled selector entries. No simulated byte
// string passes through bootstrap, promotion, or the production build path.
func install(t *testing.T, s *store, label string) string {
	t.Helper()
	hash := sum([]byte(label))
	must(t, s.publish(s.binary(hash), []byte(label), 0500))
	return hash
}

func TestLedger(t *testing.T) {
	s := initial(t)
	if _, err := openStore(s.dir, false); err == nil {
		t.Fatal("concurrent controller")
	}
	v0 := install(t, s, "frozen")
	v1 := install(t, s, "one")
	v2 := install(t, s, "two")
	must(t, s.record(entry{Action: "bootstrap", Version: v0, Project: "/external/runtime"}))
	base, one, two := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	first := entry{Action: "init", Version: v0, Project: "/station1", Policy: sum([]byte("policy1")), Base: base}
	must(t, s.record(first))
	if s.record(entry{Action: "rollback", Version: v0}) == nil {
		t.Fatal("switched while open")
	}
	must(t, s.record(entry{Action: "promote", Version: v1, Project: first.Project, Policy: first.Policy, Base: base, Revision: one, Receipt: sum([]byte("r1")), Regression: sum([]byte("reg1"))}))
	second := entry{Action: "init", Version: v1, Project: "/station2", Policy: sum([]byte("policy2")), Base: base}
	if s.record(second) == nil {
		t.Fatal("second generation skipped exact parent")
	}
	second.Base = one
	must(t, s.record(second))
	must(t, s.record(entry{Action: "promote", Version: v2, Project: second.Project, Policy: second.Policy, Base: one, Revision: two, Receipt: sum([]byte("r2")), Regression: sum([]byte("reg2"))}))
	must(t, s.record(entry{Action: "rollback", Version: v1}))
	if s.record(entry{Action: "rollback", Version: v2}) == nil {
		t.Fatal("rollback advanced version")
	}
	third := entry{Action: "init", Version: v1, Project: "/station3", Policy: sum([]byte("policy3")), Base: one}
	must(t, s.record(third))
	if s.record(entry{Action: "rollback", Version: v0}) == nil {
		t.Fatal("rollback while station open")
	}
	closed := third
	closed.Action = "retire"
	must(t, s.record(closed))
	if s.current != v1 || s.active != nil || s.record(third) == nil {
		t.Fatal("retirement advanced version or allowed reuse")
	}
	must(t, s.record(entry{Action: "rollback", Version: v0}))
	must(t, s.lock.Close())
	again, err := openStore(s.dir, false)
	must(t, err)
	if again.current != v0 || len(again.log) != 9 || again.head != s.head || again.active != nil {
		t.Fatal("selection lost")
	}
	must(t, again.lock.Close())
	if _, err := openStore(s.dir, true); err == nil {
		t.Fatal("bootstrapped over history")
	}
}

func TestLedgerCorruption(t *testing.T) {
	for _, damage := range []string{"changed", "symlink", "mode", "history", "truncated"} {
		t.Run(damage, func(t *testing.T) {
			s := initial(t)
			hash := install(t, s, "old")
			must(t, s.record(entry{Action: "bootstrap", Version: hash, Project: "/external/runtime"}))
			path := s.binary(hash)
			must(t, s.lock.Close())
			switch damage {
			case "changed":
				must(t, os.Chmod(path, 0700))
				must(t, os.WriteFile(path, []byte("other"), 0500))
				must(t, os.Chmod(path, 0500))
			case "symlink":
				must(t, os.Rename(path, path+".moved"))
				must(t, os.Symlink(path+".moved", path))
			case "mode":
				must(t, os.Chmod(path, 0700))
			default:
				history := filepath.Join(s.dir, "history.json")
				raw, err := os.ReadFile(history)
				must(t, err)
				if damage == "history" {
					raw = bytes.Replace(raw, []byte("external"), []byte("altered"), 1)
				} else {
					raw = raw[:len(raw)-2]
				}
				must(t, os.WriteFile(history, raw, 0600))
			}
			if _, err := openStore(s.dir, false); err == nil {
				t.Fatal("tampering accepted")
			}
		})
	}
}

func TestNoArbitraryPromotion(t *testing.T) {
	s := initial(t)
	raw := []byte("#!/bin/sh\nexit 0\n")
	if s.freeze(raw, entry{Action: "bootstrap", Project: "/test", Version: sum(raw)}) == nil {
		t.Fatal("script trusted")
	}
	if s.promote(context.Background(), "/test", "HEAD") == nil || s.promote(context.Background(), "/test", strings.Repeat("a", 40)) == nil {
		t.Fatal("unbound promotion")
	}
}

func TestRebuildFrozenRuntime(t *testing.T) {
	if os.Getenv("M20_TEST_BUILD") != "1" {
		t.Skip("opt-in host Go toolchain fixture")
	}
	s := initial(t)
	ctx := context.Background()
	files := map[string]string{"runtime/go.mod": "module tandem.local/runtime\n\ngo 1.23\n", cli + "/main.go": "package main\nfunc main(){}\n"}
	t.Setenv("GOFLAGS", "-invalid")
	first, err := s.build(ctx, files)
	must(t, err)
	second, err := s.build(ctx, files)
	must(t, err)
	if !bytes.Equal(first, second) {
		t.Fatal("different bytes from the same commit")
	}
	v := entry{Action: "bootstrap", Project: "/approved/tool", Version: sum([]byte("wrong"))}
	if s.freeze(first, v) == nil {
		t.Fatal("digest ignored")
	}
	v.Version = sum(first)
	must(t, s.freeze(first, v))
	must(t, s.checkBinary(v.Version))
}

func TestLedgerRequiresExactRegression(t *testing.T) {
	next := initial(t)
	version := install(t, next, "frozen")
	must(t, next.record(entry{Action: "bootstrap", Version: version, Project: "/external/tool"}))
	open := entry{Action: "init", Version: version, Project: "/generation-1", Base: strings.Repeat("a", 40), Policy: sum([]byte("policy"))}
	must(t, next.record(open))
	release := entry{Action: "promote", Project: open.Project, Policy: open.Policy, Base: open.Base, Revision: strings.Repeat("b", 40), Version: install(t, next, "upgraded"), Receipt: sum([]byte("receipt"))}
	if next.record(release) == nil {
		t.Fatal("accepted receipt alone")
	}
	release.Regression = sum([]byte("terminal event"))
	release.Receipt = ""
	if next.record(release) == nil {
		t.Fatal("accepted regression alone")
	}
	interrupted := sum([]byte("planning"))
	must(t, next.record(entry{Action: "retire", Project: open.Project, Version: version, Policy: open.Policy, Base: open.Base, Interrupted: interrupted}))
	if next.log[2].Interrupted != interrupted || next.active != nil {
		t.Fatal("interrupted planner retirement missing")
	}
}
