package gocheck

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"tandem.local/runtime/internal/gitstore"
)

// Workspace is an opt-in Go CLI verifier. The enrollment baseline includes
// trusted tool inputs and immutable module files. Only Go source can change.
type Workspace struct {
	Runner
	SelfHost            bool
	Entry, Target, Base string
	Allow               []string
}

func (w Workspace) baseline(ctx context.Context) (map[string]string, error) {
	return (gitstore.Repo{Dir: w.Project, Workspace: true}).Files(ctx, w.Base)
}
func (w Workspace) Check(ctx context.Context) error {
	if err := w.Runner.Check(ctx); err != nil {
		return err
	}
	_, err := w.baseline(ctx)
	return err
}

func (w Workspace) stageCLI(ctx context.Context, root string, files map[string]string) ([]string, []string, error) {
	base, err := w.baseline(ctx)
	if err != nil {
		return nil, nil, err
	}
	invalid := errors.New("untrusted CLI project delta")
	for name := range base {
		if _, ok := files[name]; !ok {
			return nil, nil, invalid
		}
	}
	var modules, tests []string
	for name, data := range files {
		if !filepath.IsLocal(name) || filepath.Clean(name) != name {
			return nil, nil, invalid
		}
		dir := filepath.Dir(name)
		if filepath.Base(name) == "go.mod" {
			modules = append(modules, dir)
		}
		old, exists := base[name]
		if !exists || old != data {
			if !slices.Contains(w.Allow, name) || !goName.MatchString(filepath.Base(name)) || !w.editable(name) {
				return nil, nil, invalid
			}
			f, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ParseComments)
			if err != nil || dir == w.Entry && f.Name.Name != "main" {
				return nil, nil, invalid
			}
			for _, imp := range f.Imports {
				if strings.Trim(imp.Path.Value, "\"\x60") == "C" {
					return nil, nil, invalid
				}
			}
			for _, g := range f.Comments {
				for _, c := range g.List {
					if strings.HasPrefix(c.Text, "//go:") || strings.Contains(c.Text, "+build") {
						return nil, nil, invalid
					}
				}
			}
			if strings.HasSuffix(name, "_test.go") {
				if exists {
					return nil, nil, invalid
				}
				before := len(tests)
				for _, decl := range f.Decls {
					if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
						if fn.Name.Name == "TestMain" {
							return nil, nil, invalid
						}
						tests = append(tests, fn.Name.Name)
					}
				}
				if len(tests) == before {
					return nil, nil, invalid
				}
			}
		}
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			return nil, nil, err
		}
		if !exists || old != data {
			included, err := build.Default.MatchFile(filepath.Dir(path), filepath.Base(name))
			if err != nil || !included {
				return nil, nil, invalid
			}
		}
	}
	if len(tests) == 0 || len(modules) == 0 {
		return nil, nil, invalid
	}
	slices.Sort(modules)
	slices.Sort(tests)
	return modules, tests, nil
}

// The exec wrapper is outside the staged tree. No candidate or probe ever
// runs with the worker's login, state, build cache, or home mounted.
// A trusted baseline Make target can exercise host integration tests (which
// may themselves require sandbox-exec) only for immutable packages. In that
// mode the only exception to the CLI-only rule is a self-host enrollment.
// Every test linked to core or the entry package must then run isolated.
const testWrapper = `#!/bin/sh
set -eu
dir=$(pwd -P)
prepend=""
relay=""
extra=""
goroot="/dev/null"
stdsrc="/dev/null"
toolparents=""
exe=$1
if [ -f "$WORK/trusted" ]; then
  if /usr/bin/grep -Fxq "$dir" "$WORK/trusted"; then
    unset TANDEM_FIXTURE_RELAY
    export PATH="${TOOL%/*}:/usr/bin:/bin"
    exec "$@"
  fi
  # HTTP onboarding checks standard-library import directories with Stat.
  # Only expose directory metadata for this toolchain, never source contents.
  if [ "$dir" = "$SRC/runtime/cmd/tandem" ]; then
    stdsrc=${TOOL%/bin/go}/src
  fi
  if [ "$dir" = "$SRC/runtime/internal/core" ]; then
    if [ -z "${TANDEM_SHARDED:-}" ]; then
      exec "$WORK/shards" "$0" "$@"
    fi
    # Avoid the xcrun dispatch stub for the many local Git fixtures.
    # Resolve only the fixed system installation, never the user's PATH.
    if [ -x /Library/Developer/CommandLineTools/usr/bin/git ] && [ "$(/usr/bin/xcrun --find git)" = /Library/Developer/CommandLineTools/usr/bin/git ]; then
      prepend=/Library/Developer/CommandLineTools/usr/bin:
    fi
    relay=$TANDEM_FIXTURE_RELAY
    goroot=${TOOL%/bin/go}
    extra=":$goroot/bin"
    # EvalSymlinks inspects each directory on the path to the Go binary.
    # Bind paths as data, never interpolate their contents into the profile.
    parent=$goroot
    n=0
    while [ -n "$parent" ] && [ "$parent" != "/" ]; do
      parent=${parent%/*}
      [ -n "$parent" ] || break
      n=$((n+1))
      set -- -D "TOOL_PARENT$n=$parent" "$@"
      toolparents="$toolparents (literal (param \"TOOL_PARENT$n\"))"
    done
  fi
elif [ -n "$TRUSTED_ENTRY" ] && [ "$dir" != "$TRUSTED_ENTRY" ]; then
  export PATH="${TOOL%/*}:/usr/bin:/bin"
  exec "$@"
fi
printf 'isolated %s\n' "$(pwd -P)" >> "$WORK/checks"
tmp=$(/usr/bin/mktemp -d "$WORK/scratch.XXXXXXXX")
exec /usr/bin/env -i PATH="${prepend}/usr/bin:/bin$extra" HOME="$tmp" TMPDIR="$tmp" GOMAXPROCS=3 TANDEM_FIXTURE_RELAY="$relay" \
 /usr/bin/sandbox-exec -D "WORK=$WORK" -D "TOOLROOT=$goroot" -D "STDSRC=$stdsrc" -D "SRC=$SRC" -D "EXE=$exe" -D "SCRATCH=$tmp" -p '
(version 1)
(allow default)
(deny network* file-write* process-exec)
(deny file-read* (subpath "/Users") (subpath "/Volumes") (subpath "/private") (subpath "/opt") (subpath "/usr/local"))
(allow file-read-metadata (literal "/private") (literal "/private/tmp") (literal (param "WORK")) '"$toolparents"')
(allow file-read-metadata (subpath (param "STDSRC")))
(allow file-read* (subpath (param "TOOLROOT")))
(allow file-read* (literal "/private/var/select/developer_dir") (subpath (param "SRC")) (literal (param "EXE")))
(allow file-read* file-write* (subpath (param "SCRATCH")) (literal "/dev/null"))
(allow process-exec (literal (param "EXE")) (subpath "/usr/bin") (subpath "/Library/Developer/CommandLineTools") (subpath "/Applications/Xcode.app"))
(allow network-bind network-inbound (local ip "localhost:*"))
(allow network-outbound (remote ip "localhost:*"))
' "$@"
`

// Pin the test launcher and require a successful vet and uncached race run
// for every module, even if the trusted Make target omitted a module.
const goDriver = `#!/bin/sh
set -eu
case "$*" in
 'test -race -count=1 ./...')
  "$TOOL" test -race -count=1 -v -exec="$WORK/run-test" ./...
  printf 'test %s\n' "$PWD" >> "$WORK/checks" ;;
 'vet ./...')
  "$TOOL" vet ./...
  printf 'vet %s\n' "$PWD" >> "$WORK/checks" ;;
 *) exec "$TOOL" "$@" ;;
esac
`

func (w Workspace) Run(ctx context.Context, files map[string]string, probe string) (string, error) {
	work, err := os.MkdirTemp("/private/tmp", "tandem-project-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	root := filepath.Join(work, "src")
	modules, tests, err := w.stageCLI(ctx, root, files)
	if err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	cache := os.Getenv("GOMODCACHE")
	if cache == "" {
		cache = filepath.Join(home, "go/pkg/mod")
	}
	if !filepath.IsAbs(cache) {
		return "", errors.New("expected absolute module cache")
	}
	tool := filepath.Join(runtime.GOROOT(), "bin", "go")
	entry := filepath.Join(root, w.Entry)
	trusted := ""
	if w.Target != "" {
		trusted = entry
	}
	for name, data := range map[string]string{"go": goDriver, "run-test": testWrapper} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(data), 0700); err != nil {
			return "", err
		}
	}
	var log output
	procs := "4"
	if w.SelfHost && probe == "" {
		procs = fmt.Sprint(min(8, runtime.GOMAXPROCS(0)))
	}
	env := []string{"PATH=" + work + ":" + filepath.Dir(tool) + ":/usr/bin:/bin", "HOME=" + work, "TMPDIR=/private/tmp", "GOMODCACHE=" + cache, "GOCACHE=" + filepath.Join(w.State, "go-build"), "GOMAXPROCS=" + procs, "GOFLAGS=-mod=readonly -buildvcs=false", "GOWORK=off", "GOTOOLCHAIN=local", "GOENV=off", "GOTELEMETRY=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=1", "WORK=" + work, "SRC=" + root, "TRUSTED_ENTRY=" + trusted, "TOOL=" + tool, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	var required []string
	var finish func() error
	var groups [][]string
	if w.SelfHost && probe == "" {
		required, err = prepareIsolation(ctx, tool, root, work, modules, env)
		if err != nil {
			return "", err
		}
		groups, err = prepareShards(ctx, tool, root, work, env)
		if err != nil {
			return "", err
		}
		var endpoint string
		endpoint, finish, err = startFixtureRelay(ctx)
		if err != nil {
			return "", err
		}
		defer finish()
		env = append(env, "TANDEM_FIXTURE_RELAY="+endpoint)
	}
	run := func(dir, program string, args ...string) error {
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Dir = dir
		cmd.Env = env
		rel, _ := filepath.Rel(root, dir)
		fmt.Fprintf(&log, "$ %s [%s] %s\n", filepath.Base(program), rel, strings.Join(args, " "))
		return log.run(ctx, cmd)
	}
	bin := filepath.Join(work, "product")
	if err := run(entry, tool, "build", "-o", bin, "."); err != nil {
		return log.data.String(), err
	}
	if probe != "" {
		return w.runCLIProbe(ctx, bin, probe, &log)
	}
	driver := filepath.Join(work, "go")
	for _, mod := range modules {
		if err := run(filepath.Join(root, mod), tool, "mod", "verify"); err != nil {
			return log.data.String(), err
		}
	}
	if w.Target != "" {
		err = run(root, "/usr/bin/make", "-j2", w.Target)
	} else {
		for _, mod := range modules {
			dir := filepath.Join(root, mod)
			if err = run(dir, driver, "vet", "./..."); err != nil {
				break
			}
			if err = run(dir, driver, "test", "-race", "-count=1", "./..."); err != nil {
				break
			}
		}
	}
	text := log.data.String()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && strings.Contains(text, "--- FAIL: ") && strings.Contains(text, "\nFAIL\t") {
			return text + "\nFAIL\n", ErrTestFailure
		}
		return text, err
	}
	data, err := os.ReadFile(filepath.Join(work, "checks"))
	if err != nil {
		return text, err
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, mod := range modules {
		for _, check := range []string{"vet", "test"} {
			if !slices.Contains(lines, check+" "+filepath.Join(root, mod)) {
				return text, errors.New("missing module validation")
			}
		}
	}
	if w.Target != "" && !slices.Contains(lines, "isolated "+entry) {
		return text, errors.New("no isolated tests in CLI package")
	}
	if w.SelfHost {
		for _, d := range required {
			if !slices.Contains(lines, "isolated "+d) {
				return text, errors.New("missing isolated dependent test")
			}
		}
		if err := verifyShards(work, groups); err != nil {
			return text, err
		}
		if err := finish(); err != nil {
			return text, err
		}
	}
	for _, test := range tests {
		if !observedRegression(text, test) {
			return text, errors.New("unobserved workspace regression test")
		}
	}
	return text + "\nPASS\n", nil
}

// Require an exact top-level test, including the separator after its name.
// An unrelated optional test can have the candidate's name as a prefix.
func observedRegression(text, test string) bool {
	return strings.Contains(text, "=== RUN   "+test+"\n") && strings.Contains(text, "--- PASS: "+test+" (") &&
		!strings.Contains(text, "--- SKIP: "+test+" (") && !strings.Contains(text, "--- SKIP: "+test+"/")
}
