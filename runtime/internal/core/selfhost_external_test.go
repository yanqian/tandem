package core

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// This checks the host-side installation mechanics with controlled roles
// and checks. Nothing in this fixture attests to a real model delivery.
func TestStationControllerHost(t *testing.T) {
	if os.Getenv("M20_TEST_BUILD") != "1" {
		t.Skip("opt-in host CLI integration")
	}
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	mod, err := filepath.Abs("../..")
	must(t, err)
	tool := func(args ...string) string {
		c := exec.Command("go", args...)
		c.Dir = mod
		out, err := c.Output()
		if err != nil {
			t.Fatal(args, err)
		}
		return string(out)
	}
	controller := filepath.Join(root, "tandemctl")
	frozen := filepath.Join(root, "tandem")
	tool("build", "-o", controller, "./cmd/tandemctl")
	tool("build", "-o", frozen, "./cmd/tandem")
	src, err := os.ReadFile(frozen)
	must(t, err)
	if os.Getenv("GOMODCACHE") == "" {
		cache := tool("env", "GOMODCACHE")
		t.Setenv("GOMODCACHE", cache[:len(cache)-1])
	}
	t.Setenv("HOME", root)
	store := filepath.Join(root, "versions")
	ctl := func(ok bool, args ...string) string {
		t.Helper()
		cmd := exec.Command(controller, append([]string{"--store", store}, args...)...)
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok {
			t.Fatalf("%q: %v %s", args, err, out)
		}
		if !ok {
			return ""
		}
		var report struct{ Current string }
		must(t, json.Unmarshal(out, &report))
		return report.Current
	}
	v0 := hash(src)
	if ctl(true, "bootstrap", frozen, v0) != v0 {
		t.Fatal("wrong root")
	}
	project := filepath.Join(root, "station1")
	must(t, os.Mkdir(project, 0700))
	must(t, os.CopyFS(filepath.Join(project, "runtime"), os.DirFS(mod)))
	for _, name := range []string{"go.mod", "Makefile"} {
		b, err := os.ReadFile(filepath.Join(mod, "..", name))
		must(t, err)
		must(t, os.WriteFile(filepath.Join(project, name), b, 0600))
	}
	git(t, project, "init", "-q")
	git(t, project, "add", ".")
	git(t, project, "commit", "-qm", "fixture")
	init := func(p, test string) {
		ctl(true, "run", p, "init", "--self-host", "--cli", "runtime/cmd/tandem", "--check-target", "check", "--allow", "runtime/cmd/tandem/app.go", "--allow", "runtime/cmd/tandem/"+test+"_test.go")
	}
	init(project, "One")
	_, state, err := Locations(project)
	must(t, err)
	e, err := Open(project, state)
	must(t, err)
	defer e.Close()
	// Fixture-only binding to the externally built producer. The controlled
	// worker runs in this test process, not through a subscription.
	e.runtimeID = v0
	// A valid clean checkout at a different HEAD still cannot run the
	// selected tool against an existing workstation's authority.
	git(t, project, "commit", "--allow-empty", "-qm", "moved workstation")
	ctl(false, "run", project, "verify")
	git(t, project, "checkout", "-q", "--detach", e.policy.Baseline)
	extra := filepath.Join(project, "dirty")
	must(t, os.WriteFile(extra, []byte("unexpected"), 0600))
	ctl(false, "run", project, "verify")
	must(t, os.Remove(extra))
	ctl(true, "run", project, "verify")
	f := stationScript{&scripted{}}
	e.agent, e.tests = f, f
	rev := regressionDeliver(t, e, sample("One"))
	ctl(false, "promote", project, rev)
	ctl(false, "promote", project, "HEAD")
	must(t, e.RegressionWorker(ctx, true))
	v1 := ctl(true, "promote", project, rev)
	if v1 == v0 || len(v1) != 64 {
		t.Fatal("no version change")
	}
	if ctl(true, "audit") != v1 {
		t.Fatal("audit moved selector")
	}
	second := filepath.Join(root, "station2")
	git(t, root, "clone", "-q", "--no-local", project, second)
	git(t, second, "fetch", "-q", project, "refs/tandem/delivered")
	git(t, second, "checkout", "-q", "--detach", rev)
	init(second, "Two")
	ctl(true, "run", second, "verify")
	ctl(false, "run", project, "status")
	ctl(false, "rollback", v0)
	if ctl(true, "retire", second) != v1 || ctl(true, "rollback", v0) != v0 {
		t.Fatal("failed to roll back")
	}
	ctl(false, "run", second, "status")
	ctl(false, "run", project, "init")
	must(t, e.Verify(ctx))
}
