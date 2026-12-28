package gocheck

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestShards(t *testing.T) {
	names := []string{"TestA", "TestB", "TestC", "TestD", "TestOther", "TestNew", "TestEdge", "TestMore", "TestGo"}
	for _, cpus := range []int{1, 2, 4, 12, 100} {
		groups, script, err := shardPlan(names, cpus)
		if err != nil || len(groups) > 6 || len(groups) > max(1, cpus/2) {
			t.Fatal(cpus, err)
		}
		all := slices.Concat(groups...)
		slices.Sort(all)
		want := slices.Clone(names)
		slices.Sort(want)
		if !slices.Equal(all, want) || strings.Count(script, "wait ") != len(groups) || len(groups) > 1 && strings.Count(script, "-test.skip=") != 1 {
			t.Fatal(groups, script)
		}
		root := t.TempDir()
		for i, g := range groups {
			var b strings.Builder
			for _, n := range g {
				fmt.Fprintf(&b, "=== RUN   %s\n--- PASS: %s (0.00s)\n", n, n)
			}
			if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("core.%d", i)), []byte(b.String()+"PASS\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := verifyShards(root, groups); err != nil {
			t.Fatal(err)
		}
	}
	for _, names := range [][]string{nil, {"TestMain"}, {"TestA", "TestA"}, {"TestA|TestB"}, {"Test' ; exit 0"}} {
		if _, _, err := shardPlan(names, 12); err == nil {
			t.Fatal(names)
		}
	}
}
func TestShardFailureIsFatal(t *testing.T) {
	_, script, err := shardPlan([]string{"TestA", "TestB", "TestC", "TestD", "TestE", "TestF", "TestG"}, 12)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script, "driver", "/bin/sh", "-c", `case "$1" in -test.skip=*) echo done;; *) echo failed;exit 3;; esac`, "fixture")
	cmd.Env = []string{"WORK=" + dir, "PATH=/usr/bin:/bin"}
	log, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(log), "done") || !strings.Contains(string(log), "failed") {
		t.Fatal(err, string(log))
	}
}
func TestShardEvidence(t *testing.T) {
	dir := t.TempDir()
	run := "=== RUN   TestA\n"
	pass := "--- PASS: TestA (0.00s)\n"
	if err := os.WriteFile(filepath.Join(dir, "core.0"), []byte(run+pass), 0600); err != nil {
		t.Fatal(err)
	}
	if verifyShards(dir, [][]string{{"TestA"}}) == nil {
		t.Fatal("missing overall result")
	}
	for _, data := range []string{"", run, pass, run + pass + pass, run + run + pass, run + "--- FAIL: TestA (0.00s)\n", run + "--- SKIP: TestA (0.00s)\n", run + pass + "=== RUN   TestB\n", run + pass + "    --- SKIP: TestA/sub (0.00s)\n", run + pass + "    --- FAIL: TestA/sub (0.00s)\n"} {
		if err := os.WriteFile(filepath.Join(dir, "core.0"), []byte(data+"PASS\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if verifyShards(dir, [][]string{{"TestA"}}) == nil {
			t.Fatal(data)
		}
	}
}
