package codex

import (
	"bytes"
	"context"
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
