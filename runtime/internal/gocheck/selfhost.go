package gocheck

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Only immutable test binaries whose entire dependency graph excludes the
// editable packages may use host integration facilities. Query the exact Go
// toolchain, modules, race build tags and test variants used by check. Compile
// and vet still run for every package. Unknown test directories are isolated.
const (
	hostEntry  = "runtime/cmd/tandem"
	hostCore   = "runtime/internal/core"
	moduleName = "tandem.local/runtime/"
)

func (w Workspace) editable(name string) bool {
	if w.SelfHost && (w.Entry != hostEntry || w.Target != "check") {
		return false
	}
	return w.Target == "" || filepath.Dir(name) == w.Entry || w.SelfHost && filepath.Dir(name) == hostCore
}

func isolationMap(root, listing string, trusted, isolated map[string]bool) error {
	for _, line := range strings.Split(listing, "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "|")
		if len(fields) != 3 {
			return errors.New("malformed test dependency inventory")
		}
		dir, pkg := fields[0], fields[1]
		rel, err := filepath.Rel(root, dir)
		if err != nil || !filepath.IsLocal(rel) || strings.ContainsAny(dir, "\r\n") {
			return errors.New("unexpected test package directory")
		}
		if strings.HasSuffix(pkg, ".test") {
			trusted[dir] = true
		}
		if rel == hostCore || rel == hostEntry {
			isolated[dir] = true
		}
		for _, dep := range strings.Fields(fields[2]) {
			if dep == moduleName+"internal/core" || dep == moduleName+"cmd/tandem" {
				isolated[dir] = true
			}
		}
	}
	return nil
}

func prepareIsolation(ctx context.Context, tool, root, work string, modules, env []string) ([]string, error) {
	trusted, isolated := map[string]bool{}, map[string]bool{}
	for _, dir := range modules {
		cmd := exec.CommandContext(ctx, tool, "list", "-race", "-deps", "-test", "-f", `{{if .Module}}{{if .Module.Main}}{{.Dir}}|{{.ImportPath}}|{{join .Deps " "}}{{end}}{{end}}`, "./...")
		cmd.Dir = filepath.Join(root, dir)
		cmd.Env = env
		var listing output
		cmd.Stdout = &listing
		if err := cmd.Run(); err != nil || listing.overflow {
			return nil, errors.New("cannot establish test dependency graph")
		}
		if err := isolationMap(root, listing.data.String(), trusted, isolated); err != nil {
			return nil, err
		}
	}
	if !trusted[filepath.Join(root, hostCore)] || !trusted[filepath.Join(root, hostEntry)] {
		return nil, errors.New("self-host test packages missing")
	}
	var safe, required []string
	for d := range trusted {
		if isolated[d] {
			required = append(required, d)
		} else {
			safe = append(safe, d)
		}
	}
	slices.Sort(safe)
	slices.Sort(required)
	return required, os.WriteFile(filepath.Join(work, "trusted"), []byte(strings.Join(safe, "\n")+"\n"), 0600)
}
