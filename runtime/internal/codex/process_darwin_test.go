package codex

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestIsolatedEnvironment(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "do-not-inherit")
	t.Setenv("CODEX_HOME", "do-not-inherit")
	t.Setenv("TANDEM_PRIVATE", "do-not-inherit")
	s := session{work: t.TempDir()}
	out, _, err := s.execute(context.Background(), nil, "/usr/bin/env")
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "HOME="+s.work+"\nCODEX_HOME="+s.work+"\nTMPDIR="+s.work+"\nPATH=/usr/bin:/bin\n" {
		t.Fatal("unexpected environment")
	}
}

func TestTimeoutKillsProcessGroup(t *testing.T) {
	s := session{work: t.TempDir()}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	out, _, err := s.execute(ctx, nil, "/bin/sh", "-c", "/bin/sleep 8 & echo $!; wait")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected timeout, got %v", err)
	}
	assertChildExited(t, out)
}

func assertChildExited(t *testing.T, out []byte) {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 1 {
		t.Fatal("missing child pid")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		if time.Now().After(deadline) {
			t.Fatal("child survived process group cancellation")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestBadEventStopsProcessGroup(t *testing.T) {
	const first = `{"type":"thread.started","thread_id":"test"}`
	const second = `{"type":"turn.started"}`
	// Sanitized shape from the M4 failed review. Do not match the message.
	const bad = `{"type":"error","message":"Reconnecting"}`
	const script = `/bin/sleep 8 &
echo $! >&2
printf '%s\n%s\n%s' "$1" "$2" "$3"
/bin/sleep 0.05
printf '%s\n' "$4"
wait`
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	s := session{work: t.TempDir(), jsonl: true}
	start := time.Now()
	out, stderr, err := s.execute(ctx, nil, "/bin/sh", "-c", script, "sh", first, second, bad[:7], bad[7:])
	elapsed := time.Since(start)
	if !errors.Is(err, errEvents) || ctx.Err() != nil || elapsed >= 2*time.Second || string(out) != first+"\n"+second+"\n"+bad+"\n" {
		t.Fatalf("bad event after %s: %v (parent %v), output %q", elapsed, err, ctx.Err(), out)
	}
	t.Logf("rejected stream after %s including a 50 ms split write, child would sleep 8s", elapsed)
	assertChildExited(t, stderr)
}

func TestStreamNeverAuthorizesEarlySuccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s := session{work: t.TempDir(), jsonl: true}
	out, _, err := s.execute(ctx, []byte(transcript), "/bin/sh", "-c", "/bin/cat; exit 7")
	if err == nil || errors.Is(err, errEvents) || string(out) != transcript {
		t.Fatalf("lost process failure: %v", err)
	}
	out, _, err = s.execute(ctx, []byte(transcript+"{"), "/bin/cat")
	if err != nil || !errors.Is(bind(out, []byte(result)), errEvents) {
		t.Fatal("unvalidated trailing partial line")
	}
	parent, stop := context.WithCancel(ctx)
	stop()
	if _, _, err = s.execute(parent, nil, "/bin/echo", "bad"); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost parent cancellation: %v", err)
	}
	s.jsonl = false
	if out, _, err = s.execute(ctx, nil, "/bin/echo", "plain"); err != nil || string(out) != "plain\n" {
		t.Fatal("plain command treated as JSONL")
	}
}
