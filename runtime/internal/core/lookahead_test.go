package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// The foreground cannot finish coding until the test has observed blind
// planning. A plan may straddle a claim, but no later step may do so.
type planGate struct {
	code, plan, releaseCode, releasePlan chan struct{}
}

func (g planGate) Check(context.Context) error { return nil }
func (g planGate) Call(ctx context.Context, request, spec []byte) ([]byte, []byte, error) {
	var in struct {
		Contract  Contract
		Role      string
		Materials obj
	}
	if err := json.Unmarshal(request, &in); err != nil {
		return nil, nil, err
	}
	var gate chan struct{}
	switch in.Contract.ID + "/" + in.Role {
	case "One/code":
		close(g.code)
		gate = g.releaseCode
	case "Two/plan":
		if len(in.Materials) != 0 || bytes.Contains(request, []byte("private-witness")) {
			return nil, nil, errors.New("plan received private material")
		}
		close(g.plan)
		gate = g.releasePlan
	}
	if gate != nil {
		select {
		case <-ctx.Done():
			return nil, []byte("private-interruption"), ctx.Err()
		case <-gate:
		}
	}
	return new(scripted).Call(ctx, request, spec)
}

func TestEarlyPlanHandoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	root := fixture(t)
	e := attach(t, root, &scripted{})
	g := planGate{make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})}
	e.agent = g
	client := attach(t, root, &scripted{mode: "forbid"})
	must(t, e.Add(ctx, sample("One"), 0))
	done := make(chan error, 1)
	go func() { done <- e.Work(ctx, false) }()
	defer func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	wait := func(signal chan struct{}) {
		t.Helper()
		select {
		case <-signal:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	wait(g.code)
	must(t, client.Add(ctx, sample("Three", "One"), -1))
	must(t, client.Add(ctx, sample("Two"), 0))
	wait(g.plan)
	q, err := ReadQueue(ctx, e.repo.Dir, e.state)
	must(t, err)
	if q.Queued != 2 || q.Waiting != 1 || !slices.Equal(q.Ready, []string{"Two"}) || !q.Jobs[2].Early || q.Jobs[2].Claimed != nil || q.Jobs[1].Early {
		t.Fatal(q)
	}
	timing := func() *Timing {
		t.Helper()
		x, err := ReadTiming(ctx, e.repo.Dir, e.state, "Two")
		must(t, err)
		if !x.Early || x.Run == nil || bytes.Contains(encode(x), []byte("private-")) {
			t.Fatal(x)
		}
		return x
	}
	before := timing()
	if before.State != "queued" || before.Queue != before.Total || before.Model != before.QueueOverlap || before.ModelAttempts != 1 {
		t.Fatal(before)
	}
	close(g.releaseCode)
	for timing().State == "queued" {
		waitTick(t, ctx)
	}
	claimed := timing()
	if claimed.State != "active" || len(claimed.Attempts) != 1 || claimed.Attempts[0].Ended != nil || claimed.QueueOverlap <= 0 ||
		claimed.Total != claimed.Queue+claimed.Model+claimed.Other-claimed.QueueOverlap {
		t.Fatal(claimed)
	}
	close(g.releasePlan)
	for timing().State == "active" {
		waitTick(t, ctx)
	}
	x := timing()
	if x.State != "delivered" || *x.Run != *before.Run || x.FullAttempts != 1 || x.ModelAttempts != 3 ||
		x.QueueOverlap != *x.Claimed-x.Attempts[0].Started || x.Attempts[1].Started < *x.Attempts[0].Ended ||
		x.Total != x.Queue+x.Model+x.Verification+x.Other-x.QueueOverlap {
		t.Fatal(x)
	}
}

func waitTick(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(15 * time.Millisecond):
	}
}

func TestReservedPlanRecovery(t *testing.T) {
	for _, mode := range []string{"complete", "orphan", "tamper", "exhausted", "reorder"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			root := fixture(t)
			e := attach(t, root, &scripted{})
			must(t, e.Add(ctx, sample("One"), 0))
			first, err := e.claim(ctx)
			must(t, err)
			must(t, e.Add(ctx, sample("Two"), 0))
			s, err := e.reserve(ctx, first.Run)
			must(t, err)
			if !s.Early || s.Head != "" || s.Base != "" || s.Tip != "" {
				t.Fatal(s)
			}
			if mode == "orphan" {
				must(t, e.startAttempt(ctx, s.Run, "plan", 1, true))
			} else {
				if mode == "exhausted" {
					e.agent = badPlan{}
				}
				r := run{e: e, s: s}
				_, err = r.plan(ctx)
				if mode == "exhausted" {
					var reject rejection
					if !errors.As(err, &reject) {
						t.Fatal(err)
					}
				} else {
					must(t, err)
				}
			}
			if mode == "tamper" {
				_, err = e.db.Exec("UPDATE results SET value=? WHERE run=?", encode(plan{Probe: exampleProbe + "\\n"}), s.Run)
				must(t, err)
			}
			must(t, e.Close())
			f := &scripted{}
			e = attach(t, root, f)
			must(t, e.Work(ctx, true))
			if mode == "reorder" {
				must(t, e.Add(ctx, sample("Three"), 0))
				must(t, e.Prioritize("Three", 20))
				must(t, e.Work(ctx, true))
			}
			f.calls = nil
			err = e.Work(ctx, true)
			jobs, readErr := e.Status()
			must(t, readErr)
			if jobs[1].Run != s.Run {
				t.Fatal(jobs)
			}
			if mode == "tamper" || mode == "exhausted" {
				if err == nil || len(f.calls) != 0 || jobs[1].Revision != "" {
					t.Fatal(err, jobs, f.calls)
				}
				if mode == "exhausted" && (jobs[1].State != "blocked" || jobs[1].Attempts != 2) {
					t.Fatal(jobs)
				}
				return
			}
			must(t, err)
			must(t, e.Verify(ctx))
			want := "code,full,probe,review"
			if mode == "orphan" {
				want = "plan," + want
				if count(t, e, "SELECT count(*) FROM attempts WHERE outcome='interrupted'") != 1 {
					t.Fatal("lost orphan")
				}
			}
			if strings.Join(f.calls, ",") != want {
				t.Fatal(f.calls)
			}
			if mode == "reorder" && git(t, e.repo.Dir, "rev-parse", jobs[1].Revision+"^") != jobs[2].Revision {
				t.Fatal(jobs)
			}
		})
	}
}

type badPlan struct{}

func (badPlan) Check(context.Context) error { return nil }
func (badPlan) Call(context.Context, []byte, []byte) ([]byte, []byte, error) {
	return []byte("{}"), []byte("bad plan"), nil
}
