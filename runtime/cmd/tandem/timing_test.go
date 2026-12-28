package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tandem.local/runtime/internal/core"
)

func TestTimingCLI(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	project, state, err := core.Locations(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = core.Init(project, state, "fixture", []string{"catalog.go", "pagination_test.go"}); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	invoke := func(job string) int {
		out.Reset()
		stderr.Reset()
		return run(context.Background(), []string{"--project", project, "timing", job}, &out, &stderr)
	}
	if invoke("D04") == 0 {
		t.Fatal("opened missing database")
	}
	if _, err = os.Stat(filepath.Join(state, "state.db")); !os.IsNotExist(err) {
		t.Fatal("timing initialized a new database")
	}
	e, err := core.Open(project, state)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	c, err := core.LoadContract(example)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Add(context.Background(), c, 0); err != nil {
		t.Fatal(err)
	}
	if invoke("private_marker") == 0 || out.Len() != 0 || strings.Contains(stderr.String(), "private_marker") || strings.Contains(stderr.String(), state) {
		t.Fatal(out.String(), stderr.String())
	}
	var x core.Timing
	if invoke("D04") != 0 || json.Unmarshal(out.Bytes(), &x) != nil || x.ID != "D04" || x.State != "queued" || x.Under300s != nil || x.Benchmark != "unverified" || strings.Contains(out.String(), project) {
		t.Fatal(out.String(), stderr.String())
	}
}
