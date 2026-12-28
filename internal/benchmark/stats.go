// Package benchmark summarizes independently reviewed M0 observations.
package benchmark

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

type Group struct {
	Workload       string   `json:"workload"`
	Difficulty     string   `json:"difficulty"`
	Total          int      `json:"total"`
	Unverified     int      `json:"unverified"`
	MissingElapsed int      `json:"missing_elapsed"`
	Unfinished     int      `json:"unfinished"`
	Under300       int      `json:"correct_under_300s"`
	OnTimeRate     float64  `json:"on_time_rate"`
	FirstCorrect   int      `json:"first_candidate_correct"`
	FirstRate      float64  `json:"first_candidate_rate"`
	P50            *int64   `json:"p50_ms"`
	P90            *int64   `json:"p90_ms"`
	Paired         int      `json:"queue_service_samples"`
	MeanQueue      *float64 `json:"mean_queue_ms"`
	MeanService    *float64 `json:"mean_service_ms"`
	times          []int64
	queue, service float64
}

type Row struct {
	Total        int `json:"total"`
	Pass         int `json:"PASS"`
	Reject       int `json:"REJECT"`
	Inconclusive int `json:"INCONCLUSIVE"`
	NoVerdict    int `json:"NO_VERDICT"`
}

type Acceptance struct {
	Total           int             `json:"total"`
	Matrix          map[string]*Row `json:"matrix"`
	Detected        int             `json:"confirmed_detections"`
	WrongReason     int             `json:"defect_rejections_without_confirmed_reason"`
	DetectionRate   *float64        `json:"detection_rate"`
	PassRate        *float64        `json:"correct_pass_rate"`
	FalseRejectRate *float64        `json:"false_rejection_rate"`
}

type Report struct {
	Development []Group    `json:"development"`
	Acceptance  Acceptance `json:"acceptance"`
}

// Require exact, unique keys. In particular, a missing bool cannot become false
// and a missing timing field cannot silently turn into an explicit null.
func object(raw []byte, fields map[string]any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return fmt.Errorf("expected object")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		dst, known := fields[name]
		if !ok || !known {
			return fmt.Errorf("unexpected or duplicate field %q", name)
		}
		delete(fields, name)
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return err
		}
		if string(v) == "null" && name != "elapsed_ms" && name != "queue_ms" {
			return fmt.Errorf("%s cannot be null", name)
		}
		if err := json.Unmarshal(v, dst); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if _, err := d.Token(); err != nil {
		return err
	}
	if len(fields) > 0 {
		return fmt.Errorf("missing required fields")
	}
	return nil
}

func uniqueID(seen map[string]bool, id string) error {
	if strings.TrimSpace(id) == "" || id != strings.TrimSpace(id) || seen[id] {
		return fmt.Errorf("invalid or duplicate id")
	}
	seen[id] = true
	return nil
}

// Score reads one complete batch. No partial report is returned on error.
func Score(in io.Reader) (Report, error) {
	var raw json.RawMessage
	d := json.NewDecoder(in)
	if err := d.Decode(&raw); err != nil {
		return Report{}, err
	}
	if err := d.Decode(new(json.RawMessage)); err != io.EOF {
		return Report{}, fmt.Errorf("trailing input")
	}
	var a, b []json.RawMessage
	if err := object(raw, map[string]any{"development": &a, "acceptance": &b}); err != nil {
		return Report{}, err
	}
	groups, err := development(a)
	if err != nil {
		return Report{}, err
	}
	quality, err := acceptance(b)
	if err != nil {
		return Report{}, err
	}
	return Report{groups, quality}, nil
}

func development(rows []json.RawMessage) ([]Group, error) {
	groups := map[[2]string]*Group{}
	ids := map[string]bool{}
	for i, raw := range rows {
		var id, w, k string
		var elapsed, queue *int64
		var verified bool
		var candidates int
		err := object(raw, map[string]any{
			"id": &id, "workload": &w, "difficulty": &k,
			"elapsed_ms": &elapsed, "queue_ms": &queue,
			"verified": &verified, "candidates": &candidates,
		})
		if err == nil {
			err = uniqueID(ids, id)
		}
		if err != nil {
			return nil, fmt.Errorf("development[%d]: %w", i, err)
		}
		if (w != "isolated" && w != "continuous") || (k != "Simple" && k != "Normal" && k != "Complex") {
			return nil, fmt.Errorf("development[%d]: invalid workload or difficulty", i)
		}
		if candidates < 0 || (verified && candidates == 0) ||
			(elapsed != nil && *elapsed < 0) ||
			(queue != nil && (*queue < 0 || (elapsed != nil && *queue > *elapsed))) {
			return nil, fmt.Errorf("development[%d]: inconsistent candidates or timing", i)
		}
		key := [2]string{w, k}
		g := groups[key]
		if g == nil {
			g = &Group{Workload: w, Difficulty: k}
			groups[key] = g
		}
		g.Total++
		if !verified {
			g.Unverified++
		}
		if elapsed == nil {
			g.MissingElapsed++
		}
		if verified && candidates == 1 {
			g.FirstCorrect++
		}
		if !verified || elapsed == nil {
			g.Unfinished++
			continue
		}
		g.times = append(g.times, *elapsed)
		if *elapsed < 300000 {
			g.Under300++
		}
		if queue != nil {
			g.Paired++
			g.queue += float64(*queue)
			g.service += float64(*elapsed - *queue)
		}
	}
	out := make([]Group, 0, len(groups))
	for _, w := range []string{"isolated", "continuous"} {
		for _, k := range []string{"Simple", "Normal", "Complex"} {
			g := groups[[2]string{w, k}]
			if g == nil {
				continue
			}
			sort.Slice(g.times, func(i, j int) bool { return g.times[i] < g.times[j] })
			// Missing or unverified rows occupy the last ranks, never a zero duration.
			percentile := func(p int) *int64 {
				rank := (g.Total*p + 99) / 100
				if rank > len(g.times) {
					return nil
				}
				return &g.times[rank-1]
			}
			g.P50, g.P90 = percentile(50), percentile(90)
			g.OnTimeRate = float64(g.Under300) / float64(g.Total)
			g.FirstRate = float64(g.FirstCorrect) / float64(g.Total)
			if g.Paired > 0 {
				q, s := g.queue/float64(g.Paired), g.service/float64(g.Paired)
				g.MeanQueue, g.MeanService = &q, &s
			}
			out = append(out, *g)
		}
	}
	return out, nil
}

func acceptance(rows []json.RawMessage) (Acceptance, error) {
	a := Acceptance{Total: len(rows), Matrix: map[string]*Row{"PASS": {}, "REJECT": {}, "INCONCLUSIVE": {}}}
	ids := map[string]bool{}
	for i, raw := range rows {
		var id, expected, actual string
		var reason bool
		err := object(raw, map[string]any{
			"id": &id, "expected": &expected,
			"actual": &actual, "reason_confirmed": &reason,
		})
		if err == nil {
			err = uniqueID(ids, id)
		}
		if err != nil {
			return Acceptance{}, fmt.Errorf("acceptance[%d]: %w", i, err)
		}
		row := a.Matrix[expected]
		if row == nil {
			return Acceptance{}, fmt.Errorf("acceptance[%d]: invalid expected", i)
		}
		row.Total++
		switch actual {
		case "PASS":
			row.Pass++
		case "REJECT":
			row.Reject++
			if expected == "REJECT" {
				if reason {
					a.Detected++
				} else {
					a.WrongReason++
				}
			}
		case "INCONCLUSIVE":
			row.Inconclusive++
		case "NO_VERDICT":
			row.NoVerdict++
		default:
			return Acceptance{}, fmt.Errorf("acceptance[%d]: invalid actual", i)
		}
	}
	rate := func(n, total int) *float64 {
		if total == 0 {
			return nil
		}
		v := float64(n) / float64(total)
		return &v
	}
	good := a.Matrix["PASS"]
	a.PassRate = rate(good.Pass, good.Total)
	a.FalseRejectRate = rate(good.Reject, good.Total)
	a.DetectionRate = rate(a.Detected, a.Matrix["REJECT"].Total)
	return a, nil
}
