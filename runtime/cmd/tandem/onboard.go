package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"tandem.local/runtime/internal/core"
	"tandem.local/runtime/internal/gitstore"
	"tandem.local/runtime/internal/gocheck"
)

type onboarding struct {
	Head         string   `json:"head"`
	Modules      []string `json:"modules"`
	Commands     []string `json:"commands"`
	Mode         string   `json:"mode,omitempty"`
	Entry        string   `json:"entry,omitempty"`
	Model        string   `json:"model"`
	Allow        []string `json:"allow,omitempty"`
	Local        bool     `json:"local_edits"`
	Confirmation string   `json:"confirmation,omitempty"`
	Registered   bool     `json:"registered"`
	Next         string   `json:"next"`
}

// Discover syntactic entry points without running project binaries, Make or Go.
func discover(files map[string]string) ([]string, []string) {
	var mods, commands []string
	for name, src := range files {
		if filepath.Base(name) == "go.mod" {
			mods = append(mods, name)
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, e := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if e != nil || f.Name.Name != "main" {
			continue
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "main" && fn.Type.Params.NumFields() == 0 && fn.Type.Results.NumFields() == 0 && fn.Body != nil {
				commands = append(commands, filepath.Dir(name))
			}
		}
	}
	slices.Sort(mods)
	slices.Sort(commands)
	return mods, slices.Compact(commands)
}

func (o options) onboard(ctx context.Context, project, state string) (any, error) {
	o.model = o.onboardModel
	if _, e := os.Lstat(state); !os.IsNotExist(e) {
		return nil, diagnostic("private project state exists or is inaccessible, inspect it before onboarding")
	}
	if o.httpMode && o.entry != "" {
		return nil, invalidArguments
	}
	repo := gitstore.Repo{Dir: project, Workspace: true}
	head, e := repo.Head(ctx)
	if e != nil {
		return nil, diagnostic("need a clean supported Git checkout with a root go.mod, check untracked files and unsupported paths")
	}
	files, e := repo.Files(ctx, head)
	if e != nil {
		return nil, diagnostic("cannot read project snapshot")
	}
	r := onboarding{Head: head, Entry: o.entry, Model: o.model, Local: o.localEdits, Allow: slices.Clone(o.allow)}
	r.Modules, r.Commands = discover(files)
	if len(r.Commands) == 0 {
		return nil, diagnostic("no Go main entry found, add a runnable command first")
	}
	if o.entry == "" && !o.httpMode {
		if o.confirm != "" || len(o.allow) > 0 {
			return nil, invalidArguments
		}
		r.Next = "choose --cli DIR or --http, then specify --allow for production and a new test"
		return r, nil
	}
	if o.entry != "" {
		r.Mode = "cli"
		if !slices.Contains(r.Commands, o.entry) {
			return nil, diagnostic("choose a discovered CLI entry")
		}
	} else {
		r.Mode = "http"
		repo.Workspace = false
		if flat, err := repo.Head(ctx); err != nil || flat != head || !slices.Contains(r.Commands, ".") || gocheck.ValidateFlat(project, files) != nil {
			return nil, diagnostic("HTTP requires a compatible flat Go main module with tests and the loopback startup protocol")
		}
	}
	slices.Sort(r.Allow)
	for _, name := range r.Allow {
		for existing := range files {
			if strings.EqualFold(name, existing) && (existing != name || strings.HasSuffix(name, "_test.go")) {
				return nil, diagnostic("choose a fresh test path and avoid case collisions")
			}
		}
	}
	if core.ValidateEnrollment(project, head, o.model, o.entry, r.Allow, files) != nil {
		return nil, diagnostic("invalid scope or model, include exact production and fresh test paths")
	}
	raw, err := json.Marshal([]any{project, r})
	if err != nil {
		return nil, invalidArguments
	}
	r.Confirmation = fmt.Sprintf("%x", sha256.Sum256(raw))
	r.Next = "review the scope and repeat with --confirm DIGEST"
	if o.confirm == "" {
		return r, nil
	}
	if r.Confirmation != o.confirm {
		return nil, diagnostic("onboarding preview changed, review a fresh preview")
	}
	o.expectedHead = head
	o.allow = r.Allow
	o.project = project
	if _, err = o.execute(ctx, "init", nil); err != nil {
		return nil, err
	}
	r.Registered = true
	r.Next = "run doctor before planning or adding work"
	return r, nil
}
