package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoRepeatOnLostEvidence(t *testing.T) {
	root := fixture(t)
	ctx := context.Background()
	f := &scripted{}
	e := attach(t, root, f)
	must(t, e.Add(ctx, sample("One"), 1))
	s, err := e.claim(ctx)
	must(t, err)
	r := run{e: e, s: s}
	// Stop before intent publication. Simulate the disk loss of the last
	// successful result without modifying the independent attempts log.
	_, err = r.pipeline(ctx)
	must(t, err)
	_, err = e.db.Exec("DELETE FROM results WHERE step='review'")
	must(t, err)
	f.mode = "forbid"
	if e.Work(ctx, true) == nil || count(t, e, "SELECT count(*) FROM attempts") != 6 || count(t, e, "SELECT count(*) FROM receipts") != 0 {
		t.Fatal("replayed missing review")
	}
}
func TestPermissionAndIdentityDrift(t *testing.T) {
	root := fixture(t)
	e := attach(t, root, &scripted{mode: "forbid"})
	ctx := context.Background()
	must(t, e.Add(ctx, sample("One"), 1))
	db := filepath.Join(e.state, "state.db")
	must(t, os.Chmod(db, 0644))
	if e.Work(ctx, true) == nil {
		t.Fatal("accepted readable state file")
	}
	must(t, os.Chmod(db, 0600))
	must(t, e.current())
	original := db + ".moved"
	must(t, os.Rename(db, original))
	must(t, os.WriteFile(db, []byte("other"), 0600))
	if e.current() == nil {
		t.Fatal("accepted different database")
	}
	must(t, os.Rename(original, db))
	must(t, e.current())
}
func TestSameRepositoryUsesOneLock(t *testing.T) {
	root := fixture(t)
	e := attach(t, root, &scripted{})
	lock, err := e.lock()
	must(t, err)
	defer lock.Close()
	other := filepath.Join(root, "another")
	must(t, Init(e.repo.Dir, other, "fixture", []string{"app.go", "another_test.go"}))
	second, err := Open(e.repo.Dir, other)
	must(t, err)
	defer second.Close()
	if second.Work(context.Background(), true) == nil {
		t.Fatal("duplicate worker through a different state directory")
	}
}
func TestConcreteCriterion(t *testing.T) {
	for _, s := range []string{"TestTandemProbe/AC10 returned 5", "TestTandemProbe/AC1", "fakeTestTandemProbe/AC1 observed", "TestTandemProbe/AC1: -"} {
		if cites(s, "AC1") {
			t.Fatal(s)
		}
	}
	if !cites("TestTandemProbe/AC1 passed, status 200", "AC1") {
		t.Fatal("missed exact ID")
	}
	if subtests(strings.Replace(exampleProbe, "t.Run", "fake.Run", 1))["A"] || subtests(strings.Replace(exampleProbe, "t.Run", "// t.Run", 1))["A"] {
		t.Fatal("invalid subtest")
	}
}
