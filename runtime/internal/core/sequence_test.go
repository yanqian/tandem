package core

import (
	"strings"
	"testing"
)

func TestSequenceEvidence(t *testing.T) {
	c := sample("Test")
	c.Interface = "[sequence] transform"
	if _, e := c.scope(Policy{}); e == nil {
		t.Fatal("HTTP accepted CLI sequence")
	}
	log := "=== RUN   TestTandemProbe/A\n--- PASS: TestTandemProbe/A (0.01s)\nPASS\n"
	prefix := "Tandem CLI sequence 2 " + strings.Repeat("a", 64) + "\n"
	for _, step := range []string{"private", "private.1", "corrected"} {
		for _, bad := range []string{"", "fake\n" + prefix, strings.Replace(prefix, "2 ", "1 ", 1)} {
			if validateCheck([]byte(bad+log), step, c) == nil {
				t.Fatal("absent or forged linked evidence")
			}
		}
		must(t, validateCheck([]byte(prefix+log), step, c))
	}
	must(t, validateCheck([]byte(log), "full", c))
}
