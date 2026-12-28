package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

// Sanitized Codex CLI JSONL. The final text binds to the separate last-message
// file, including object member order. A warning is not a second message.
const transcript = `{"type":"thread.started","thread_id":"test"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"error","severity":"warning","message":"warning"}}
{"type":"item.completed","item":{"id":"item_1","type":"agent_message","phase":"final_answer","text":"{\"status\":\"ok\"}"}}
{"type":"turn.completed"}
`
const result = `{"status":"ok"}`

func TestFinalOnly(t *testing.T) {
	lines := strings.Split(transcript, "\n")
	for _, events := range []string{transcript, strings.Replace(transcript, lines[2]+"\n", "", 1), strings.TrimSuffix(transcript, "\n")} {
		if err := bind([]byte(events), []byte(result+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	replace := func(from, to string) string { return strings.Replace(transcript, from, to, 1) }
	for name, events := range map[string]string{
		"blank record":       replace(lines[2], ""),
		"preamble":           "noise\n" + transcript,
		"repeated turn":      transcript + transcript,
		"missing completion": strings.Join(lines[:4], "\n"),
		"missing thread":     strings.Join(lines[1:], "\n"),
		"missing id":         replace("thread_id", "id"),
		"duplicate type":     replace(`"type":"error"`, `"type":"command_execution","type":"error"`),
		"tool":               replace(`"type":"error"`, `"type":"command_execution"`),
		"error":              replace("warning", "error"),
		"commentary":         replace("final_answer", "commentary"),
		"extra message":      replace(lines[2], lines[3]),
		"empty item":         replace(lines[3], `{"type":"item.completed"}`),
		"duplicate nested":   replace(`"phase":`, `"ph\u0061se":0,"phase":`),
		"retry":              transcript + `{"type":"error"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if bind([]byte(events), []byte(result)) == nil {
				t.Fatalf("accepted %s", name)
			}
		})
	}
	if bind([]byte(transcript), []byte(`{"status":"other"}`)) == nil {
		t.Fatal("accepted mismatched answer")
	}
}

func TestObject(t *testing.T) {
	if err := object([]byte(`{"x":[{"a":1},{"a":2}]}`)); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{nil, []byte("[]"), []byte("{}{}"), []byte(`{"x":[{"a":0,"\u0061":1}]}`), []byte("{\"x\":\"\xff\"}")} {
		if object(b) == nil {
			t.Fatal("accepted invalid JSON object")
		}
	}
}

func TestLimits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &limited{left: 3, cancel: cancel}
	if _, err := io.Copy(w, bytes.NewReader([]byte("abc"))); err != nil || w.overflow || ctx.Err() != nil {
		t.Fatal("limit too low")
	}
	if _, err := w.Write([]byte("def")); !errors.Is(err, io.ErrShortWrite) || ctx.Err() == nil || !w.overflow || w.buf.String() != "abc" {
		t.Fatal("missing output limit or cancellation")
	}
	for _, input := range []struct{ request, schema []byte }{
		{nil, []byte("{}")}, {make([]byte, maxRequest+1), []byte("{}")}, {[]byte("x"), make([]byte, maxSchema+1)}, {[]byte("x"), []byte("[]")},
	} {
		if _, _, err := (Client{}).Call(context.Background(), input.request, input.schema); !errors.Is(err, errInvalid) {
			t.Fatal("expected rejection before CLI startup")
		}
	}
}

func TestStreamAcceptsSplitRecords(t *testing.T) {
	// Large Unicode warning, including writes in the middle of a rune.
	line := strings.Replace(transcript, `"message":"warning"`, `"message":"`+strings.Repeat("警", 24000)+`"`, 1)
	for _, chunk := range []int{1, 11, 4096, len(line)} {
		w := &eventWriter{limited: &limited{left: len(line), cancel: func() { t.Fatal("valid prefix rejected") }}}
		src := []byte(line)
		for len(src) > 0 {
			n := min(chunk, len(src))
			if count, err := w.Write(src[:n]); count != n || err != nil {
				t.Fatalf("chunk %d: %d %v", chunk, count, err)
			}
			src = src[n:]
		}
		if w.start != len(line) || w.buf.String() != line || w.sequence.next != 4 || bind(w.buf.Bytes(), []byte(result)) != nil {
			t.Fatal("stream changed or skipped records")
		}
	}
}

func TestStreamRejectsOnlyCompleteBadLines(t *testing.T) {
	for _, data := range []string{
		"{", "", `{"type":"error","message":"Reconnecting"}`,
		`{"type":"item.completed","item":{"type":"command_execution"}}`,
		`{"type":"thread.started","thread_id":"again"}`,
		`{"type":"turn.started","type":"turn.started"}`,
	} {
		ctx, cancel := context.WithCancel(context.Background())
		prefix := strings.Split(transcript, "\n")[0] + "\n" + data
		w := &eventWriter{limited: &limited{left: len(prefix) + 1, cancel: cancel}}
		_, _ = w.Write([]byte(prefix))
		if ctx.Err() != nil || w.rejected {
			t.Fatal("premature cancellation")
		}
		_, _ = w.Write([]byte("\n"))
		if ctx.Err() == nil || !w.rejected || w.buf.String() != prefix+"\n" || !errors.Is(bind(w.buf.Bytes(), []byte(result)), errEvents) {
			t.Fatalf("bad record %q was not retained and rejected", data)
		}
		cancel()
	}
}

func TestEventStreamRespectsByteLimit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &eventWriter{limited: &limited{left: 3, cancel: cancel}}
	_, _ = w.Write([]byte("abc"))
	if _, err := w.Write([]byte("\n")); !errors.Is(err, io.ErrShortWrite) || !w.overflow || w.rejected || ctx.Err() == nil || w.buf.String() != "abc" {
		t.Fatal("event parsing took precedence over the byte limit")
	}
}

func TestFragmentedFinalObject(t *testing.T) {
	for _, tc := range []struct {
		text  string
		valid bool
	}{
		{" \t" + result + "\n", true},
		{" [] ", false},
		{"{}{}", false},
		{"{\"a\":{\"x\":1,\"\\u0078\":2}}", false},
		{"{\"a\":\"" + strings.Repeat("x", maxAnswer) + "\"}", false},
	} {
		raw, err := json.Marshal(tc.text)
		if err != nil {
			t.Fatal(err)
		}
		body := strings.Replace(transcript, "\"{\\\"status\\\":\\\"ok\\\"}\"", string(raw), 1)
		line, _, found := strings.Cut(body, "\n{\"type\":\"turn.completed\"}")
		if !found || body == transcript {
			t.Fatal("bad fixture")
		}
		ctx, cancel := context.WithCancel(context.Background())
		w := &eventWriter{limited: &limited{left: maxEvents, cancel: cancel}}
		cut := len(line) - 5
		_, _ = w.Write([]byte(line[:cut]))
		_, _ = w.Write([]byte(line[cut:]))
		if ctx.Err() != nil {
			t.Fatal("cancelled before newline")
		}
		_, _ = w.Write([]byte("\n"))
		if (ctx.Err() == nil) != tc.valid || w.rejected == tc.valid || (bind([]byte(body), []byte(result)) == nil) != tc.valid {
			t.Fatalf("unexpected final object decision for %d bytes", len(tc.text))
		}
		cancel()
	}
}
