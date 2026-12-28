// Command normalpilot measures isolated requirements on fresh empty queues.
// Independent grading runs against the receipt's exact commit after delivery.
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

const model = "gpt-6.2-astra"

type task struct{ handler, contractHash, tree string }

var tasks = map[string]task{
	"D05": {"search", "409e9690e5c59c4aad6f9100f944a9eba2c0487594530512dce7ea545160020a", "46acf68eddd4d73fd5a415087ddd30645f98d328"},
	"D08": {"transition", "ef179b2380207ae91f72d7c90c8e3e2cfbe0b98d77922201c05d45c372fa6c96", "4c5a85f2ac6dc437c30e3462b9baaa5a5f51a836"},
}

func main() {
	id := flag.String("run", "", "real subscription trial: D05, D08, D13-D22, or the M8 batch")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if flag.NArg() != 0 || *id == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := execute(ctx, *id); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, id string, t task, root, runtimeBinary string) error {
	var err error
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	lab, err := os.MkdirTemp(root, strings.ToLower(id)+".")
	if err != nil {
		return err
	}
	fmt.Println(lab)
	project := filepath.Join(lab, "project")
	if err = os.Mkdir(project, 0700); err != nil {
		return err
	}
	fixture := filepath.Join("fixtures", "normal", strings.ToLower(id))
	group, baseline := "normal", "M6 "+id+" baseline"
	if runtimeBinary != "" {
		fixture, group, baseline = filepath.Join("fixtures", "m8"), "m8", "M8 shared baseline"
	}
	entries, err := os.ReadDir(fixture)
	if err != nil {
		return err
	}
	for _, file := range entries {
		if !file.Type().IsRegular() {
			return errors.New("unexpected fixture entry")
		}
		data, e := os.ReadFile(filepath.Join(fixture, file.Name()))
		if e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join(project, file.Name()), data, 0600); e != nil {
			return e
		}
	}
	contract, err := os.ReadFile(filepath.Join("runtime", "examples", group, strings.ToLower(id)+".yaml"))
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(contract)) != t.contractHash {
		return errors.New("contract differs from registration")
	}
	yaml := filepath.Join(lab, "contract.yaml")
	if err = os.WriteFile(yaml, contract, 0600); err != nil {
		return err
	}
	git := func(args ...string) (string, error) {
		c := exec.CommandContext(ctx, "git", args...)
		c.Dir = project
		c.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Tandem Fixtures", "GIT_AUTHOR_EMAIL=fixtures@example.org", "GIT_COMMITTER_NAME=Tandem Fixtures", "GIT_COMMITTER_EMAIL=fixtures@example.org", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z"}
		b, e := c.Output()
		return strings.TrimSpace(string(b)), e
	}
	for _, args := range [][]string{{"init", "-q", "--object-format=sha1"}, {"add", "."}, {"commit", "-qm", baseline}} {
		if _, err = git(args...); err != nil {
			return err
		}
	}
	tree, err := git("rev-parse", "HEAD^{tree}")
	if err != nil || tree != t.tree {
		return errors.New("fixture differs from registration")
	}
	base, err := git("rev-parse", "HEAD")
	if err != nil {
		return err
	}
	bin := filepath.Join(lab, "tandem")
	if runtimeBinary != "" {
		if err = os.Link(runtimeBinary, bin); err != nil {
			return err
		}
	} else if err = buildRuntime(ctx, bin); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(lab, "observations.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer log.Close()

	record := func(phase string, started time.Time, data any) error {
		err := json.NewEncoder(log).Encode(map[string]any{"event": phase, "started_ms": started.UnixMilli(), "ended_ms": time.Now().UnixMilli(), "data": data})
		if err != nil {
			return err
		}
		return log.Sync()
	}
	cli := func(lctx context.Context, args ...string) error {
		cmd := exec.CommandContext(lctx, bin, append([]string{"--project", project}, args...)...)
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = 15 * time.Second
		cmd.Stderr = os.Stderr
		start := time.Now()
		out, e := cmd.Output()
		if e != nil || !json.Valid(out) {
			if er := record(args[0], start, map[string]bool{"command_failed": true}); er != nil {
				return er
			}
			return fmt.Errorf("tandem %s failed", args[0])
		}
		return record(args[0], start, json.RawMessage(out))
	}
	if err = record("registration", time.Now(), map[string]string{"id": id, "model": model, "base": base, "tree": tree, "contract_sha256": t.contractHash}); err != nil {
		return err
	}
	if err = cli(ctx, "init", "--model", model, "--allow", t.handler+".go", "--allow", t.handler+"_test.go"); err != nil {
		return err
	}
	if err = cli(ctx, "doctor"); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	if err = cli(bounded, "add", yaml); err != nil {
		return err
	}
	if err = cli(bounded, "queue"); err != nil {
		return err
	}
	workerErr := cli(bounded, "worker", "--once", "--keep-awake")
	for _, args := range [][]string{{"queue"}, {"timing", id}, {"verify"}} {
		if err = cli(ctx, args...); err != nil {
			return err
		}
	}
	return workerErr
}
