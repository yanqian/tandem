package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Only public commitments, never a scoring case or an expected result.
//
//go:embed m8.json
var registration []byte

type batch struct {
	Model string `json:"model"`
	Tree  string `json:"tree"`
	Tasks []struct {
		ID       string `json:"id"`
		Contract string `json:"contract_sha256"`
	} `json:"tasks"`
}

func buildRuntime(ctx context.Context, bin string) error {
	build := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", bin, "./cmd/tandem")
	build.Dir = "runtime"
	build.Stderr = os.Stderr
	return build.Run()
}

// Exercise the same toolchain and import policy as the worker before a
// timing sample starts. Run the binary directly so go test cannot mask a
// missing host GOROOT by exporting its own toolchain path.
func preflight(ctx context.Context) error {
	if runtime.GOOS != "darwin" {
		return errors.New("M8 requires macOS sandbox execution")
	}
	dir, err := os.MkdirTemp("", "tandem-m8-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "check.test")
	compile := exec.CommandContext(ctx, "go", "test", "-c", "-buildvcs=false", "-o", path, "./internal/gocheck")
	compile.Dir = "runtime"
	compile.Stderr = os.Stderr
	if err = compile.Run(); err != nil {
		return err
	}
	run := exec.CommandContext(ctx, path, "-test.run", "^Test(Real|HTTP)$", "-test.count=1")
	run.Stdout, run.Stderr = os.Stderr, os.Stderr
	return run.Run()
}

// Check every frozen public contract before incurring any model work.
func roster(src []byte, selection string) (batch, error) {
	var b batch
	if err := json.Unmarshal(src, &b); err != nil {
		return b, err
	}
	if b.Model != model || len(b.Tasks) != 10 || len(b.Tree) != 40 {
		return b, errors.New("invalid M8 registration")
	}
	found := selection == "M8"
	for i, job := range b.Tasks {
		if job.ID != fmt.Sprintf("D%d", 13+i) {
			return b, errors.New("incomplete or reordered M8 roster")
		}
		if job.ID == selection {
			found = true
		}
		body, err := os.ReadFile(filepath.Join("runtime", "examples", "m8", fmt.Sprintf("d%d.yaml", 13+i)))
		if err != nil {
			return b, err
		}
		if fmt.Sprintf("%x", sha256.Sum256(body)) != job.Contract {
			return b, fmt.Errorf("contract differs from registration: %s", job.ID)
		}
	}
	if !found {
		return b, fmt.Errorf("unknown trial %q", selection)
	}
	return b, nil
}

func execute(ctx context.Context, selection string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	root := filepath.Join(home, ".local", "share", "tandem")
	if t, ok := tasks[selection]; ok {
		return run(ctx, selection, t, filepath.Join(root, "m7"), "")
	}
	b, err := roster(registration, selection)
	if err != nil {
		return err
	}
	if err := preflight(ctx); err != nil {
		return fmt.Errorf("M8 execution preflight: %w", err)
	}
	root = filepath.Join(root, "m8")
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(root, "batch-")
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "M8", dir)
	if err := os.WriteFile(filepath.Join(dir, "registration.json"), registration, 0600); err != nil {
		return err
	}
	bin := filepath.Join(dir, "tandem")
	if err := buildRuntime(ctx, bin); err != nil {
		return err
	}
	var failures []error
	for _, job := range b.Tasks {
		if selection != "M8" && selection != job.ID {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := run(ctx, job.ID, task{"preview", job.Contract, b.Tree}, dir, bin)
		if err != nil {
			// A blocked worker is an observation. Do not retry or drop a member.
			failures = append(failures, fmt.Errorf("%s: %w", job.ID, err))
			fmt.Fprintln(os.Stderr, job.ID, err)
		}
	}
	return errors.Join(failures...)
}
