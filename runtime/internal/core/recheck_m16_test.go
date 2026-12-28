package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tandem.local/runtime/internal/gocheck"
)

// A separate run for the final worker's recovery guards. Reuse only the
// immutable inputs. No model, prior outcome or benchmark label is available.
type prohibitReview struct{}

func (prohibitReview) Check(context.Context) error { return errors.New("model check not expected") }
func (prohibitReview) Call(context.Context, []byte, []byte) ([]byte, []byte, error) {
	panic("unexpected model request during collection-only verification")
}

func TestM16CollectorRecheck(t *testing.T) {
	out := os.Getenv("TANDEM_M16_RECHECK_OUTPUT")
	if out == "" {
		t.Skip("requires a separate private collector recheck")
	}
	cases := m16Inputs(t, os.Getenv("TANDEM_M16_INPUT"))
	ctx := context.Background()
	must(t, os.Mkdir(out, 0700))
	must(t, privateDir(out))
	n := 0
	for _, in := range cases {
		if in.Available {
			continue
		}
		n++
		t.Run(in.ID, func(t *testing.T) {
			dir := filepath.Join(out, in.ID)
			must(t, os.Mkdir(dir, 0700))
			e, r, base := blindRun(t, ctx, filepath.Join(dir, "primary"), in.binding, in.contract)
			e.agent = prohibitReview{}
			fault := &missingCollector{checks: e.tests, fallback: gocheck.Runner{Project: filepath.Join(dir, "unmounted"), State: e.state}}
			e.tests = fault
			got := m16Assess(t, ctx, r, base, in)
			got.CollectorMissing = fault.log != ""
			blindWrite(t, filepath.Join(dir, "outcome.json"), got)
			if !got.CollectorMissing || got.Error != "" || got.Production != "INCONCLUSIVE" || got.CheckFailed ||
				got.Decision == nil || got.Decision.Finding != nil || got.Decision.Rationale != collectionIssue || got.Target != nil ||
				count(t, e, "SELECT count(*) FROM attempts") != 5 ||
				count(t, e, "SELECT count(*) FROM attempts WHERE step='private' AND outcome='failed'") != 2 ||
				count(t, e, "SELECT count(*) FROM results WHERE step IN ('preflight','full','collection')") != 3 ||
				count(t, e, "SELECT count(*) FROM receipts") != 0 || count(t, e, "SELECT count(*) FROM intents") != 0 {
				t.Fatal("unconfirmed collector outcome")
			}
			replay := run{e: e, s: r.s, prev: hash(encode(r.s)), readonly: true}
			e.tests = nil
			again := m16Assess(t, ctx, &replay, base, in)
			again.CollectorMissing = got.CollectorMissing
			if string(encode(again)) != string(encode(got)) {
				t.Fatal("collector decision or evidence changed on replay")
			}
		})
	}
	if n != 5 {
		t.Fatal("missing M14 collection cases")
	}
}
