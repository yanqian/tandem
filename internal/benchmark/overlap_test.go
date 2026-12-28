package benchmark

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// Claim and receipt times in a timing report alone cannot establish queue
// latency. Cross-check the snapshots recorded independently during the run.
type pilotTimes struct {
	ID        string
	Confirmed int64 `json:"confirmed_ms"`
	Claimed   int64 `json:"claimed_ms"`
	Delivered int64 `json:"delivered_ms"`
}

func (p pilotTimes) consistent(rows []pilotTimes, now int64) bool {
	for _, r := range rows {
		if r.ID != p.ID {
			continue
		}
		if r.Confirmed != p.Confirmed || r.Confirmed > now {
			return false
		}
		return (r.Claimed == p.Claimed && r.Claimed <= now || r.Claimed == 0 && now <= p.Claimed) &&
			(r.Delivered == p.Delivered && r.Delivered <= now || r.Delivered == 0 && now <= p.Delivered)
	}
	return now <= p.Confirmed
}

func TestSnapshotClockDisagreement(t *testing.T) {
	p := pilotTimes{"D01", 100, 200, 300}
	for _, r := range []pilotTimes{{"D01", 101, 200, 300}, {"D01", 100, 100, 300}, {"D01", 100, 200, 0}, {"D01", 100, 200, 299}} {
		if p.consistent([]pilotTimes{r}, 350) {
			t.Fatal("accepted changed observation", r)
		}
	}
	if !p.consistent([]pilotTimes{{"D01", 100, 0, 0}}, 150) || !p.consistent([]pilotTimes{p}, 300) {
		t.Fatal("expected consistent snapshot")
	}
}

func TestPublishedOverlap(t *testing.T) {
	for _, trial := range []string{"m5-first", "m5-retest", "m5-model62"} {
		t.Run(trial, func(t *testing.T) {
			read := func(name string) []byte {
				data, err := os.ReadFile("../../docs/benchmarks/results/" + trial + "-" + name + ".json")
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			raw := read("observations")
			report, err := ScoreQueue(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			var input struct{ Jobs []json.RawMessage }
			var ledger struct {
				Queue []struct {
					At         int64 `json:"observed_ms"`
					Timestamps []pilotTimes
				}
				Timing []struct {
					pilotTimes
					Early    bool
					Model    int64 `json:"model_ms"`
					Overlap  int64 `json:"queue_overlap_ms"`
					Attempts []struct {
						Step  string
						Start int64 `json:"started_ms"`
						End   int64 `json:"ended_ms"`
					}
				}
				Audit struct {
					Receipts int
					Attempts int `json:"attempts_bound"`
					Jobs     []struct {
						pilotTimes
						Revision string
						Overlap  int64 `json:"queue_overlap_ms"`
					}
					Metrics struct {
						Model    int64 `json:"provider_ms"`
						Busy     int64 `json:"provider_busy_ms"`
						Parallel int64 `json:"parallel_provider_ms"`
						Overlap  int64 `json:"queue_overlap_ms"`
					}
				} `json:"independent_audit"`
				External struct {
					Correct  int
					Verified bool `json:"receipts_verified"`
					Rows     []struct {
						ID, Revision, Verdict string
						Matched               int
					}
				} `json:"post_delivery"`
			}
			if json.Unmarshal(raw, &input) != nil || json.Unmarshal(read("queue"), &ledger) != nil ||
				len(ledger.Timing) != 3 || len(ledger.Queue) < 3 || len(ledger.Audit.Jobs) != 3 || len(ledger.External.Rows) != 3 ||
				!ledger.External.Verified || report.Correct != ledger.External.Correct || report.Correct != ledger.Audit.Receipts {
				t.Fatal("unreconciled trial")
			}
			var model, overlap int64
			attempts := 0
			for i, x := range ledger.Timing {
				var j sample
				if err := j.decode(input.Jobs[i]); err != nil {
					t.Fatal(err)
				}
				a, v := ledger.Audit.Jobs[i], ledger.External.Rows[i]
				if j.id != x.ID || x.pilotTimes != a.pilotTimes || j.confirmation != x.Confirmed || j.queue == nil || *j.queue != x.Claimed-x.Confirmed ||
					(j.elapsed != nil) != (x.Delivered != 0) || j.elapsed != nil && *j.elapsed != x.Delivered-x.Confirmed ||
					v.ID != j.id || v.Revision != j.revision || a.Revision != j.revision || v.Verdict != j.verdict || v.Matched != j.matched {
					t.Fatal("ledger mismatch", j.id)
				}
				for _, q := range ledger.Queue {
					if !x.consistent(q.Timestamps, q.At) {
						t.Fatal("clock mismatch", x.ID, q.At)
					}
				}
				var early int64
				prev := x.Confirmed
				for _, step := range x.Attempts {
					if step.Start < prev || step.End < step.Start {
						t.Fatal("invalid attempt", step)
					}
					if step.Start < x.Claimed {
						if !x.Early || step.Step != "plan" {
							t.Fatal("premature development", step)
						}
						early += min(x.Claimed, step.End) - step.Start
					}
					prev = step.End
					attempts++
				}
				if x.Overlap != early || a.Overlap != early {
					t.Fatal("incorrect overlap", j.id)
				}
				model += x.Model
				overlap += early
			}
			m := ledger.Audit.Metrics
			if attempts != ledger.Audit.Attempts || m.Model != model || m.Overlap != overlap || m.Busy+m.Parallel != model {
				t.Fatal("incorrect totals", m)
			}
		})
	}
}
