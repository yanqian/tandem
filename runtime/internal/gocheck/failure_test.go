package gocheck

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestCompleteFailure(t *testing.T) {
	// Recorded shape of check.test -test.v=test2json (Go 1.26.1, darwin/arm64).
	const start = "\x16=== RUN   TestA\n"
	const sub = "\x16=== RUN   TestA/child\n    check_test.go:3: broken\n"
	const fail = "\x16--- FAIL: TestA/child (0.00s)\n\x16=== NAME  TestA\n"
	const root = "\x16--- FAIL: TestA (0.00s)\n\x16=== NAME  \n"
	const other = "\x16=== RUN   TestB\n\x16--- PASS: TestB (0.00s)\n\x16=== NAME  \n"
	const end = "\x16FAIL\n"
	const all = start + sub + fail + root + other + end
	const parallel = "\x16=== PAUSE TestA/child\n\x16=== NAME  TestA\n\x16=== CONT  TestA/child\n"
	required := map[string]bool{"TestA": true, "TestA/child": true, "TestB": true}
	for _, transcript := range []string{all, start + sub + parallel + fail + root + other + end} {
		if !completeFailure(transcript, required) {
			t.Errorf("missed failure %q", transcript)
		}
	}
	for reason, bad := range map[string]string{
		"missing top level":    start + sub + fail + root + end,
		"missing criterion":    start + root + other + end,
		"unfinished subtest":   start + sub + root + other + end,
		"unexpected child":     sub + start + fail + root + other + end,
		"duplicate run":        start + all,
		"duplicate result":     start + sub + fail + fail + root + other + end,
		"numbered duplicate":   start + sub + fail + strings.ReplaceAll(sub+fail, "child", "child#01") + root + other + end,
		"test skipped":         strings.Replace(all, "--- PASS:", "--- SKIP:", 1),
		"subtest skipped":      strings.Replace(all, "--- FAIL:", "--- SKIP:", 1),
		"parent passed":        strings.Replace(all, "--- FAIL: TestA ", "--- PASS: TestA ", 1),
		"no failures":          strings.ReplaceAll(all, "--- FAIL:", "--- PASS:"),
		"printed failure":      strings.Replace(all, "\x16--- FAIL", "--- FAIL", 1),
		"extra printed pass":   start + "--- PASS: TestA (0.00s)\n" + sub + fail + root + other + end,
		"paused":               start + sub + "\x16=== PAUSE TestA/child\n" + fail + root + other + end,
		"missing duration":     strings.Replace(all, " (0.00s)", "", 1),
		"wrong exit marker":    strings.TrimSuffix(all, end) + "\x16PASS\n",
		"truncated":            strings.TrimSuffix(all, end),
		"extra output":         all + "panic: disrupted\n",
		"multiple conclusions": all + end,
		"unknown event":        start + "\x16???\n" + sub + fail + root + other + end,
	} {
		if completeFailure(bad, required) {
			t.Error(reason)
		}
	}
}

// Exercise the exit-status gate independently of framing. A child which emits
// what looks like an ordinary complete failure can still be disrupted.
func TestFailureExit(t *testing.T) {
	if code := os.Getenv("TANDEM_TEST_FAILURE_EXIT"); code != "" {
		if code == "overflow" {
			os.Stdout.WriteString(strings.Repeat("x", maxLog+1))
			code = "1"
		}
		os.Stdout.WriteString("\x16=== RUN   TestOne\n\x16--- FAIL: TestOne (0.00s)\n\x16=== NAME  \n\x16FAIL\n")
		n, _ := strconv.Atoi(code)
		os.Exit(n)
	}
	for _, code := range []string{"0", "1", "2", "overflow", "cancelled"} {
		t.Run(code, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFailureExit$")
			child.Env = append(os.Environ(), "TANDEM_TEST_FAILURE_EXIT="+code)
			if code == "cancelled" {
				cancel()
			}
			var o output
			_, err := o.execute(ctx, child, nil, map[string]bool{"TestOne": true})
			if err == nil || errors.Is(err, ErrTestFailure) != (code == "1") {
				t.Fatalf("unexpected classification: %v", err)
			}
		})
	}
}
