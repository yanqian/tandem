// Package codex runs isolated, single-turn ChatGPT subscription requests.
package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

type Client struct{ Project, State, Model string }

const (
	maxRequest = 2 << 20
	maxSchema  = 256 << 10
	maxAnswer  = 2 << 20
	maxEvents  = 8 << 20
)

var errInvalid = errors.New("invalid Codex JSON object")

// Reject duplicate fields, including escaped equivalents, at every level.
// encoding/json by itself accepts duplicates and repairs invalid UTF-8.
func object(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' || !utf8.Valid(b) || !json.Valid(b) {
		return errInvalid
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return value(d, 0)
}

func value(d *json.Decoder, depth int) error {
	if depth > 64 {
		return errInvalid
	}
	tok, err := d.Token()
	if err != nil {
		return errInvalid
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		if delim == '{' {
			k, err := d.Token()
			key, ok := k.(string)
			if err != nil || !ok || seen[key] {
				return errInvalid
			}
			seen[key] = true
		}
		if err := value(d, depth+1); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

// The caller validates the decoded role-specific fields and evidence.
// Keep warning records in the returned stream, but never accept tool calls,
// retries, commentary or a final message from another turn.
func bind(events, answer []byte) error {
	if len(answer) > maxAnswer || len(events) > maxEvents || object(answer) != nil {
		return errInvalid
	}
	bad := errors.New("unexpected Codex events or unbound final answer")
	expected := [...]string{"thread.started", "turn.started", "item.completed", "turn.completed"}
	i := 0
	for len(events) > 0 {
		var line []byte
		line, events, _ = bytes.Cut(events, []byte("\n"))
		var e map[string]any
		if object(line) != nil || json.Unmarshal(line, &e) != nil {
			return bad
		}
		item, _ := e["item"].(map[string]any)
		if e["type"] == "item.completed" && item["type"] == "error" && item["severity"] == "warning" {
			continue
		}
		if i >= len(expected) || e["type"] != expected[i] {
			return bad
		}
		if i == 0 {
			id, _ := e["thread_id"].(string)
			if id == "" {
				return bad
			}
		}
		if i == 2 {
			msg, _ := item["text"].(string)
			if item["type"] != "agent_message" || item["phase"] != "final_answer" ||
				!bytes.Equal(bytes.TrimSpace([]byte(msg)), bytes.TrimSpace(answer)) {
				return bad
			}
		}
		i++
	}
	if i != len(expected) {
		return bad
	}
	return nil
}

// Check verifies isolation and login without spending a model turn.
func (c Client) Check(ctx context.Context) error {
	_, _, err := c.run(ctx, nil, nil)
	return err
}

// Call returns a final JSON object and the original private JSONL transcript.
// Errors never include model text, credentials or stderr. Retain the transcript
// as private evidence even if a response fails validation.
func (c Client) Call(ctx context.Context, request, schema []byte) (answer, events []byte, err error) {
	if len(request) == 0 || len(request) > maxRequest || !utf8.Valid(request) || len(schema) > maxSchema || object(schema) != nil {
		return nil, nil, errInvalid
	}
	return c.run(ctx, request, schema)
}

type limited struct {
	buf      bytes.Buffer
	left     int
	overflow bool
	cancel   context.CancelFunc
}

func (b *limited) Write(p []byte) (int, error) {
	if len(p) > b.left {
		b.overflow = true
		b.cancel()
		return 0, io.ErrShortWrite
	}
	b.left -= len(p)
	return b.buf.Write(p)
}
