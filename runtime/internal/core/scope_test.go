package core

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func scoped() Contract {
	c := sample("One")
	c.Files = []string{"app.go", "One_test.go"}
	return c
}

func TestContractFilesAreNarrowingOnly(t *testing.T) {
	ctx := context.Background()
	e := attach(t, fixture(t), &scripted{mode: "forbid"})
	c := scoped()
	for _, files := range [][]string{{}, {"app.go"}, {"One_test.go"}, {"app.go", "app.go", "One_test.go"}, {"App.go", "One_test.go"}, {"other.go", "One_test.go"}, {"app.go", "../One_test.go"}, {"app.go", "One_test.go", "one_test.go"}} {
		c.Files = files
		if e.Add(ctx, c, 0) == nil {
			t.Fatalf("scope widened: %v", files)
		}
	}
	if count(t, e, "SELECT count(*) FROM jobs") != 0 || count(t, e, "SELECT count(*) FROM confirmations") != 0 {
		t.Fatal("partial enrollment")
	}
	c = sample("One")
	allow, err := c.scope(e.policy)
	must(t, err)
	if !slices.Equal(allow, e.policy.Allow) {
		t.Fatal("lost project scope on omitted field")
	}
	path := filepath.Join(t.TempDir(), "contract.yaml")
	raw, err := os.ReadFile("../../examples/queue/d01.yaml")
	must(t, err)
	for _, bad := range []string{"[]", "null", "{}", "[username.go, username.go]"} {
		b := bytes.Replace(raw, []byte("[username.go, username_test.go]"), []byte(bad), 1)
		must(t, os.WriteFile(path, b, 0600))
		if _, err = LoadContract(path); err == nil {
			t.Fatal("treated malformed files as omitted", bad)
		}
	}
}

func TestBoundContractIsCheckedBeforeClaimAndReplay(t *testing.T) {
	ctx := context.Background()
	for _, phase := range []string{"queued", "active", "delivered"} {
		t.Run(phase, func(t *testing.T) {
			actor := &scripted{}
			e := attach(t, fixture(t), actor)
			c := scoped()
			must(t, e.Add(ctx, c, 0))
			must(t, e.Prioritize(c.ID, 42))
			if phase == "active" {
				_, err := e.claim(ctx)
				must(t, err)
			}
			if phase == "delivered" {
				must(t, e.Work(ctx, true))
				must(t, e.Verify(ctx))
				_, err := e.db.Exec("DELETE FROM confirmations")
				must(t, err)
				if e.Verify(ctx) == nil {
					t.Fatal("accepted lost confirmation")
				}
				return
			}
			c.Files = nil
			_, err := e.db.Exec("UPDATE jobs SET contract=?", encode(c))
			must(t, err)
			actor.mode = "forbid"
			if _, err = ReadQueue(ctx, e.repo.Dir, e.state); err == nil {
				t.Fatal("trusted changed scope")
			}
			if e.Work(ctx, true) == nil || count(t, e, "SELECT count(*) FROM attempts") != 0 {
				t.Fatal("ran changed contract")
			}
		})
	}
}

type scopeAgent struct {
	*repairFlow
	corrupt string
}

func (a scopeAgent) Call(ctx context.Context, request, schema []byte) ([]byte, []byte, error) {
	var req struct {
		Role      string
		Materials struct{ Allowed []string }
	}
	must(a.t, json.Unmarshal(request, &req))
	raw, events, err := a.repairFlow.Call(ctx, request, schema)
	if req.Role == "code" || strings.HasPrefix(req.Role, "repair.") {
		if !slices.Equal(req.Materials.Allowed, scoped().Files) || bytes.Contains(request, []byte("Two_test.go")) {
			a.t.Fatal("wrong handoff scope")
		}
		if req.Role == a.corrupt {
			var p proposal
			must(a.t, json.Unmarshal(raw, &p))
			p.Files = append(p.Files, change{"Two_test.go", "package main\nimport \"testing\"\nfunc TestSide(t *testing.T){ t.Fatal() }"})
			raw = encode(p)
		}
	}
	return raw, events, err
}

func TestContractFilesBindBothCodingAndRepair(t *testing.T) {
	for _, bad := range []string{"code", "repair.1", ""} {
		t.Run(bad, func(t *testing.T) {
			ctx := context.Background()
			e, f := flow(t, fixture(t), 0)
			e.agent = scopeAgent{f, bad}
			must(t, e.Add(ctx, scoped(), 0))
			err := e.Work(ctx, true)
			if bad == "" {
				must(t, err)
				must(t, e.Verify(ctx))
				if len(f.probes) != 4 {
					t.Fatal("missing candidate checks")
				}
			} else if err == nil || count(t, e, "SELECT count(*) FROM receipts") != 0 || (bad == "code" && len(f.probes) > 0) || (bad == "repair.1" && len(f.probes) != 2) {
				t.Fatal("out of scope proposal reached checking", bad)
			}
		})
	}
}
