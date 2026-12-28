package benchmark

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// The pilot roster and schedule are pre-registered. An offline summary is a
// computation over independently supplied observations, not a receipt verifier.
const (
	queueBase        = "62975fd2adce27c0dfcf610b5e9d2f7d208ba499"
	queueSuite       = "5151dbbc50f9b0a3bcbd1c262c7c4ae4ce92d2974a090b75e975ab6f106bfd9d"
	cutoff     int64 = 1200000
)

var commitID = regexp.MustCompile("^[0-9a-f]{40}$")

type QueueSample struct {
	ID         string `json:"id"`
	Offset     int64  `json:"arrival_ms"`
	Queue      *int64 `json:"queue_ms"`
	Processing *int64 `json:"processing_ms"`
	Total      *int64 `json:"elapsed_ms"`
	Correct    bool   `json:"correct"`
}

type QueueReport struct {
	Jobs         []QueueSample `json:"jobs"`
	Confirmed    int           `json:"confirmed"`
	Correct      int           `json:"correct"`
	First        int           `json:"first_candidate_correct"`
	Supplements  int           `json:"supplements"`
	Blocked      int           `json:"blocked"`
	Unfinished   int           `json:"unfinished"`
	FalseAccepts int           `json:"false_accepts"`
	Inconclusive int           `json:"inconclusive"`
	PeakQueued   int           `json:"peak_queued"`
	PeakPending  int           `json:"peak_queued_and_active"`
	QueuedAtEnd  int           `json:"queued_at_end"`
	Window       int64         `json:"window_ms"`
	PerHour      float64       `json:"correct_per_hour"`
}

type sample struct {
	id, state, revision, parent, verdict string
	confirmation                         int64
	queue, elapsed                       *int64
	receipt                              bool
	matched, candidates, supplements     int
}

func (j *sample) decode(raw json.RawMessage) error {
	return object(raw, map[string]any{
		"id": &j.id, "state": &j.state, "confirmed_ms": &j.confirmation, "queue_ms": &j.queue, "elapsed_ms": &j.elapsed,
		"revision": &j.revision, "parent": &j.parent, "receipt_verified": &j.receipt, "verdict": &j.verdict,
		"matched": &j.matched, "candidates": &j.candidates, "supplements": &j.supplements,
	})
}

func ScoreQueue(in io.Reader) (QueueReport, error) {
	var raw json.RawMessage
	dec := json.NewDecoder(in)
	if dec.Decode(&raw) != nil || dec.Decode(&json.RawMessage{}) != io.EOF {
		return QueueReport{}, errors.New("expected one pilot")
	}
	var rows []json.RawMessage
	var version int
	var base, suite string
	err := object(raw, map[string]any{"version": &version, "baseline": &base, "suite_sha256": &suite, "jobs": &rows})
	if err != nil || version != 1 || base != queueBase || suite != queueSuite || len(rows) != 3 {
		return QueueReport{}, errors.New("wrong pilot, suite or roster")
	}
	var jobs [3]sample
	for i, row := range rows {
		if err = jobs[i].decode(row); err != nil {
			return QueueReport{}, fmt.Errorf("row %d: %w", i, err)
		}
	}
	return summarize(jobs)
}

func summarize(jobs [3]sample) (QueueReport, error) {
	start := jobs[0].confirmation
	bad := errors.New("invalid pilot schedule, delivery chain or evidence")
	if start <= 0 || start > 1<<62 {
		return QueueReport{}, bad
	}
	report := QueueReport{Confirmed: len(jobs)}
	previous := queueBase
	seen := map[string]bool{previous: true}
	free := start
	stopped := false
	for i, j := range jobs {
		offset := j.confirmation - start
		target := int64(i) * 60000
		if j.id != fmt.Sprintf("D0%d", i+1) || offset < target-1000 || offset > target+1000 ||
			j.candidates < 0 || j.candidates > 4 || j.supplements < 0 || j.supplements > j.candidates {
			return QueueReport{}, bad
		}
		s := QueueSample{ID: j.id, Offset: offset, Queue: j.queue, Total: j.elapsed}
		report.Supplements += j.supplements
		if j.queue != nil {
			if stopped || *j.queue < 0 || *j.queue > cutoff-offset || j.confirmation+*j.queue < free {
				return QueueReport{}, bad
			}
			free = j.confirmation + *j.queue
		}
		switch j.state {
		case "delivered":
			if j.queue == nil || j.elapsed == nil || *j.elapsed <= *j.queue || *j.elapsed > cutoff-offset ||
				!j.receipt || !commitID.MatchString(j.revision) || seen[j.revision] || j.parent != previous || j.candidates == 0 {
				return QueueReport{}, bad
			}
			previous = j.revision
			seen[previous] = true
			free = j.confirmation + *j.elapsed
			work := *j.elapsed - *j.queue
			s.Processing = &work
			switch {
			case j.verdict == "PASS" && j.matched == 111:
				s.Correct = true
				report.Correct++
				if j.candidates == 1 {
					report.First++
				}
			case j.verdict == "REJECT" && j.matched >= 0 && j.matched < 111:
				report.FalseAccepts++
			case j.verdict == "INCONCLUSIVE" && j.matched == 0:
				report.Inconclusive++
			default:
				return QueueReport{}, bad
			}
		case "queued", "active", "blocked":
			if (j.state == "queued") != (j.queue == nil) || j.elapsed != nil || j.receipt || j.revision != "" ||
				j.parent != "" || j.verdict != "INCONCLUSIVE" || j.matched != 0 || (j.state == "queued" && j.candidates != 0) {
				return QueueReport{}, bad
			}
			if j.state == "blocked" {
				report.Blocked++
			} else {
				stopped = true
			}
			if j.state == "queued" {
				report.QueuedAtEnd++
			}
		default:
			return QueueReport{}, bad
		}
		report.Jobs = append(report.Jobs, s)
		// Queue intervals are half-open [confirmed,claimed). Count only proven
		// occupancy. A blocked job has no reliable end-of-processing timestamp.
		queued, busy := 0, 0
		for _, p := range jobs[:i+1] {
			if p.queue == nil || p.confirmation+*p.queue > j.confirmation {
				queued++
			} else if p.state == "active" || p.elapsed != nil && p.confirmation+*p.elapsed > j.confirmation {
				busy++
			}
		}
		report.PeakQueued = max(report.PeakQueued, queued)
		report.PeakPending = max(report.PeakPending, queued+busy)
	}
	report.Unfinished = report.Confirmed - report.Correct
	report.Window = free - start
	if report.Unfinished != 0 {
		report.Window = cutoff
	}
	report.PerHour = float64(report.Correct) * 3600000 / float64(report.Window)
	return report, nil
}
