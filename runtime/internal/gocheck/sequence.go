package gocheck

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Each index is local to this request. Only bytes cross sandbox boundaries.
type sequenceStep struct {
	Args  []string `json:"args"`
	Input *string  `json:"input,omitempty"`
	From  int      `json:"from,omitempty"`
}

type sequence struct {
	Steps []sequenceStep `json:"steps"`
}

func (q sequence) valid() bool {
	if len(q.Steps) < 2 || len(q.Steps) > 8 {
		return false
	}
	linked := false
	for i, s := range q.Steps {
		if s.Args == nil || len(s.Args) > 64 || s.From < 0 || s.From > i || s.From != 0 && s.Input != nil {
			return false
		}
		linked = linked || s.From != 0
	}
	return linked
}

func (q sequence) execute(call func(invocation) (response, error)) ([]response, error) {
	if !q.valid() {
		return nil, errors.New("invalid CLI sequence")
	}
	results := make([]response, 0, len(q.Steps))
	size := 0
	for _, s := range q.Steps {
		var input string
		if s.From > 0 {
			input = results[s.From-1].Stdout
		} else if s.Input != nil {
			input = *s.Input
		}
		v, err := call(invocation{Args: append([]string(nil), s.Args...), Input: input})
		if err != nil {
			return nil, err
		}
		size += len(v.Stdout) + len(v.Stderr)
		if size > 128<<10 || !utf8.ValidString(v.Stdout) || !utf8.ValidString(v.Stderr) {
			return nil, errors.New("invalid CLI sequence output")
		}
		results = append(results, v)
	}
	return results, nil
}

const sequencePrefix = "Tandem CLI sequence "

// The trusted bridge prepends the digest before any compiler or test output.
// Private inputs and responses stay inside the acceptance boundary.
func (q sequence) run(ctx context.Context, w Workspace, bin string) ([]response, string, error) {
	results, err := q.execute(func(v invocation) (response, error) { return w.invoke(ctx, bin, v) })
	if err != nil {
		return nil, "", err
	}
	raw, err := json.Marshal([]any{q, results})
	if err != nil {
		return nil, "", err
	}
	return results, fmt.Sprintf("%s%d %x\n", sequencePrefix, len(results), sha256.Sum256(raw)), nil
}

func HasSequence(log string) bool {
	line, _, ok := strings.Cut(log, "\n")
	if !ok || !strings.HasPrefix(line, sequencePrefix) {
		return false
	}
	rest := line[len(sequencePrefix):]
	return len(rest) == 66 && rest[0] >= '2' && rest[0] <= '8' && rest[1] == ' ' && strings.Trim(rest[2:], "0123456789abcdef") == ""
}
