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
	"time"
)

// RunHTTP never links private code with the candidate. Only the selected
// service port is reachable from the private test process.
func (r Runner) RunHTTP(ctx context.Context, files map[string]string, probe string) (string, error) {
	if probe == "" {
		return r.Run(ctx, files, "")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	tests := map[string]bool{}
	if len(probe) > 128<<10 {
		return "", errors.New("oversized probe")
	}
	if err := inspect(probeFile, probe, tests); err != nil {
		return "", err
	}
	if !tests[probeName] {
		return "", errors.New("expected exactly TestTandemProbe")
	}
	service, err := os.MkdirTemp("/private/tmp", "tandem-go-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(service)
	if _, err := r.stage(service, files); err != nil {
		return "", err
	}
	private, err := os.MkdirTemp("/private/tmp", "tandem-go-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(private)
	for name, data := range map[string]string{"go.mod": "module tandem.local/probe\n\ngo 1.23\n", probeFile: probe} {
		if err := os.WriteFile(filepath.Join(private, name), []byte(data), 0600); err != nil {
			return "", err
		}
	}
	var log output
	if err := r.compile(ctx, &log, service, "build", "-o", "service", "."); err != nil {
		return log.data.String(), err
	}
	if err := r.compile(ctx, &log, private, "test", "-c", "-vet=off", "-o", "check.test", "."); err != nil {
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
