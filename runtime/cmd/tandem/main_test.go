package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tandem.local/runtime/internal/core"
)

const example = "../../examples/d04.yaml"

func TestContract(t *testing.T) {
	c, err := core.LoadContract(example)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != "D04" || len(c.Criteria) != 7 {
		t.Fatalf("unexpected contract %q with %d criteria", c.ID, len(c.Criteria))
	}
	for n, ac := range c.Criteria {
		if ac.ID != fmt.Sprintf("AC%02d", n+1) {
			t.Fatal(ac.ID)
		}
	}
}

func TestQueue(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v %s", args[0], err, b)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.org/fixture\n"), 0644); err != nil {
		t.Fatal(err)
	}
	git("add", "go.mod")
	git("-c", "user.email=test@localhost", "-c", "user.name=test", "commit", "-qm", "fixture")

	invoke := func(success bool, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := run(context.Background(), append([]string{"--project", dir}, args...), &out, &stderr)
		if success {
			if code != 0 || stderr.Len() != 0 || !json.Valid(out.Bytes()) {
				t.Fatalf("%s failed: %d %q %q", args[0], code, out.String(), stderr.String())
			}
		} else {
			if code == 0 || out.Len() != 0 || !json.Valid(stderr.Bytes()) || strings.Contains(stderr.String(), "private_marker") || strings.Contains(stderr.String(), dir) {
				t.Fatalf("unexpected failure response for %s: %d %q %q", args[0], code, out.String(), stderr.String())
			}
		}
		return out.String()
	}
	initArgs := []string{"init", "--allow", "catalog.go", "--allow", "pagination_test.go"}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("dirty\n"), 0644); err != nil {
		t.Fatal(err)
	}
	invoke(false, initArgs...)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.org/fixture\n"), 0644); err != nil {
		t.Fatal(err)
	}
	invoke(true, initArgs...)
	if got := invoke(true, "queue"); !strings.Contains(got, `"total":0`) {
		t.Fatal(got)
	}
	invoke(false, initArgs...)
	invoke(true, "worker", "--once") // The empty queue must return without a model call.
	invoke(true, "verify")
	if got := invoke(true, "status"); got != "[]\n" {
		t.Fatal(got)
	}
	path := filepath.Join(home, "private_marker.yaml")
	if err := os.WriteFile(path, []byte("private_marker: not_a_field\n"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(false, "add", path)
	invoke(false, "add", example, "--priority", "private_marker")
	invoke(false, "help", "private_marker")
	invoke(false, "status", "--private_marker")
	invoke(false, "private_marker")
	invoke(true, "add", example, "--priority", "17")
	invoke(false, "add", example)
	status := func() core.Status {
		t.Helper()
		var jobs []core.Status
		if err := json.Unmarshal([]byte(invoke(true, "status")), &jobs); err != nil || len(jobs) != 1 {
			t.Fatal(err, jobs)
		}
		return jobs[0]
	}
	before := status()
	if before.ID != "D04" || before.State != "queued" || before.Priority != 17 || before.Confirmed <= 0 {
		t.Fatalf("unexpected queued job %+v", before)
	}
	invoke(false, "prioritize", "D04", "private_marker")
	invoke(true, "prioritize", "D04", "-5")
	after := status()
	if after.Priority != -5 || after.Confirmed != before.Confirmed {
		t.Fatalf("unexpected priority change %+v", after)
	}
	git("update-ref", "refs/tandem/delivered", "HEAD")
	invoke(false, "verify")
}
