package gocheck

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const probeName = "TestTandemProbe"
const probeFile = "tandem_probe_test.go"

var (
	goName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*\.go$`)
	module = regexp.MustCompile(`^\s*module[ \t]+[a-zA-Z0-9_./-]+\s+go[ \t]+1\.[0-9]+(\.[0-9]+)?\s*$`)
	std    = regexp.MustCompile(`^[a-z][a-z0-9]*(/[a-z][a-z0-9_]*)*$`)
)

func (r Runner) stage(dir string, files map[string]string) (map[string]bool, error) {
	if !module.MatchString(files["go.mod"]) {
		return nil, errors.New("expected module and go directives only")
	}
	if _, err := os.Stat(filepath.Join(r.Project, "go.mod")); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(r.Project)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "go.mod" || strings.HasSuffix(name, "_test.go") {
			if !entry.Type().IsRegular() {
				return nil, fmt.Errorf("not regular: %s", name)
			}
			data, err := os.ReadFile(filepath.Join(r.Project, name))
			source, ok := files[name]
			if err != nil || !ok || string(data) != source {
				return nil, fmt.Errorf("baseline %s must be preserved", name)
			}
		}
	}
	tests := map[string]bool{}
	seen := map[string]bool{}
	size := 0
	for name, source := range files {
		key := strings.ToLower(name)
		size += len(source)
		if seen[key] || key == probeFile || size > 256<<10 {
			return nil, errors.New("duplicate, reserved or oversized input")
		}
		seen[key] = true
		if name != "go.mod" && !goName.MatchString(name) {
			if filepath.Base(name) == name && (strings.HasSuffix(name, ".md") || name == "LICENSE") {
				continue
			}
			return nil, fmt.Errorf("unsupported file %q", name)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0600); err != nil {
			return nil, err
		}
		if name == "go.mod" {
			continue
		}
		b := build.Default
		b.CgoEnabled = false
		included, err := b.MatchFile(dir, name)
		if err != nil || !included {
			return nil, fmt.Errorf("excluded source %s", name)
		}
		if err := inspect(name, source, tests); err != nil {
			return nil, err
		}
	}
	if tests[probeName] {
		return nil, errors.New("reserved probe test")
	}
	if len(tests) == 0 {
		return nil, errors.New("no Test functions")
	}
	return tests, nil
}

func inspect(name, source string, tests map[string]bool) error {
	f, err := parser.ParseFile(token.NewFileSet(), name, source, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	if name == probeFile && f.Name.Name != "main" {
		return errors.New("probe requires package main")
	}
	for _, group := range f.Comments {
		for _, c := range group.List {
			if strings.HasPrefix(c.Text, "//go:") || strings.HasPrefix(c.Text, "//line ") || strings.HasPrefix(c.Text, "/*line ") || strings.Contains(c.Text, "+build") {
				return fmt.Errorf("unsupported directive in %s", name)
			}
		}
	}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || !std.MatchString(path) || imp.Name != nil && imp.Name.Name == "." {
			return fmt.Errorf("unsupported import %s", imp.Path.Value)
		}
		if dir, err := os.Stat(filepath.Join(build.Default.GOROOT, "src", path)); err != nil || !dir.IsDir() {
			return fmt.Errorf("not a standard library import: %s", path)
		}
		switch path {
		case "syscall", "unsafe", "os/exec", "plugin", "runtime/cgo", "flag", "log/syslog":
			return fmt.Errorf("unsupported import %s", path)
		case "os":
			if imp.Name != nil {
				return errors.New("os alias not supported")
			}
		}
	}
	for _, d := range f.Decls {
		switch x := d.(type) {
		case *ast.GenDecl:
			if x.Tok == token.VAR {
				calls := false
				ast.Inspect(x, func(n ast.Node) bool {
					if _, ok := n.(*ast.CallExpr); ok {
						calls = true
					}
					return !calls
				})
				if calls {
					return fmt.Errorf("package initializer call in %s", name)
				}
			}
		case *ast.FuncDecl:
			if x.Recv != nil {
				continue
			}
			n := x.Name.Name
			if n == "init" || n == "TestMain" {
				return fmt.Errorf("unsupported %s", n)
			}
			if strings.HasSuffix(name, "_test.go") && strings.HasPrefix(n, "Test") {
				ch, _ := utf8.DecodeRuneInString(n[4:])
				if unicode.IsLower(ch) {
					continue
				}
				if tests[n] {
					return fmt.Errorf("duplicate test %s", n)
				}
				tests[n] = true
				if name == probeFile {
					if n != probeName {
						return errors.New("expected exactly TestTandemProbe")
					}
					if err := requireSubtests(x, tests); err != nil {
						return err
					}
				}
			}
		}
	}
	var forbidden string
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := s.X.(*ast.Ident); ok && id.Name == "os" {
				switch s.Sel.Name {
				case "Exit", "Args", "StartProcess", "FindProcess", "Stdout", "Stderr", "Stdin", "NewFile":
					forbidden = "os." + s.Sel.Name
				}
			}
		}
		return forbidden == ""
	})
	if forbidden != "" {
		return fmt.Errorf("unsupported %s", forbidden)
	}
	return nil
}

// Inspect branches and loops even when their bodies may never execute.
// Closures (including subtest callbacks) do not declare top-level criteria.
// The caller decides which criterion names a primary probe must declare.
func requireSubtests(fn *ast.FuncDecl, tests map[string]bool) error {
	if fn.Body == nil || fn.Type.Params.NumFields() != 1 || len(fn.Type.Params.List[0].Names) != 1 {
		return errors.New("expected named probe test parameter")
	}
	param := fn.Type.Params.List[0].Names[0].Name
	var problem error
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if _, nested := node.(*ast.FuncLit); nested || problem != nil {
			return false
		}
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		method, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || method.Sel.Name != "Run" {
			return true
		}
		recv, ok := ast.Unparen(method.X).(*ast.Ident)
		if !ok || recv.Name != param {
			return true
		}
		literal, ok := ast.Unparen(call.Args[0]).(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		id, err := strconv.Unquote(literal.Value)
		if err != nil || id == "" || strings.Contains(id, "/") {
			problem = errors.New("expected nonempty single-component subtest name")
			return false
		}
		// testing replaces whitespace in names with underscores.
		id = strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return '_'
			}
			return r
		}, id)
		name := probeName + "/" + id
		if tests[name] {
			problem = fmt.Errorf("duplicate literal subtest %s", name)
			return false
		}
		tests[name] = true
		return true
	})
	return problem
}

var numberedTest = regexp.MustCompile(`^(.+)#[0-9]{2,}$`)

// A successful process alone does not prove that the expected tests ran.
// Consume Go's test2json framing, including all subtest skip/failure markers.
func verify(output string, tests map[string]bool) error {
	if !strings.HasSuffix(output, "\x16PASS\n") {
		return errors.New("missing final PASS")
	}
	ran := map[string]bool{}
	passed := map[string]bool{}
	for i, record := range strings.Split(output, "\x16") {
		line, text, _ := strings.Cut(record, "\n")
		if i == 0 {
			text = record
		}
		if tests[probeName] && (strings.Contains(text, "=== RUN   "+probeName) || strings.Contains(text, "--- PASS: "+probeName)) {
			return errors.New("unframed probe evidence")
		}
		if i == 0 {
			continue
		}
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "--- SKIP:") || strings.HasPrefix(line, "--- FAIL:") {
			return fmt.Errorf("incomplete test: %s", line)
		}
		if name, ok := strings.CutPrefix(line, "=== RUN   "); ok {
			// Go disambiguates repeated subtests by appending #01, #02, ...
			if m := numberedTest.FindStringSubmatch(name); m != nil && tests[m[1]] {
				return fmt.Errorf("duplicate run %s", name)
			}
			if !tests[name] {
				continue
			}
			if ran[name] {
				return fmt.Errorf("duplicate run %s", name)
			}
			ran[name] = true
		}
		if result, ok := strings.CutPrefix(line, "--- PASS: "); ok {
			name, _, _ := strings.Cut(result, " ")
			if tests[name] {
				if !ran[name] || passed[name] {
					return fmt.Errorf("unexpected pass %s", name)
				}
				passed[name] = true
			}
		}
	}
	for name := range tests {
		if !passed[name] {
			return fmt.Errorf("missing pass %s", name)
		}
	}
	return nil
}

// ValidateFlat reuses the HTTP staging rules without executing the checkout.
func ValidateFlat(project string, files map[string]string) error {
	dir, err := os.MkdirTemp("", "tandem-preview-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	_, err = (Runner{Project: project}).stage(dir, files)
	return err
}
