package core

import (
	"go/ast"
	"go/parser"
	"go/token"
)

// This optional enrollment guard checks exact source, not behavioral
// equivalence. The independent reviewer must still inspect control flow.
func keptDiagnostics(before, after string) bool {
	type key struct{ fn, clause, statement string }
	counts := map[key]int{}
	for i, src := range []string{before, after} {
		fs := token.NewFileSet()
		file, err := parser.ParseFile(fs, "main.go", src, parser.SkipObjectResolution)
		if err != nil {
			return false
		}
		offset := func(pos token.Pos) int { return fs.PositionFor(pos, false).Offset }
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var clauses []string
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if node == nil {
					clauses = clauses[:len(clauses)-1]
					return true
				}
				clause := ""
				if len(clauses) > 0 {
					clause = clauses[len(clauses)-1]
				}
				if c, ok := node.(*ast.CaseClause); ok {
					clause += src[offset(c.Pos()):offset(c.Colon)] + "\n"
				}
				clauses = append(clauses, clause)
				if ret, ok := node.(*ast.ReturnStmt); ok {
					for _, expr := range ret.Results {
						if call, ok := expr.(*ast.CallExpr); ok && ident(call.Fun, "diagnostic") {
							k := key{src[offset(fn.Pos()):offset(fn.Type.End())], clause, src[offset(ret.Pos()):offset(ret.End())]}
							counts[k] += 1 - 2*i
							break
						}
					}
				}
				return true
			})
		}
	}
	for _, v := range counts {
		if v > 0 {
			return false
		}
	}
	return true
}
