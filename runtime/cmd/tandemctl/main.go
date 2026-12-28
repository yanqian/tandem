// Command tandemctl is installed outside every development checkout.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"tandem.local/runtime/internal/core"
	"tandem.local/runtime/internal/gitstore"
)

var usage = errors.New("tandemctl --store DIR {bootstrap BINARY SHA256 | run PROJECT COMMAND [ARGS...] | promote PROJECT COMMIT | plans PROJECT | abandon-plan PROJECT PLAN_ID | retire PROJECT | rollback SHA256 | history | audit}")
var stationErr = errors.New("expected a fresh independent checkout, exact parent revision and explicit self-host policy")
var childErr = errors.New("selected runtime failed")

func main() {
	if err := execute(context.Background(), os.Args[1:]); err != nil {
		if err != childErr {
			_ = json.NewEncoder(os.Stderr).Encode(map[string]string{"error": err.Error()})
		}
		os.Exit(1)
	}
}

func execute(ctx context.Context, args []string) error {
	if len(args) < 3 || args[0] != "--store" {
		return usage
	}
	op, a := args[2], args[3:]
	if (op == "bootstrap" || op == "promote" || op == "abandon-plan") && len(a) != 2 || op == "run" && len(a) < 2 || (op == "rollback" || op == "retire" || op == "plans") && len(a) != 1 || (op == "audit" || op == "history") && len(a) != 0 {
		return usage
	}
	s, err := openStore(args[1], op == "bootstrap")
	if err != nil {
		return err
	}
	defer s.lock.Close()
	switch op {
	case "bootstrap":
		st, e := os.Lstat(a[0])
		if !real(a[0]) || e != nil || !st.Mode().IsRegular() || st.Mode()&0111 == 0 {
			return bad
		}
		body, e := os.ReadFile(a[0])
		if e != nil {
			return bad
		}
		err = s.freeze(body, entry{Action: op, Project: a[0], Version: a[1]})
	case "run":
		return s.run(ctx, a[0], a[1:])
	case "promote":
		err = s.promote(ctx, a[0], a[1])
	case "plans", "abandon-plan":
		if s.active == nil || s.active.Project != a[0] {
			return stationErr
		}
		id := ""
		if op == "abandon-plan" {
			id = a[1]
			if !digest.MatchString(id) {
				return stationErr
			}
		}
		drafts, e := core.StationPlans(ctx, a[0], s.active.Base, s.active.Policy, id)
		if e != nil {
			return stationErr
		}
		if json.NewEncoder(os.Stdout).Encode(drafts) != nil {
			return bad
		}
		return nil
	case "retire":
		if s.active == nil || a[0] != s.active.Project {
			return stationErr
		}
		v := entry{Action: op, Version: s.current, Project: a[0], Base: s.active.Base, Policy: s.active.Policy}
		err = core.WithStationDetach(ctx, v.Project, v.Base, v.Policy, func(proof string) error { v.Interrupted = proof; return s.record(v) })
	case "rollback":
		if s.active != nil {
			return busy
		}
		err = s.record(entry{Action: op, Version: a[0]})
	case "audit":
		err = s.audit(ctx)
	case "history":
	default:
		return usage
	}
	if err != nil {
		return err
	}
	type item struct{ Action, Version, Base, Revision, Receipt, Regression, Interrupted, Seal string }
	items := []item{}
	for _, v := range s.log {
		items = append(items, item{v.Action, v.Version, v.Base, v.Revision, v.Receipt, v.Regression, v.Interrupted, v.Seal})
	}
	if json.NewEncoder(os.Stdout).Encode(map[string]any{"current": s.current, "open": s.active != nil, "history": items}) != nil {
		return bad
	}
	return nil
}

func under(dir, path string) bool { return dir == path || strings.HasPrefix(path, dir+"/") }

func (s *store) command(ctx context.Context, version, project string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, s.binary(version), append([]string{"--project", project}, args...)...)
	// Keep the selector locked even if only the parent dies.
	cmd.ExtraFiles = []*os.File{s.lock}
	// A -trimpath build needs an explicit GOROOT for the workspace runner.
	cmd.Env = append(os.Environ(), "GOROOT="+runtime.GOROOT())
	return cmd
}

func (s *store) run(ctx context.Context, project string, args []string) error {
	p, state, err := core.Locations(project)
	if err != nil || p != project || !real(project) || under(project, s.dir) || under(s.dir, project) || under(project, s.log[0].Project) {
		return stationErr
	}
	for _, arg := range args {
		if arg == "--project" || strings.HasPrefix(arg, "--project=") {
			return stationErr
		}
	}
	repo := gitstore.Repo{Dir: project, Workspace: true}
	head, err := repo.Head(ctx)
	if err != nil {
		return stationErr
	}
	var v entry
	if args[0] == "init" {
		if s.active != nil {
			return busy
		}
		for _, old := range s.log {
			if old.Project == project {
				return stationErr
			}
		}
		if _, err = os.Lstat(state); !os.IsNotExist(err) {
			return stationErr
		}
		prev := s.versions[s.current].Revision
		if prev != "" && head != prev {
			return stationErr
		}
		if tip, e := repo.Tip(ctx); e != nil || tip != "" {
			return stationErr
		}
		if _, e := os.Lstat(filepath.Join(p, ".git", "objects", "info", "alternates")); !os.IsNotExist(e) {
			return stationErr
		}
		v = entry{Action: "init", Version: s.current, Project: project, Base: head}
	} else {
		if s.active == nil || s.active.Project != p || head != s.active.Base || policy(state, *s.active) != s.active.Policy {
			return stationErr
		}
	}
	operation, err := core.HoldStationOperation(p)
	if err != nil {
		return busy
	}
	defer operation.Close()
	cmd := s.command(ctx, s.current, p, args...)
	cmd.ExtraFiles = append(cmd.ExtraFiles, operation)
	cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
	if v.Action == "" {
		cmd.Stdout = os.Stdout
	}
	if cmd.Run() != nil {
		return childErr
	}
	if v.Action == "" {
		return nil
	}
	v.Policy = policy(state, v)
	if v.Policy == "" {
		return stationErr
	}
	if err = s.record(v); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]bool{"ok": true})
}
