// Package codex runs isolated, single-turn ChatGPT subscription requests.
package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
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

var errEvents = errors.New("unexpected Codex events or unbound final answer")

// Both the live prefix check and the final binding use this grammar. A
// warning can occur anywhere but never counts as a turn or a final answer.
type eventSequence struct {
	next  int
	final string
}

var expectedEvents = [...]string{"thread.started", "turn.started", "item.completed", "turn.completed"}

func (s *eventSequence) accept(line []byte) bool {
	var e map[string]any
	if object(line) != nil || json.Unmarshal(line, &e) != nil {
		return false
	}
	item, _ := e["item"].(map[string]any)
	if e["type"] == "item.completed" && item["type"] == "error" && item["severity"] == "warning" {
		return true
	}
	if s.next >= len(expectedEvents) || e["type"] != expectedEvents[s.next] {
		return false
	}
	switch s.next {
	case 0:
		if id, _ := e["thread_id"].(string); id == "" {
			return false
		}
	case 2:
		if item["type"] != "agent_message" || item["phase"] != "final_answer" {
			return false
		}
		s.final, _ = item["text"].(string)
		answer := bytes.TrimSpace([]byte(s.final))
		if len(answer) > maxAnswer || object(answer) != nil {
			return false
		}
	}
	s.next++
	return true
}

// Stop a doomed exec as soon as a complete JSONL line makes success
// impossible. Keep the bytes already read as private attempt evidence.
// A partial line may span arbitrarily many pipe reads up to the same cap.
type eventWriter struct {
	*limited
	sequence eventSequence
	start    int
	rejected bool
}

func (w *eventWriter) Write(p []byte) (int, error) {
	offset := w.buf.Len()
	n, err := w.limited.Write(p)
	if err != nil || w.rejected {
		return n, err
	}
	for i, c := range p {
		if c != '\n' {
			continue
		}
		end := offset + i
		if !w.sequence.accept(w.buf.Bytes()[w.start:end]) {
			w.rejected = true
			w.cancel()
			break
		}
		w.start = end + 1
	}
	return n, nil
}

// A valid prefix never grants approval. Recheck the complete stream,
// including a possible unterminated last line, against the separate file.
func bind(events, answer []byte) error {
	if len(answer) > maxAnswer || len(events) > maxEvents || object(answer) != nil {
		return errInvalid
	}
	var seq eventSequence
	for len(events) > 0 {
		var line []byte
		line, events, _ = bytes.Cut(events, []byte("\n"))
		if !seq.accept(line) {
			return errEvents
		}
	}
	if seq.next != len(expectedEvents) || !bytes.Equal(bytes.TrimSpace([]byte(seq.final)), bytes.TrimSpace(answer)) {
		return errEvents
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

// A scheduling hint only. Both recognized and unknown errors are rejected
// by the same stream validator. Never classify embedded assistant prose.
func RateLimited(events []byte) bool {
	for len(events) > 0 {
		var line []byte
		line, events, _ = bytes.Cut(events, []byte("\n"))
		var event map[string]any
		if object(line) != nil || json.Unmarshal(line, &event) != nil {
			return false
		}
		if event["type"] == "error" {
			msg, _ := event["message"].(string)
			return strings.HasPrefix(msg, "Reconnecting... ") && strings.HasSuffix(msg, "(exceeded retry limit, last status: 429 Too Many Requests)")
		}
	}
	return false
}

// BoundThread verifies the original CLI event sequence and final file before
// using its structured thread ID to distinguish independent planning roles.
func BoundThread(events, answer []byte) (string, error) {
	if err := bind(events, answer); err != nil {
		return "", err
	}
	for _, line := range bytes.Split(events, []byte("\n")) {
		var event struct {
			Type string `json:"type"`
			ID   string `json:"thread_id"`
		}
		if json.Unmarshal(line, &event) == nil && event.Type == "thread.started" && event.ID != "" {
			return event.ID, nil
		}
	}
	return "", errEvents
}
