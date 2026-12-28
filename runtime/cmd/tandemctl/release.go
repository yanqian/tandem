package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"gopkg.in/yaml.v3"
	"tandem.local/runtime/internal/core"
	"tandem.local/runtime/internal/gitstore"
)

var denied = errors.New("promotion requires a stationary workstation and verified release of the exact delivery")
var buildErr = errors.New("offline build of the verified runtime failed")

func policy(state string, v entry) string {
	path := filepath.Join(state, "config.yaml")
	if !private(path, 0600) || !real(state) || !private(state, os.ModeDir|0700) {
		return ""
	}
	b, err := os.ReadFile(path)
	var p struct {
		Project, CLI string
		Target       string `yaml:"check_target"`
		Head         string `yaml:"trusted_head"`
		Self         bool   `yaml:"self_host"`
	}
	if err != nil || yaml.Unmarshal(b, &p) != nil || !p.Self || p.Project != v.Project || p.CLI != cli || p.Target != "check" || p.Head != v.Base {
		return ""
	}
	return sum(b)
}

func (s *store) promote(ctx context.Context, project, commit string) error {
	if s.active == nil || s.active.Project != project || !revision.MatchString(commit) {
		return denied
	}
	return s.review(ctx, *s.active, entry{Revision: commit})
}

func (s *store) audit(ctx context.Context) error {
	for i, v := range s.log {
		if v.Action == "promote" {
			if err := s.review(ctx, s.log[i-1], v); err != nil {
				return err
			}
		}
	}
	return nil
}

// Both checks must succeed with the producer. The trusted controller
// then independently reconstructs the delivery under the workstation locks.
func (s *store) review(ctx context.Context, origin, target entry) error {
	project, commit := origin.Project, target.Revision
	p, state, err := core.Locations(project)
	if err != nil || p != project || policy(state, origin) != origin.Policy {
		return denied
	}
	repo := gitstore.Repo{Dir: p, Workspace: true}
	if tip, err := repo.Tip(ctx); err != nil || tip != commit {
		return denied
	}
	for _, args := range [][]string{{"verify"}, {"release-check", commit}} {
		if s.checkBinary(origin.Version) != nil {
			return bad
		}
		raw, err := s.command(ctx, origin.Version, p, args...).Output()
		if err != nil || string(raw) != "{\"ok\":true}\n" {
			return denied
		}
	}
	err = core.WithSelfHostEvidence(ctx, p, origin.Base, origin.Policy, s.binary(origin.Version), commit, func(files map[string]string, receipt, regression string) error {
		if !digest.MatchString(receipt) || !digest.MatchString(regression) {
			return denied
		}
		if target.Seal != "" && (target.Receipt != receipt || target.Regression != regression) {
			return denied
		}
		raw, err := s.build(ctx, files)
		if err != nil {
			return buildErr
		}
		if tip, e := repo.Tip(ctx); e != nil || tip != commit {
			return denied
		}
		if head, e := repo.Head(ctx); e != nil || head != origin.Base || s.checkBinary(origin.Version) != nil || policy(state, origin) != origin.Policy {
			return denied
		}
		v := entry{Action: "promote", Project: p, Base: origin.Base, Policy: origin.Policy, Revision: commit, Version: sum(raw), Receipt: receipt, Regression: regression}
		if target.Seal != "" {
			if target.Version != v.Version {
				return denied
			}
			return nil
		}
		return s.freeze(raw, v)
	})
	if err == buildErr {
		return err
	}
	if err != nil {
		return denied
	}
	return nil
}

// Build only Git's validated blob map. In particular never run a Makefile,
// candidate binary, test, or a caller-supplied compiler flag on this path.
func (s *store) build(ctx context.Context, files map[string]string) ([]byte, error) {
	work, err := os.MkdirTemp(s.dir, ".build-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	root := filepath.Join(work, "source")
	for name, content := range files {
		if !filepath.IsLocal(name) || filepath.Clean(name) != name {
			return nil, bad
		}
		path := filepath.Join(root, name)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		if err = os.WriteFile(path, []byte(content), 0600); err != nil {
			return nil, err
		}
	}
	cache := os.Getenv("GOMODCACHE")
	if cache == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		cache = filepath.Join(home, "go", "pkg", "mod")
	}
	goroot := runtime.GOROOT()
	if !filepath.IsAbs(goroot) || !filepath.IsAbs(cache) {
		return nil, bad
	}
	tool := filepath.Join(goroot, "bin", "go")
	bin := filepath.Join(work, "tandem")
	for _, args := range [][]string{{"mod", "verify"}, {"build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", bin, "./cmd/tandem"}} {
		cmd := exec.CommandContext(ctx, tool, args...)
		cmd.Dir = filepath.Join(root, "runtime")
		cmd.Env = []string{"PATH=" + filepath.Dir(tool) + ":/usr/bin:/bin", "HOME=" + work, "TMPDIR=" + work, "GOCACHE=" + filepath.Join(work, "cache"), "GOMODCACHE=" + cache, "GOWORK=off", "GOENV=off", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOTELEMETRY=off", "CGO_ENABLED=1"}
		if err = cmd.Run(); err != nil {
			return nil, err
		}
	}
	return os.ReadFile(bin)
}
