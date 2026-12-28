// Command queuepilot runs only the frozen three-arrival benchmark on a
// fresh private copy. Independent correctness scoring stays outside the repo.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const base = "62975fd2adce27c0dfcf610b5e9d2f7d208ba499"
const limit = 20 * time.Minute

var contracts = []string{
	"9129625793656073e8940e72c51b3561cc6c98f205e8b720e905a6da4aac7088",
	"11df1e2897c8d0a0d6d85eb4c082163fe094150b599c8823bd2fe31c51c9ba59",
	"7e99976849df538bb943a29b6f4e3a21bdcab2a4aef0916e976852bc3efc4349",
}

func main() {
	live := flag.Bool("run", false, "run three tasks in a fresh project using the existing Codex subscription")
	flag.Parse()
	if !*live || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	root := filepath.Join(home, ".local/share/tandem/m5")
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	lab, err := os.MkdirTemp(root, "queue.")
	if err != nil {
		return err
	}
	fmt.Println(lab)
	project := filepath.Join(lab, "project")
	if err = os.Mkdir(project, 0700); err != nil {
		return err
	}
	for _, name := range []string{"go.mod", "health_test.go", "main.go", "username.go", "ranking.go", "quantity.go"} {
		data, err := os.ReadFile(filepath.Join("fixtures/queue", name))
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(project, name), data, 0600); err != nil {
			return err
		}
	}
	for i, expected := range contracts {
		name := fmt.Sprintf("d0%d.yaml", i+1)
		data, err := os.ReadFile(filepath.Join("runtime/examples/queue", name))
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != expected {
			return errors.New("public contract changed")
		}
		if err = os.WriteFile(filepath.Join(lab, name), data, 0600); err != nil {
			return err
		}
	}
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = project
		cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z", "GIT_AUTHOR_NAME=Tandem Fixtures", "GIT_COMMITTER_NAME=Tandem Fixtures", "GIT_AUTHOR_EMAIL=fixtures@example.org", "GIT_COMMITTER_EMAIL=fixtures@example.org"}
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	for _, args := range [][]string{{"init", "-q", "--object-format=sha1"}, {"add", "."}, {"commit", "-qm", "Continuous queue baseline"}} {
		if _, err = git(args...); err != nil {
			return fmt.Errorf("baseline: %w", err)
		}
	}
	if head, err := git("rev-parse", "HEAD"); err != nil || head != base {
		return errors.New("incorrect baseline")
	}
	bin := filepath.Join(lab, "tandem")
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/tandem")
	build.Dir = "runtime"
	build.Stderr = os.Stderr
	if err = build.Run(); err != nil {
		return err
	}
	cli := func(args ...string) *exec.Cmd {
		return exec.Command(bin, append([]string{"--project", project}, args...)...)
	}
	invoke := func(args ...string) ([]byte, error) {
		cmd := cli(args...)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("tandem %s: %w", args[0], err)
		}
		if !json.Valid(out) {
			return nil, errors.New("invalid CLI output")
		}
		return out, nil
	}
	initArgs := []string{"init", "--model", "gpt-6.2-astra"}
	for _, stem := range []string{"username", "ranking", "quantity"} {
		initArgs = append(initArgs, "--allow", stem+".go", "--allow", stem+"_test.go")
	}
	if _, err = invoke(initArgs...); err != nil {
		return err
	}
	if _, err = invoke("doctor"); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(lab, "observations.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	writer := json.NewEncoder(log)
	record := func(event string, data json.RawMessage) error {
		if err := writer.Encode(struct {
			Event string          `json:"event"`
			At    int64           `json:"at_ms"`
			Data  json.RawMessage `json:"data"`
		}{event, time.Now().UnixMilli(), data}); err != nil {
			return err
		}
		return log.Sync()
	}
	worker := cli("worker", "--keep-awake")
	worker.Stderr = os.Stderr
	if err = worker.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- worker.Wait(); close(done) }()
	stop := func() error {
		_ = worker.Process.Signal(os.Interrupt)
		select {
		case err := <-done:
			// The CLI returns exit 1 on context cancellation.
			var exit *exec.ExitError
			if err == nil || errors.As(err, &exit) && exit.ExitCode() == 1 {
				return nil
			}
			return err
		case <-time.After(15 * time.Second):
			_ = worker.Process.Kill()
			<-done
			return errors.New("worker did not stop cleanly")
		}
	}
	defer func() {
		if stop != nil {
			_ = stop()
		}
	}()
	start := time.Now()
	var last string
	next := 0
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		select {
		case <-done:
			return errors.New("worker stopped early")
		default:
		}
		elapsed := time.Since(start)
		if elapsed >= limit || time.Now().UnixMilli()-start.UnixMilli() >= limit.Milliseconds() {
			return errors.New("trial cutoff reached")
		}
		if next < len(contracts) && elapsed >= time.Duration(next)*time.Minute {
			name := fmt.Sprintf("d0%d.yaml", next+1)
			if _, err = invoke("add", filepath.Join(lab, name)); err != nil {
				return err
			}
			next++
			fmt.Printf("added D0%d\n", next)
		}
		out, err := invoke("queue")
		if err != nil {
			return err
		}
		var q struct {
			Active                            *string
			Total, Delivered, Blocked, Queued int
			Ready                             []string
			Jobs                              []struct{ Early bool }
		}
		if json.Unmarshal(out, &q) != nil || q.Total != next {
			return errors.New("unexpected queue snapshot")
		}
		key := fmt.Sprintf("%d/%d/%d/%d/%v", q.Total, q.Delivered, q.Blocked, q.Queued, q.Ready)
		if q.Active != nil {
			key += " " + *q.Active
		}
		for _, j := range q.Jobs {
			if j.Early {
				key += " early"
			}
		}
		if last != key {
			if err = record("queue", out); err != nil {
				return err
			}
			last = key
		}
		if next == len(contracts) && q.Delivered+q.Blocked == next {
			break
		}
		delay := 500 * time.Millisecond
		if next < len(contracts) {
			delay = min(delay, time.Until(start.Add(time.Duration(next)*time.Minute)))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	err = stop()
	stop = nil
	if err != nil {
		return err
	}
	for i := range contracts {
		out, err := invoke("timing", fmt.Sprintf("D0%d", i+1))
		if err != nil {
			return err
		}
		if err = record("timing", out); err != nil {
			return err
		}
	}
	out, err := invoke("verify")
	if err != nil {
		return err
	}
	return record("verify", out)
}
