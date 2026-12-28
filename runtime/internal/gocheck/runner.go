// Package gocheck checks frozen flat Go modules on macOS. The host Go toolchain,
// project baseline and private state are trusted. Test binaries never run as part
// of go test or inherit the host environment.
package gocheck

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// ErrTestFailure identifies a complete, unsuccessful suite. It is evidence
// for independent review, not proof that the implementation is at fault.
var ErrTestFailure = errors.New("completed tests reported failure")

type Runner struct{ Project, State string }

// Keep the executable readable for dyld. No project, private staging directory,
// compiler cache or test source is mounted into the running test.
const profile = `(version 1)
(allow default)
(deny file-write* process-fork process-exec network*)
(deny file-read* (subpath "/Users") (subpath "/Volumes") (subpath "/private")
 (subpath "/opt") (subpath "/usr/local") (subpath (param "PROJECT"))
 (subpath (param "STATE")) (subpath (param "HOME")))
(allow file-read* process-exec (literal (param "EXE")))
`
const listenOnly = `(allow network-bind network-inbound (local ip "localhost:*"))`
const loopback = listenOnly + `(allow network-outbound (remote ip "localhost:*"))`

func (r Runner) sandbox(ctx context.Context, network, exe string, args ...string) (*exec.Cmd, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("macOS sandbox-exec required")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	options := []string{"-D", "EXE=" + exe}
	for name, root := range map[string]string{"PROJECT": r.Project, "STATE": r.State, "HOME": home} {
		if !filepath.IsAbs(root) {
			return nil, fmt.Errorf("absolute path required for %s", name)
		}
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			return nil, err
		}
		options = append(options, "-D", name+"="+resolved)
	}
	options = append(options, "-p", profile+network, exe)
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", append(options, args...)...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "GOMAXPROCS=2"}
	return cmd, nil
}

// Check uses a positive control and requires the OS to reject reads of known
// readable files, plus a write in an otherwise writable directory.
func (r Runner) Check(ctx context.Context) error {
	if fixtureEndpoint != "" {
		_, err := relayFixture(ctx, fixtureRequest{Op: "check"})
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp(r.State, ".canary-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "private")
	if err := os.WriteFile(file, []byte("private"), 0600); err != nil {
		return err
	}
	mod := filepath.Join(r.Project, "go.mod")
	if _, err := os.ReadFile(mod); err != nil {
		return err
	}
	for _, p := range []struct {
		exe, path string
		deny      bool
	}{
		{"/bin/cat", "/dev/null", false}, {"/bin/cat", mod, true}, {"/bin/cat", file, true}, {"/usr/bin/touch", file + ".new", true},
	} {
		cmd, err := r.sandbox(ctx, loopback, p.exe, p.path)
		if err != nil {
			return err
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err = cmd.Run()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !p.deny && err == nil {
			continue
		}
		var exit *exec.ExitError
		if p.deny && errors.As(err, &exit) && exit.ExitCode() == 1 && strings.Contains(stderr.String(), p.path+": Operation not permitted") {
			continue
		}
		return fmt.Errorf("sandbox control failed for %s %s: %v %s", p.exe, p.path, err, &stderr)
	}
	return nil
}

const maxLog = 512 << 10

type output struct {
	data     bytes.Buffer
	overflow bool
}

func (o *output) Write(p []byte) (int, error) {
	n := len(p)
	if left := maxLog - o.data.Len(); n > left {
		p = p[:left]
		o.overflow = true
	}
	o.data.Write(p)
	return n, nil
}

func (o *output) run(ctx context.Context, cmd *exec.Cmd) error {
	cmd.Stdout, cmd.Stderr = o, o
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if o.overflow {
		return errors.New("output exceeded 512 KiB")
	}
	return err
}

func (r Runner) compile(ctx context.Context, log *output, work string, argv ...string) error {
	fmt.Fprintf(log, "$ go %s\n", strings.Join(argv, " "))
	cmd := exec.CommandContext(ctx, "go", argv...)
	cmd.Dir = work
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "HOME=" + work, "TMPDIR=/private/tmp",
		"GOENV=off", "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off",
		"CGO_ENABLED=0", "GOTELEMETRY=off", "GOMAXPROCS=4",
		"GOCACHE=" + filepath.Join(r.State, "go-build"),
	}
	if err := log.run(ctx, cmd); err != nil {
		return fmt.Errorf("go %s: %w", argv[0], err)
	}
	return nil
}

// Run runs the entire suite when probe is empty. A probe has its own binary
// and cannot cause previously checked candidate tests to run again.
func (r Runner) Run(ctx context.Context, files map[string]string, probe string) (string, error) {
	if probe != "" {
		return r.RunHTTP(ctx, files, probe)
	}
	if fixtureEndpoint != "" {
		return relayFixture(ctx, fixtureRequest{Op: "run", Files: files})
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	work, err := os.MkdirTemp("/private/tmp", "tandem-go-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	tests, err := r.stage(work, files)
	if err != nil {
		return "", err
	}
	exe := filepath.Join(work, "check.test")
	args := []string{"-test.v=test2json", "-test.timeout=15s", "-test.paniconexit0"}

	test, err := r.sandbox(ctx, loopback, exe, args...)
	if err != nil {
		return "", err
	}
	var log output
	if err := r.compile(ctx, &log, work, "vet", "."); err != nil {
		return log.data.String(), err
	}
	if err := r.compile(ctx, &log, work, "build", "-o", "product", "."); err != nil {
		return log.data.String(), err
	}
	if err := r.compile(ctx, &log, work, "test", "-c", "-vet=off", "-o", "check.test", "."); err != nil {
		return log.data.String(), err
	}
	return log.execute(ctx, test, args, tests)
}

func (log *output) execute(ctx context.Context, test *exec.Cmd, args []string, tests map[string]bool) (string, error) {
	fmt.Fprintf(log, "$ sandbox check.test %s\n", strings.Join(args, " "))
	start := log.data.Len()
	err := log.run(ctx, test)
	transcript := log.data.String()
	if err == nil {
		err = verify(transcript[start:], tests)
	} else if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 &&
		completeFailure(transcript[start:], tests) {
		err = ErrTestFailure
	}
	return strings.ReplaceAll(transcript, "\x16", ""), err
}
