package gocheck

import (
	"errors"
	"strings"
	"testing"
)

func TestSequenceBoundaries(t *testing.T) {
	text := "one"
	first := sequenceStep{Args: []string{}, Input: &text}
	next := sequenceStep{Args: []string{}, From: 1}
	q := sequence{[]sequenceStep{first, next}}
	for _, bad := range [][]sequenceStep{{first}, {first, first}, {next, next}, {first, {Args: []string{}, From: 2}}, {first, {Args: []string{}, From: -1}}, {first, {Args: []string{}, Input: &text, From: 1}}, {first, {From: 1}}, {first, {Args: make([]string, 65), From: 1}}, append(q.Steps, make([]sequenceStep, 7)...)} {
		if _, err := (sequence{bad}).execute(func(invocation) (response, error) { t.Fatal("ran malformed sequence"); return response{}, nil }); err == nil {
			t.Fatal("invalid sequence")
		}
	}
	for _, out := range []string{strings.Repeat("b", 65537), "\xff"} {
		if v, e := q.execute(func(invocation) (response, error) { return response{Stdout: out}, nil }); e == nil || v != nil {
			t.Fatal("invalid output accepted")
		}
	}
	calls := 0
	if v, e := q.execute(func(in invocation) (response, error) {
		calls++
		if calls == 1 {
			return response{Exit: 3, Stdout: "keep\n", Stderr: "err"}, nil
		}
		if in.Input != "keep\n" {
			t.Fatal("wrong stream")
		}
		return response{}, errors.New("interrupted")
	}); e == nil || v != nil || calls != 2 {
		t.Fatal("partial success")
	}
}
