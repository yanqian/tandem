//go:build cgo

package awake

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Check the actual owner and type. The global status can be on because of
// another process even before the worker starts.
func requireAssertion(t *testing.T, pid int, want bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	owner := fmt.Sprintf("pid %d(", pid)
	for {
		out, err := exec.CommandContext(ctx, "/usr/bin/pmset", "-g", "assertions").Output()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), owner) &&
				strings.Contains(line, "Tandem worker processing a requirement") {
				if !strings.Contains(line, " PreventUserIdleSystemSleep ") {
					t.Fatalf("unexpected assertion type: %s", line)
				}
				found = true
			}
		}
		if found == want {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("pid %d idle assertion present = %t, want %t", pid, found, want)
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func TestRelease(t *testing.T) {
	requireAssertion(t, os.Getpid(), false)
	release, err := Acquire()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	requireAssertion(t, os.Getpid(), true)
	for i := 0; i < 2; i++ {
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}
	requireAssertion(t, os.Getpid(), false)
}

func TestProcessExit(t *testing.T) {
	if os.Getenv("TANDEM_TEST_AWAKE_CHILD") == "1" {
		release, err := Acquire()
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		// EOF also ends the helper if the parent unexpectedly exits.
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGKILL} {
		t.Run(sig.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProcessExit$")
			cmd.Env = append(os.Environ(), "TANDEM_TEST_AWAKE_CHILD=1")
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			pipe, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer pipe.Close()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			}()
			requireAssertion(t, cmd.Process.Pid, true)
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil || ctx.Err() != nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != sig {
				t.Fatalf("expected exit on %s, got %v (context %v)", sig, err, ctx.Err())
			}
			requireAssertion(t, cmd.Process.Pid, false)
		})
	}
}
