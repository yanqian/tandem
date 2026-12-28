package gocheck

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var resultLine = regexp.MustCompile(`^--- (PASS|FAIL): (\S+) \([0-9]+\.[0-9]{2}s\)$`)

// A nonzero exit alone says nothing about what went wrong. Only recognize a
// complete Go test2json failure, before stripping the framing bytes. Unsupported
// records, skipped tests and incomplete subtests leave the process error intact.
func completeFailure(output string, required map[string]bool) bool {
	body, ok := strings.CutSuffix(output, "\x16FAIL\n")
	if !ok || !strings.HasPrefix(body, "\x16=== RUN   ") || !utf8.ValidString(body) {
		return false
	}
	const (
		running = iota + 1
		paused
		passed
		failed
	)
	state := map[string]int{}
	hasFailure := false
	for _, record := range strings.Split(body[1:], "\x16") {
		line, text, ok := strings.Cut(record, "\n")
		// Unframed lookalikes would be indistinguishable after display.
		if !ok || strings.Contains(text, "=== RUN   ") || strings.Contains(text, "--- FAIL:") ||
			strings.Contains(text, "--- PASS:") || strings.Contains(text, "--- SKIP:") {
			return false
		}
		switch {
		case strings.HasPrefix(line, "=== RUN   "):
			name := strings.TrimPrefix(line, "=== RUN   ")
			root, _, child := strings.Cut(name, "/")
			if !required[root] || state[name] != 0 || child && state[root] != running {
				return false
			}
			if m := numberedTest.FindStringSubmatch(name); m != nil && required[m[1]] {
				return false
			}
			state[name] = running
		case strings.HasPrefix(line, "=== NAME  "):
			if name := strings.TrimPrefix(line, "=== NAME  "); name != "" && state[name] != running {
				return false
			}
		case strings.HasPrefix(line, "=== PAUSE "):
			name := strings.TrimPrefix(line, "=== PAUSE ")
			if state[name] != running {
				return false
			}
			state[name] = paused
		case strings.HasPrefix(line, "=== CONT  "):
			name := strings.TrimPrefix(line, "=== CONT  ")
			if state[name] != paused {
				return false
			}
			state[name] = running
		default:
			parts := resultLine.FindStringSubmatch(line)
			if parts == nil || state[parts[2]] != running {
				return false
			}
			name := parts[2]
			root, _, _ := strings.Cut(name, "/")
			if state[root] != running {
				return false
			}
			if parts[1] == "FAIL" {
				state[name] = failed
				hasFailure = true
			} else {
				state[name] = passed
			}
		}
	}
	for name := range required {
		if state[name] == 0 {
			return false
		}
	}
	for name, outcome := range state {
		root, _, _ := strings.Cut(name, "/")
		if outcome != passed && outcome != failed || outcome == failed && state[root] != failed {
			return false
		}
	}
	return hasFailure
}
