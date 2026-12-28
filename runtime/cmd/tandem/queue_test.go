package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"tandem.local/runtime/internal/core"
)

func TestQueueReadOnlyCLI(t *testing.T) {
	ctx := context.Background()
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
	invoke := func() int {
		out.Reset()
		stderr.Reset()
		return run(ctx, []string{"--project", project, "queue"}, &out, &stderr)
	}
	file := filepath.Join(state, "state.db")
	if invoke() == 0 || out.Len() != 0 || !json.Valid(stderr.Bytes()) || bytes.Contains(stderr.Bytes(), []byte(state)) {
		t.Fatal(out.String(), stderr.String())
	}
	if _, err = os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("queue initialized DB")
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
	c.Goal = "private_marker"
	if err = e.Add(ctx, c, 3); err != nil {
		t.Fatal(err)
	}
	var q core.Queue
	if invoke() != 0 || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &q) != nil || len(q.Ready) != 1 || q.Ready[0] != "D04" || q.Total != 1 || q.MaxQueue != q.Jobs[0].Queue || bytes.Contains(out.Bytes(), []byte(c.Goal)) {
		t.Fatal(out.String(), stderr.String())
	}
}
