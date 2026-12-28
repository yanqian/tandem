package core

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"tandem.local/runtime/internal/gocheck"
)

// Only the private journal and final reviewer see the compiler transcript.
type compileEvidence struct {
	Original string `json:"original"`
	First    string `json:"first"`
	Revised  string `json:"revised,omitempty"`
	Recheck  string `json:"recheck,omitempty"`
}

func checkedProbe(src string, c Contract) (string, error) {
	src, err := formatProbe(src)
	if err != nil {
		return "", err
	}
	names := subtests(src)
	for _, a := range c.Criteria {
		if !names[a.ID] {
			return "", errors.New("missing literal criterion subtest")
		}
	}
	return src, nil
}

const compileHeader = gocheck.ProbeCompileCommand + "# tandem.local/probe [tandem.local/probe.test]\n"

var (
	importDiagnostic = regexp.MustCompile(`^\./tandem_probe_test\.go:([1-9][0-9]*:[1-9][0-9]*): (.+)$`)
	errImportRepair  = errors.New("not a verified import-only correction")
	// Only selectors whose qualifier has an unambiguous standard library mapping.
	probePackages = map[string]string{
		"bytes": "bytes", "fmt": "fmt", "http": "net/http", "io": "io", "json": "encoding/json",
		"math": "math", "reflect": "reflect", "regexp": "regexp", "slices": "slices", "sort": "sort",
		"strconv": "strconv", "strings": "strings", "testing": "testing", "time": "time", "url": "net/url", "utf8": "unicode/utf8",
	}
)

// Match *every* diagnostic to the physical position and spelling of an
// import or unresolved selector. Do not use compiler text as source code.
func repairImports(src, log string, c Contract) (string, error) {
	diagnostics, ok := strings.CutPrefix(log, compileHeader)
	if !ok || !strings.HasSuffix(diagnostics, "\n") {
		return "", errImportRepair
	}
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, "probe_test.go", src, 0)
	if err != nil {
		return "", errImportRepair
	}
	offset := func(p token.Pos) int { return fs.PositionFor(p, false).Offset }
	location := func(n ast.Node) string {
		p := fs.PositionFor(n.Pos(), false)
		return fmt.Sprintf("%d:%d", p.Line, p.Column)
	}
	imports := map[string]*ast.ImportSpec{}
	existing := map[string]bool{}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || existing[path] {
			return "", errImportRepair
		}
		existing[path] = true
		imports[location(imp)] = imp
	}
	selectors := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := s.X.(*ast.Ident); ok && id.Obj == nil && probePackages[id.Name] != "" {
				selectors[location(id)] = id.Name
			}
		}
		return true
	})
	drop := map[ast.Spec]bool{}
	add := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(diagnostics, "\n"), "\n") {
		m := importDiagnostic.FindStringSubmatch(line)
		if m == nil {
			return "", errImportRepair
		}
		pos, msg := m[1], m[2]
		if imp := imports[pos]; imp != nil {
			// An ostensibly unused driver or decoder may be intended for
			// registration. Limit removals to the same known helpers.
			pkg, err := strconv.Unquote(imp.Path.Value)
			if err != nil || probePackages[path.Base(pkg)] != pkg {
				return "", errImportRepair
			}
			expected := imp.Path.Value + " imported"
			if imp.Name != nil {
				if imp.Name.Name == "_" || imp.Name.Name == "." {
					return "", errImportRepair
				}
				expected += " as " + imp.Name.Name
			}
			if msg != expected+" and not used" {
				return "", errImportRepair
			}
			drop[imp] = true
			delete(imports, pos)
		} else {
			name := selectors[pos]
			path := probePackages[name]
			if path == "" || existing[path] || msg != "undefined: "+name {
				return "", errImportRepair
			}
			add[path] = true
			delete(selectors, pos)
		}
	}

	// Delete only the diagnosed AST spans, in descending byte order. Keep the
	// entire program from the first non-import declaration byte-for-byte.
	body := ""
	for _, d := range slices.Backward(f.Decls) {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.IMPORT {
			body = src[offset(d.Pos()):]
			continue
		}
		if !slices.ContainsFunc(g.Specs, func(s ast.Spec) bool { return !drop[s] }) {
			src = src[:offset(g.Pos())] + src[offset(g.End()):]
			continue
		}
		for _, spec := range slices.Backward(g.Specs) {
			if drop[spec] {
				src = src[:offset(spec.Pos())] + src[offset(spec.End()):]
			}
		}
	}
	if len(add) > 0 {
		at := offset(f.Name.End())
		var lines strings.Builder
		for _, path := range slices.Sorted(maps.Keys(add)) {
			fmt.Fprintf(&lines, "\nimport %q", path)
		}
		src = src[:at] + lines.String() + "\n" + src[at:]
	}
	revised, err := checkedProbe(src, c)
	if err != nil || body == "" || !strings.HasSuffix(revised, body) {
		return "", errImportRepair
	}
	return revised, nil
}

func decodePreflight(raw []byte, c Contract) (compileEvidence, error) {
	var v compileEvidence
	if err := exact(raw, &v); err != nil {
		return v, err
	}
	if src, err := checkedProbe(v.Original, c); err != nil || src != v.Original {
		return v, errors.New("invalid original private test")
	}
	if v.First == gocheck.ProbeCompileCommand {
		if v.Revised != "" || v.Recheck != "" {
			return v, errImportRepair
		}
	} else {
		fixed, err := repairImports(v.Original, v.First, c)
		if err != nil || fixed != v.Revised || fixed == v.Original || v.Recheck != gocheck.ProbeCompileCommand {
			return v, errImportRepair
		}
	}
	return v, nil
}

func (r *run) preflight(ctx context.Context, private string) (string, error) {
	effective := private
	err := r.task(ctx, "preflight", obj{"probe": hash([]byte(private)), "runner": "go-test-compile-v1"}, 1,
		func(ctx context.Context) ([]byte, []byte, error) {
			v := compileEvidence{Original: private}
			var err error
			v.First, err = r.e.tests.CompileProbe(ctx, private)
			if errors.Is(err, gocheck.ErrProbeCompile) && ctx.Err() == nil {
				v.Revised, err = repairImports(private, v.First, r.s.Contract)
				if err == nil {
					v.Recheck, err = r.e.tests.CompileProbe(ctx, v.Revised)
				}
			}
			return encode(v), nil, err
		}, func(raw []byte) error {
			evidence, err := decodePreflight(raw, r.s.Contract)
			if err != nil {
				return err
			}
			if evidence.Original != private {
				return errors.New("wrong preflight input")
			}
			if evidence.Revised != "" {
				r.importFix = &evidence
				effective = evidence.Revised
			}
			return nil
		})
	return effective, err
}
