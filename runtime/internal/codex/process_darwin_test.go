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
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 1 {
		t.Fatal("missing child pid")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		if time.Now().After(deadline) {
			t.Fatal("child survived timeout")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
