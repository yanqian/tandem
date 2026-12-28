package core

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const hostProbeGuidance = ` When testing Tandem contract inputs, the existing parser permits omission of files. If present it needs 2-32 distinct permitted Go paths including an implementation and a _test.go file. A one-element list is invalid. Keep intentional invalid-input cases separate. Honor any explicit change of format in the public requirements.`

// Public CLI examples for isolated planning only. Version 1 must replay the
// original instructions byte for byte, including the separate fixture audit.
const hostInputExample = `{"id":"Demo","goal":"Preview","interface":"CLI","constraints":[{"id":"Keep","requirement":"Stable output"}],"criteria":[{"id":"Read","requirement":"List items"}]}`

const hostInputGuidance = ` When exercising existing Tandem behavior, every valid input MUST include nonempty id, goal, interface, constraints and 1-24 criteria with id and requirement. A minimal valid input is ` + hostInputExample + `. Alternatively use a nonempty constraints string. Check every generated positive fixture, including boundary sizes, for constraints. Use a valid control and vary one field per negative. The existing public CLI returns a single JSON object on stdout with exit 0 and empty stderr. For that example, inspect FILE gives {"id":"Demo","criteria":["Read"],"depends":[],"files":[]}, constraints FILE gives {"ids":["Keep"]} (engineering IDs only, NEVER requirement text), constraints FILE --id Keep gives {"known":true} and an unknown ID gives {"known":false}. These are baseline examples only. Test the requested change from its public contract, including intentional changes to these conventions. Derive your own inputs and expected values. Name t.Run cases after the actual public criteria, not the sample input.`

const fixtureInstructions = rules + `Independently inspect a proposed edit to a private CLI fixture before implementation.` + hostProbeGuidance + ` Trace every use of the changed initializer, including all negative cases, against this public contract. AMEND only if a constraints command requires a valid document there for success, a one-file list is the sole document error, all fields and assertions remain appropriate, and no negative depends on that invalidity. KEEP an intentional invalid input, a format change or any shared use requiring an invalid list. INCONCLUSIVE if uncertain. In evidence cite each TestTandemProbe/ID literally and explain its uses, including how every negative retains the intended failure.`

type fixtureChange struct {
	Original string         `json:"original"`
	Revised  string         `json:"revised"`
	Audit    revisionReview `json:"audit"`
}

var fixtureCitation = regexp.MustCompile(`TestTandemProbe/[a-zA-Z0-9_]+`)

func fixtureEvidence(text string, c Contract) bool {
	for _, criterion := range c.Criteria {
		if !cites(text, criterion.ID) {
			return false
		}
	}
	return strings.IndexFunc(fixtureCitation.ReplaceAllString(text, ""), unicode.IsLetter) >= 0
}

// Recognize precisely one literal files list in a JSON-encoded contract.
// Do not edit YAML fragments, indirect values, arbitrary helper source,
// expectations, or multiple competing fixtures. The runner supplies the
// replacement, never a model. No candidate or execution is available yet.
func proposedFixture(src string, c Contract) string {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, "probe.go", src, 0)
	if err != nil {
		return ""
	}
	jsonImport := false
	for _, imp := range f.Imports {
		if imp.Name == nil && imp.Path.Value == `"encoding/json"` {
			jsonImport = true
		}
	}
	if !jsonImport {
		return ""
	}
	var at int
	var suffix string
	count := 0
	command, positive := false, false
	ast.Inspect(f, func(n ast.Node) bool {
		var args []ast.Expr
		switch expr := n.(type) {
		case *ast.BinaryExpr:
			// Require a check for a nonzero exit. Syntax alone cannot
			// establish which fixture it covers or the intended result.
			x := expr.X
			if ptr, ok := x.(*ast.StarExpr); ok {
				x = ptr.X
			}
			field, ok := x.(*ast.SelectorExpr)
			zero, literal := expr.Y.(*ast.BasicLit)
			if ok && field.Sel.Name == "Exit" && expr.Op == token.NEQ && literal && zero.Value == "0" {
				positive = true
			}
		case *ast.CallExpr:
			args = expr.Args
		case *ast.CompositeLit:
			args = expr.Elts
		}
		var constraints, input bool
		for _, arg := range args {
			if lit, ok := arg.(*ast.BasicLit); ok {
				constraints = constraints || lit.Value == `"constraints"`
				input = input || lit.Value == `"@input"`
			}
		}
		command = command || constraints && input
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		fn, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || fn.Sel.Name != "Marshal" || !ident(fn.X, "json") || fn.X.(*ast.Ident).Obj != nil {
			return true
		}
		doc, ok := call.Args[0].(*ast.CompositeLit)
		if !ok {
			return true
		}
		if _, ok := doc.Type.(*ast.MapType); !ok {
			return true
		}
		fields := map[string]ast.Expr{}
		for _, item := range doc.Elts {
			entry, ok := item.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			key, ok := entry.Key.(*ast.BasicLit)
			if !ok || key.Kind != token.STRING {
				return true
			}
			name, _ := strconv.Unquote(key.Value)
			switch name {
			case "id", "goal", "interface", "constraints", "criteria", "depends", "files":
			default:
				return true
			}
			if fields[name] != nil {
				return true
			}
			fields[name] = entry.Value
		}
		for _, k := range []string{"id", "goal", "interface", "constraints", "criteria", "files"} {
			if fields[k] == nil {
				return true
			}
		}
		list, ok := fields["files"].(*ast.CompositeLit)
		if !ok || len(list.Elts) != 1 {
			return true
		}
		typ, ok := list.Type.(*ast.ArrayType)
		if !ok || typ.Len != nil || !ident(typ.Elt, "string") {
			return true
		}
		first, ok := list.Elts[0].(*ast.BasicLit)
		if !ok || first.Kind != token.STRING {
			return true
		}
		name, err := strconv.Unquote(first.Value)
		pair := []string{name, strings.TrimSuffix(name, ".go") + "_test.go"}
		if err != nil || validateFiles(pair[:1]) == nil || validateFiles(pair) != nil {
			return true
		}
		count++
		at = fs.PositionFor(first.End(), false).Offset
		suffix = ", " + strconv.Quote(pair[1])
		return true
	})
	if !command || !positive || count != 1 {
		return ""
	}
	revised := src[:at] + suffix + src[at:]
	if canonical, err := checkedProbe(revised, c); err != nil || canonical != revised {
		return ""
	}
	return revised
}

func decodeFixture(raw []byte, c Contract) (revisionReview, error) {
	var v revisionReview
	if exact(raw, &v) != nil || (v.Decision != "AMEND" && v.Decision != "KEEP" && v.Decision != "INCONCLUSIVE") || !fixtureEvidence(v.Evidence, c) {
		return v, errors.New("missing fixture assessment")
	}
	return v, nil
}

func (r *run) auditFixture(ctx context.Context, private string) (string, error) {
	revised := proposedFixture(private, r.s.Contract)
	if revised == "" {
		return private, nil
	}
	fix := fixtureChange{Original: private, Revised: revised}
	err := r.role(ctx, "fixture", fixtureInstructions, obj{"original": private, "revised": revised}, schema(obj{"decision": obj{"type": "string", "enum": []string{"AMEND", "KEEP", "INCONCLUSIVE"}}, "evidence": str}), func(raw []byte) error {
		var err error
		fix.Audit, err = decodeFixture(raw, r.s.Contract)
		return err
	})
	if err != nil {
		return "", err
	}
	switch fix.Audit.Decision {
	case "KEEP":
		return private, nil
	case "AMEND":
		r.fixtureFix = &fix
		return revised, nil
	default:
		return "", rejection{"inconclusive private fixture audit"}
	}
}
