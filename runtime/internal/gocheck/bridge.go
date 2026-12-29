package gocheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type invocation struct {
	Args  []string `json:"args"`
	Input string   `json:"input"`
}
type response struct {
	Exit   int    `json:"exit"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

func (w Workspace) invoke(ctx context.Context, bin string, in invocation) (response, error) {
	var result response
	if len(in.Args) > 64 {
		return result, errors.New("too many arguments")
	}
	dir, err := os.MkdirTemp("/private/tmp", "tandem-in-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(dir)
	input := filepath.Join(dir, "contract.yaml")
	if err = os.WriteFile(input, []byte(in.Input), 0600); err != nil {
		return result, err
	}
	for i, arg := range in.Args {
		if arg == "@input" {
			in.Args[i] = input
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd, err := w.sandbox(ctx, `(allow file-read* (literal (param "INPUT")))`, bin, in.Args...)
	if err != nil {
		return result, err
	}
	cmd.Args = append([]string{cmd.Args[0], "-D", "INPUT=" + input}, cmd.Args[1:]...)
	var out, stderr output
	cmd.Stdin = strings.NewReader(in.Input)
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() < 1 || ctx.Err() != nil) {
		return result, err
	}
	if out.overflow || stderr.overflow {
		return result, errors.New("CLI output limit")
	}
	return response{cmd.ProcessState.ExitCode(), out.data.String(), stderr.data.String()}, nil
}

// The probe may invoke only this exact binary through a private loopback
// endpoint. The program cannot connect to the probe or access its source.
func (w Workspace) runCLIProbe(ctx context.Context, bin, probe string, log *output) (string, error) {
	private, err := os.MkdirTemp("/private/tmp", "tandem-cli-probe-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(private)
	tests, err := stageProbe(private, probe)
	if err != nil {
		return "", err
	}
	if err = w.buildProbe(ctx, log, private); err != nil {
		return log.data.String(), err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	var calls, completed, steps atomic.Int32
	var mu sync.Mutex
	var evidence strings.Builder
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := http.Server{BaseContext: func(net.Listener) context.Context { return ctx }, ReadTimeout: 5 * time.Second, WriteTimeout: 6 * time.Second, Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/sequence" && r.Method == "POST" {
			var q sequence
			dec := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 128<<10))
			dec.DisallowUnknownFields()
			if dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF || !q.valid() || steps.Add(int32(len(q.Steps))) > 64 {
				http.Error(rw, "invalid sequence", 400)
				return
			}
			results, seal, err := q.run(r.Context(), w, bin)
			if err != nil {
				http.Error(rw, "sequence failed", 500)
				return
			}
			rw.Header().Set("Content-Type", "application/json")
			if json.NewEncoder(rw).Encode(results) == nil {
				mu.Lock()
				evidence.WriteString(seal)
				mu.Unlock()
				completed.Add(1)
			}
			return
		}
		n := steps.Add(1)
		var in invocation
		dec := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 128<<10))
		dec.DisallowUnknownFields()
		if n > 64 || r.Method != "POST" || r.URL.Path != "/" || dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(rw, "invalid invocation", 400)
			return
		}
		result, err := w.invoke(ctx, bin, in)
		if err != nil {
			http.Error(rw, "execution failed", 500)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		if json.NewEncoder(rw).Encode(result) == nil {
			completed.Add(1)
		}
	})}
	go server.Serve(ln)
	defer server.Close()
	args := []string{"-test.v=test2json", "-test.timeout=30s", "-test.paniconexit0", "-test.run", "^TestTandemProbe$"}
	network := fmt.Sprintf(`(allow network-outbound (remote ip "localhost:%d"))`, ln.Addr().(*net.TCPAddr).Port)
	test, err := w.sandbox(ctx, network, filepath.Join(private, "check.test"), args...)
	if err != nil {
		return "", err
	}
	test.Env = append(test.Env, "TANDEM_ORIGIN=http://"+ln.Addr().String())
	transcript, err := log.execute(ctx, test, args, tests)
	if calls.Load() == 0 || calls.Load() != completed.Load() {
		return transcript, errors.New("incomplete CLI observations")
	}
	mu.Lock()
	defer mu.Unlock()
	return evidence.String() + transcript, err
}
