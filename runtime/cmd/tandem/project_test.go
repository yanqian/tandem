package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectCommands(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	dir := t.TempDir()
	entry := "runtime/cmd/tandem"
	if err = os.MkdirAll(filepath.Join(dir, entry), 0700); err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string]string{
		"go.mod":                 "module example.org/demo\n\ngo 1.23\n",
		"Makefile":               "check:\n\tgo vet ./...\n\tgo test -race -count=1 ./...\n",
		entry + "/main.go":       "package main\nfunc main(){}\n",
		entry + "/prior_test.go": "package main\n",
	} {
		if err = os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@localhost", "commit", "-qm", "base"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(b))
		}
	}
	call := func(want bool, args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		rc := run(context.Background(), append([]string{"--project", dir}, args...), &out, &diag)
		if want {
			if rc != 0 || !json.Valid(out.Bytes()) || diag.Len() != 0 {
				t.Fatalf("%s: %d %q", args[0], rc, diag.String())
			}
		} else if rc == 0 || out.Len() != 0 || !json.Valid(diag.Bytes()) || strings.Contains(diag.String(), "private_marker") || strings.Contains(diag.String(), dir) {
			t.Fatalf("unexpected response for %s: %d %q %q", args[0], rc, out.String(), diag.String())
		}
		return out.String()
	}
	initArgs := []string{"init", "--cli", entry, "--check-target", "check", "--allow", entry + "/main.go", "--allow", entry + "/inspect.go", "--allow"}
	for _, name := range []string{entry + "/prior_test.go", "outside_test.go", "../private_marker_test.go"} {
		call(false, append(initArgs, name)...)
	}
	call(true, append(initArgs, entry+"/inspect_test.go")...)
	call(false, "plan", filepath.Join(home, "private_marker"))
	call(false, "enqueue-plan", "private_marker")
	call(false, "recover", "private_marker", "--retry", "--replace-agent")
	call(false, "recovery", "private_marker")
	call(false, "release-check", "private_marker")
	call(true, "regression-status")
	call(true, "regression-worker", "--once")
	if got := call(true, "status"); got != "[]\n" {
		t.Fatal(got)
	}
	path := "../../examples/inspect.yaml"
	call(true, "inspect", path)
	call(true, "add", path)
	if got := call(true, "queue"); !strings.Contains(got, `"ready":["Inspect"]`) {
		t.Fatal(got)
	}
}
