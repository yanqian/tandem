package core

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// No candidate, actual result, first opinion or suggested answer is sent to
// either reader. Both must independently derive the same minimal correction.
const diagnosis = rules + `Audit one private assertion from a pre-implementation black-box test, using only the public contract. Its failure may indicate a product defect. Independently work out the request and exact expected output from the public requirements and data. Verify input encoding, every matching item, order and limits. Treat the failure location as a pointer only. Never assume the product is correct. Return the exact criterion ID and a reason showing your derivation. KEEP with empty replacement if the existing assertion is valid. UNRESOLVED with empty replacement if unsure, ambiguous or not safely correctable. AMEND only for a conclusively wrong assertion: replacement must be a single complete Go helper call with the identical helper and testing argument, the identical query (encode any raw spaces as %20, preserve all other bytes), followed by the complete exact integer expectations in decimal. Preserve the original intent, all checks, and at least the original number of arguments. No comments, semicolons, other code, weaker assertions or alternative scenarios.`

type probeChange struct {
	Action      string `json:"action"`
	Criterion   string `json:"criterion"`
	Replacement string `json:"replacement"`
	Reason      string `json:"reason"`
}

type probeAmendment struct {
	Criterion string         `json:"criterion"`
	Original  string         `json:"original_test"`
	Failure   string         `json:"original_failure"`
	Answers   [2]probeChange `json:"independent_derivations"`
	Revised   string         `json:"revised_test"`
}

type assertionSite struct {
	criterion, call string
	start, end      int
}

var (
	probeFailure  = regexp.MustCompile(`(?m)^[ \t]*--- FAIL: TestTandemProbe/([^ ]+) \(`)
	probeLocation = regexp.MustCompile(`(?m)^[ \t]+tandem_probe_test\.go:([1-9][0-9]*):`)
)

// Restrict automatic revision to an unambiguous, direct subtest statement.
// Keep the original Go program immutable outside this single expression.
func locateAssertion(src, log string, c Contract) (assertionSite, bool) {
	var none assertionSite
	failures := probeFailure.FindAllStringSubmatch(log, -1)
	locations := probeLocation.FindAllStringSubmatchIndex(log, -1)
	if len(failures) != 1 || len(locations) != 1 {
		return none, false
	}
	id := failures[0][1]
	if !slices.ContainsFunc(c.Criteria, func(a Criterion) bool { return a.ID == id }) {
		return none, false
	}
	pos := locations[0]
	before := log[:pos[0]]
	if i := strings.LastIndex(before, "=== "); i < 0 || !strings.HasPrefix(before[i:], "=== RUN   TestTandemProbe/"+id+"\n") {
		return none, false
	}
	line, _ := strconv.Atoi(log[pos[2]:pos[3]])
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, "probe_test.go", src, 0)
	if err != nil {
		return none, false
	}
	for _, d := range f.Decls {
		test, ok := d.(*ast.FuncDecl)
		if !ok || test.Name.Name != "TestTandemProbe" || test.Body == nil {
			continue
		}
		for _, stmt := range test.Body.List {
			call := directCall(stmt)
			if call == nil || len(call.Args) != 2 {
				continue
			}
			target, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || target.Sel.Name != "Run" || !ident(target.X, "t") {
				continue
			}
			arg, ok := call.Args[0].(*ast.BasicLit)
			if !ok || arg.Value != strconv.Quote(id) {
				continue
			}
			fn, ok := call.Args[1].(*ast.FuncLit)
			if !ok || fn.Type.Params.NumFields() != 1 || len(fn.Type.Params.List[0].Names) != 1 || fn.Type.Params.List[0].Names[0].Name != "t" {
				continue
			}
			for _, s := range fn.Body.List {
				a, b := fs.PositionFor(s.Pos(), false), fs.PositionFor(s.End(), false)
				if a.Line != line || b.Line != line {
					continue
				}
				invocation := directCall(s)
				if invocation == nil {
					return none, false
				}
				if _, _, ok := arguments(invocation); !ok {
					return none, false
				}
				// Even a formatted Go line may contain two statements. Do
				// not guess the call, or change a well-formed request just
				// because its expected values differ from the product.
				text := strings.Split(src, "\n")[line-1]
				query, _ := strconv.Unquote(invocation.Args[1].(*ast.BasicLit).Value)
				if strings.TrimSpace(text) != src[a.Offset:b.Offset] || !strings.Contains(query, "=") || !strings.Contains(query, " ") {
					return none, false
				}
				return assertionSite{id, src[a.Offset:b.Offset], a.Offset, b.Offset}, true
			}
		}
	}
	return none, false
}

func directCall(s ast.Stmt) *ast.CallExpr {
	e, ok := s.(*ast.ExprStmt)
	if !ok {
		return nil
	}
	call, _ := e.X.(*ast.CallExpr)
	return call
}

func ident(x ast.Expr, name string) bool { i, ok := x.(*ast.Ident); return ok && i.Name == name }

// The replacement is constructed from validated values. Never splice model
// source into a test, even if it parses as a Go expression.
func arguments(call *ast.CallExpr) (string, []string, bool) {
	helper, ok := call.Fun.(*ast.Ident)
	if !ok || call.Ellipsis.IsValid() || len(call.Args) < 3 || !ident(call.Args[0], "t") {
		return "", nil, false
	}
	first, ok := call.Args[1].(*ast.BasicLit)
	if !ok || first.Kind != token.STRING {
		return "", nil, false
	}
	query, err := strconv.Unquote(first.Value)
	if err != nil {
		return "", nil, false
	}
	args := []string{"t", strconv.Quote(strings.ReplaceAll(query, " ", "%20"))}
	for _, v := range call.Args[2:] {
		n, ok := v.(*ast.BasicLit)
		if !ok || n.Kind != token.INT {
			return "", nil, false
		}
		i, err := strconv.ParseUint(n.Value, 10, 63)
		if err != nil || strconv.FormatUint(i, 10) != n.Value {
			return "", nil, false
		}
		args = append(args, n.Value)
	}
	return helper.Name, args, true
}

func (a assertionSite) revise(src, answer string) (string, error) {
	invalid := errors.New("unsafe or empty private assertion correction")
	if len(answer) > 65536 || strings.ContainsAny(answer, "\r\n") || strings.Contains(answer, "/*") || strings.Contains(answer, "//") {
		return "", invalid
	}
	expr, err := parser.ParseExpr(answer)
	if err != nil {
		return "", invalid
	}
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return "", invalid
	}
	helper, args, ok := arguments(call)
	if !ok {
		return "", invalid
	}
	original, _ := parser.ParseExpr(a.call)
	want, old, _ := arguments(original.(*ast.CallExpr))
	if want != helper || len(args) < len(old) || args[1] != old[1] {
		return "", invalid
	}
	query, _ := strconv.Unquote(call.Args[1].(*ast.BasicLit).Value)
	if strings.Contains(query, " ") {
		return "", invalid
	}
	replacement := helper + "(" + strings.Join(args, ", ") + ")"
	if replacement == a.call {
		return "", invalid
	}
	revised := src[:a.start] + replacement + src[a.end:]
	canonical, err := formatProbe(revised)
	if err != nil || canonical != revised {
		return "", invalid
	}
	return revised, nil
}

func (r *run) correctProbe(ctx context.Context, round int, src, log string) (*probeAmendment, error) {
	a, ok := locateAssertion(src, log, r.s.Contract)
	if !ok {
		return nil, nil
	}
	// KEEP is final for this Run too. Product repair cannot turn it
	// into another opportunity to ask for a different expected result.
	r.diagnosed = true
	inputs := obj{"original_test": src, "criterion": a.criterion, "assertion": a.call}
	shape := schema(obj{"action": obj{"type": "string", "enum": []string{"KEEP", "AMEND", "UNRESOLVED"}}, "criterion": str, "replacement": str, "reason": str})
	amendment := &probeAmendment{Criterion: a.criterion, Original: src, Failure: log}
	for i, role := range []string{"diagnose", "confirm"} {
		var change probeChange
		err := r.role(ctx, stepName(role, round), diagnosis, inputs, shape, func(raw []byte) error {
			var x probeChange
			if err := exact(raw, &x); err != nil {
				return err
			}
			if x.Criterion != a.criterion || strings.TrimSpace(x.Reason) == "" || !slices.Contains([]string{"KEEP", "AMEND", "UNRESOLVED"}, x.Action) || (x.Action == "AMEND") != (x.Replacement != "") {
				return errors.New("invalid assertion diagnosis")
			}
			change = x
			return nil
		})
		if err != nil {
			return nil, err
		}
		if i == 0 && change.Action == "KEEP" {
			return nil, nil
		}
		if change.Action != "AMEND" {
			return nil, rejection{"unresolved private assertion"}
		}
		revised, err := a.revise(src, change.Replacement)
		if err != nil || i == 1 && revised != amendment.Revised {
			return nil, rejection{"unsafe or disputed private assertion correction"}
		}
		amendment.Answers[i] = change
		amendment.Revised = revised
	}
	return amendment, nil
}
