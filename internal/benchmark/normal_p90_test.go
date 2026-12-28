package benchmark

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type normalBatch struct {
	Model, Tree string
	Binary      string `json:"binary_sha256"`
	Freeze      string `json:"freeze_sha256"`
	Tasks       []struct {
		ID               string
		Contract         string `json:"contract_sha256"`
		Suite            string `json:"suite_sha256"`
		Checks, Parallel int
	}
}

func batchJSON(t *testing.T, path string, dst any) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", path))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, dst); err != nil {
		t.Fatal(path, err)
	}
	return b
}

func hash256(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func TestPublishedNormalBatch(t *testing.T) {
	const data = "docs/benchmarks/results/"
	var reg normalBatch
	registered := batchJSON(t, "cmd/normalpilot/m8.json", &reg)
	var ledger struct {
		Registration string `json:"registration_sha256"`
		Sessions     int    `json:"unique_sessions"`
		Trials       []normalTrial
	}
	batchJSON(t, data+"m8-development.json", &ledger)
	var observations struct{ Development []normalDevelopmentRow }
	raw := batchJSON(t, data+"m8-observations.json", &observations)
	score, err := Score(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if hash256(registered) != ledger.Registration || len(reg.Tasks) != 10 || len(ledger.Trials) != 10 || len(observations.Development) != 10 ||
		len(score.Development) != 1 || score.Acceptance.Total != 0 {
		t.Fatal("missing or mixed samples")
	}
	// A later correct score on a frozen candidate must not retroactively
	// supply an acceptance receipt or an elapsed time.
	var post struct {
		Task, Phase, Verdict string
		Total, Matched       int
		Confirmed            int64  `json:"confirmed_ms"`
		Suite                string `json:"suite_sha256"`
		Source               string `json:"original_grade_sha256"`
		Reproduced           bool   `json:"private_compile_failure_reproduced"`
	}
	batchJSON(t, data+"m8-d15-postmortem.json", &post)
	if post.Task != "D15" || post.Phase != "postmortem" || !post.Reproduced || post.Verdict != "PASS" || post.Matched != post.Total {
		t.Fatal("unverified D15 diagnostic")
	}
	group := score.Development[0]
	var previous int64
	var base string
	var times []int64
	sessions := map[string]bool{}
	total, parallel, onTime := 0, 0, 0
	for i, item := range reg.Tasks {
		trial := ledger.Trials[i]
		row := observations.Development[i]
		trial.check(t, row, item.Checks)
		if i == 0 {
			base = trial.Registration.Base
		}
		c := trial.Registration
		g := trial.Grading
		clock := trial.Timing
		if item.ID != fmt.Sprintf("D%d", i+13) || row.ID != item.ID || c.Model != reg.Model || c.Base != base || len(base) != 40 ||
			c.Tree != reg.Tree || c.Contract != item.Contract || g.Suite != item.Suite || g.Total != item.Checks ||
			reg.Binary != trial.Runtime || reg.Binary != g.Tool || reg.Freeze != g.Freeze {
			t.Fatal(item.ID, "registration or scoring input drift")
		}
		if item.ID == post.Task && (trial.Receipt != nil || row.Verified || row.Elapsed != nil || clock.State != "blocked" ||
			clock.Confirmed != post.Confirmed || item.Checks != post.Total || item.Suite != post.Suite || trial.GradeHash != post.Source) {
			t.Fatal("diagnostic substituted for an actual delivery or bound to a different trial")
		}
		if row.Verified && (row.Elapsed == nil || g.Executed == nil || *g.Executed != item.Checks) {
			t.Fatal(item.ID, "incomplete external review")
		}
		if clock.Confirmed <= previous || clock.Observed < clock.Confirmed || clock.Overlap != 0 || clock.Changed {
			t.Fatal(item.ID, "overlapping timelines or changed policy")
		}
		previous = clock.Observed
		if clock.Delivered != nil && (*clock.Delivered > clock.Observed || clock.FullAttempts < clock.Candidates) {
			t.Fatal(item.ID, "missing Full or invalid delivery time")
		}
		n := 0
		for _, call := range trial.Calls {
			if call.Outcome != "ok" && call.Thread == "" {
				continue
			}
			key, err := hex.DecodeString(call.Thread)
			if err != nil || len(key) != 32 || sessions[call.Thread] {
				t.Fatal(item.ID, "absent or shared model session")
			}
			sessions[call.Thread] = true
			n++
		}
		if n != trial.Sessions {
			t.Fatal(item.ID, "incorrect thread count")
		}
		total += item.Checks
		parallel += item.Parallel
		if row.Verified {
			times = append(times, *row.Elapsed)
			if *row.Elapsed < 300000 {
				onTime++
			}
		}
	}
	if total != 4132 || parallel != 503 || len(sessions) != ledger.Sessions || group.Under300 != onTime || group.Unfinished != 10-len(times) {
		t.Fatal("inconsistent denominator, session or check counts")
	}
	slices.Sort(times)
	for rank, p := range map[int]*int64{5: group.P50, 9: group.P90} {
		if (len(times) < rank) != (p == nil) || p != nil && *p != times[rank-1] {
			t.Fatal("wrong nearest rank", rank)
		}
	}
}

// The two abandoned confirmations stay visible. The next eight tasks must
// match their original inputs, even though they never started in batch one.
func TestInterruptedBatchAccounting(t *testing.T) {
	const dir = "docs/benchmarks/results/"
	var old, newReg normalBatch
	initial := batchJSON(t, dir+"m8-interrupted-registration.json", &old)
	batchJSON(t, "cmd/normalpilot/m8.json", &newReg)
	var stop struct {
		Registration string `json:"registration_sha256"`
		Confirmed    []struct {
			ID       string
			Verified bool
			Receipt  *int
			Elapsed  *int `json:"elapsed_ms"`
			Attempts []normalAttempt
		}
		Unconfirmed []string
	}
	batchJSON(t, dir+"m8-interrupted.json", &stop)
	if stop.Registration != hash256(initial) || len(old.Tasks) != 10 || len(stop.Confirmed) != 2 || len(stop.Unconfirmed) != 8 ||
		old.Model != newReg.Model || old.Tree != newReg.Tree || old.Binary == newReg.Binary {
		t.Fatal("lost original trial or build identity")
	}
	for i, x := range stop.Confirmed {
		if x.ID != old.Tasks[i].ID || x.Verified || x.Receipt != nil || x.Elapsed != nil || len(x.Attempts) == 0 ||
			x.Attempts[len(x.Attempts)-1].Outcome != []string{"failed", "interrupted"}[i] {
			t.Fatal("unexpected prior result", x.ID)
		}
	}
	for i, id := range stop.Unconfirmed {
		if old.Tasks[i+2] != newReg.Tasks[i] || newReg.Tasks[i].ID != id {
			t.Fatal("unstarted task changed", id)
		}
	}
}

func TestNormalBatchFiveMinuteBoundary(t *testing.T) {
	// In a batch of ten, a single failed delivery can fall above P90.
	// Two missing confirmations or a ninth result at 300s cannot pass.
	for _, tc := range []struct {
		ninth    int
		verified bool
		want     int
	}{
		{299999, true, 299999}, {300000, true, 300000}, {1000, false, 0},
	} {
		rows := make([]json.RawMessage, 10)
		for i := range rows {
			elapsed, verified := 1000, true
			if i == 8 {
				elapsed, verified = tc.ninth, tc.verified
			}
			if i == 9 {
				verified = false
			}
			rows[i] = json.RawMessage(fmt.Sprintf(`{"id":"D%d","workload":"isolated","difficulty":"Normal","elapsed_ms":%d,"queue_ms":0,"verified":%t,"candidates":1}`, i+13, elapsed, verified))
		}
		groups, err := development(rows)
		if err != nil {
			t.Fatal(err)
		}
		g := groups[0]
		if (tc.want == 0) != (g.P90 == nil) || g.P90 != nil && *g.P90 != int64(tc.want) ||
			(g.Under300 >= 9) != (tc.want > 0 && tc.want < 300000) {
			t.Fatal(tc, g)
		}
	}
}
