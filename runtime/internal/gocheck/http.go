package gocheck

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	probeCompileArgs = "test -c -vet=off -o check.test ."
	// ProbeCompileCommand is the entire transcript of a clean preflight.
	ProbeCompileCommand = "$ go " + probeCompileArgs + "\n"
)

// ErrProbeCompile marks a failed go test -c invocation. Callers must still
// check the diagnostics before treating the error as a correctable import.
var ErrProbeCompile = errors.New("probe compilation failed")

// stageProbe is the only source of the private module for preflight and
// execution. Neither the project nor its implementation is part of it.
func stageProbe(private, probe string) (map[string]bool, error) {
	tests := map[string]bool{}
	if len(probe) > 128<<10 {
		return nil, errors.New("oversized probe")
	}
	if err := inspect(probeFile, probe, tests); err != nil {
		return nil, err
	}
	if !tests[probeName] {
		return nil, errors.New("expected exactly TestTandemProbe")
	}
	for name, data := range map[string]string{"go.mod": "module tandem.local/probe\n\ngo 1.23\n", probeFile: probe} {
		if err := os.WriteFile(filepath.Join(private, name), []byte(data), 0600); err != nil {
			return nil, err
		}
	}
	return tests, nil
}

func (r Runner) buildProbe(ctx context.Context, log *output, private string) error {
	return r.compile(ctx, log, private, strings.Fields(probeCompileArgs)...)
}

// CompileProbe validates and compiles a standalone private suite. No service
// or probe executable is started, and the binary is discarded with the module.
func (r Runner) CompileProbe(ctx context.Context, probe string) (string, error) {
	if fixtureEndpoint != "" {
		return relayFixture(ctx, fixtureRequest{Op: "compile", Probe: probe})
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	private, err := os.MkdirTemp("/private/tmp", "tandem-go-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(private)
	if _, err := stageProbe(private, probe); err != nil {
		return "", err
	}
	var log output
	err = r.buildProbe(ctx, &log, private)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		err = fmt.Errorf("%w: %w", ErrProbeCompile, err)
	}
	return log.data.String(), err
}

// Tag the one failure that proves the HTTP collector never reached a
// candidate. Preserve os.IsNotExist for callers inspecting the original
// filesystem error. Missing files inside a present root are not eligible.
const missingRootOp = "open HTTP collector input"

func CollectorUnavailable(err error) bool {
	p, ok := err.(*os.PathError)
	return ok && p.Op == missingRootOp && p.Err == syscall.ENOENT
}

// CheckCollectorRoot performs only an existence check. A retry may use
// this operation without touching a candidate in an unverified checkout.
func CheckCollectorRoot(project string) error {
	if !filepath.IsAbs(project) {
		return errors.New("absolute HTTP collector input required")
	}
	info, err := os.Lstat(project)
	if os.IsNotExist(err) {
		return &os.PathError{Op: missingRootOp, Path: project, Err: syscall.ENOENT}
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("HTTP collector input must be a directory")
	}
	return nil
}

// RunHTTP never links private code with the candidate. Only the selected
// service port is reachable from the private test process.
func (r Runner) RunHTTP(ctx context.Context, files map[string]string, probe string) (string, error) {
	if probe == "" {
		return r.Run(ctx, files, "")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	tmp := "/private/tmp"
	if fixtureEndpoint != "" {
		// Preserve local staging, including the original filesystem errors
		// for absent or moved collector roots, in the test's own scratch.
		tmp = os.TempDir()
	}
	private, err := os.MkdirTemp(tmp, "tandem-go-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(private)
	tests, err := stageProbe(private, probe)
	if err != nil {
		return "", err
	}
	service, err := os.MkdirTemp(tmp, "tandem-go-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(service)
	if _, err := r.stage(service, files); err != nil {
		if p, ok := err.(*os.PathError); ok && p.Op == "stat" && p.Path == filepath.Join(r.Project, "go.mod") &&
			p.Err == syscall.ENOENT && ctx.Err() == nil {
			if rootErr := CheckCollectorRoot(r.Project); CollectorUnavailable(rootErr) {
				return "", rootErr
			}
		}
		return "", err
	}
	if fixtureEndpoint != "" {
		return relayFixture(ctx, fixtureRequest{Op: "run", Files: files, Probe: probe})
	}
	var log output
	if err := r.compile(ctx, &log, service, "build", "-o", "service", "."); err != nil {
		return log.data.String(), err
	}
	if err := r.buildProbe(ctx, &log, private); err != nil {
		return log.data.String(), err
	}
	server, err := r.sandbox(ctx, listenOnly, filepath.Join(service, "service"))
	if err != nil {
		return log.data.String(), err
	}
	stdout, err := server.StdoutPipe()
	if err != nil {
		return log.data.String(), err
	}
	if err := server.Start(); err != nil {
		return log.data.String(), err
	}
	defer func() { server.Process.Kill(); server.Wait() }()
	line := make(chan string, 1)
	go func() {
		rd := bufio.NewReaderSize(stdout, 128)
		s, err := rd.ReadSlice('\n')
		if err != nil {
			line <- ""
			return
		}
		line <- strings.TrimSuffix(string(s), "\n")
		io.Copy(io.Discard, rd)
	}()
	var origin string
	select {
	case <-ctx.Done():
		return log.data.String(), ctx.Err()
	case <-time.After(4 * time.Second):
		return log.data.String(), errors.New("service startup timeout")
	case origin = <-line:
	}
	port, ok := strings.CutPrefix(origin, "http://127.0.0.1:")
	n, err := strconv.Atoi(port)
	if !ok || err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return log.data.String(), errors.New("expected http://127.0.0.1:<port> from service")
	}
	// A candidate must not redirect the probe to another local application.
	owner := func() error {
		check := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-a", "-p", strconv.Itoa(server.Process.Pid), "-iTCP:"+port, "-sTCP:LISTEN", "-Fn")
		check.Env = []string{"PATH=/usr/bin:/bin"}
		out, err := check.Output()
		if err != nil || !strings.Contains(string(out), "\nn127.0.0.1:"+port+"\n") {
			return errors.New("service does not own advertised listener")
		}
		return nil
	}
	if err := owner(); err != nil {
		return log.data.String(), err
	}
	args := []string{"-test.v=test2json", "-test.timeout=15s", "-test.paniconexit0", "-test.run", "^TestTandemProbe$"}
	network := fmt.Sprintf(`(allow network-outbound (remote ip "localhost:%d"))`, n)
	test, err := r.sandbox(ctx, network, filepath.Join(private, "check.test"), args...)
	if err != nil {
		return log.data.String(), err
	}
	test.Env = append(test.Env, "TANDEM_ORIGIN="+origin)
	transcript, err := log.execute(ctx, test, args, tests)
	if err == nil || errors.Is(err, ErrTestFailure) {
		// A disappearing service invalidates negative observations too.
		if ownershipErr := owner(); ownershipErr != nil {
			return transcript, ownershipErr
		}
	}
	return transcript, err
}
