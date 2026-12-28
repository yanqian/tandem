package core

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"unicode"
)

func selfReviewVersion(p Policy) int {
	if p.SelfHost {
		return 2
	}
	return 0
}

func (s snapshot) usesSelfReview() bool {
	return s.SelfReviewVersion == 1 || s.SelfReviewVersion == 2
}

func (s snapshot) validSelfReview(historical bool) bool {
	if s.SelfReviewVersion == 0 {
		return historical || !s.Policy.SelfHost
	}
	return s.usesSelfReview() && (historical || s.SelfReviewVersion == 2) && s.Policy.SelfHost && s.ReviewVersion == 1 && s.ObligationVersion == 1 && s.PreflightVersion == 1 && s.RepairVersion == 1
}

type diagnosticDispute struct {
	Rejection judgment `json:"rejection"`
	Baseline  string   `json:"baseline_location"`
	Candidate string   `json:"candidate_location"`
	Clause    string   `json:"identical_case"`
}

// The complete switch case, including its command and guard, must match.
// A matching line count alone cannot identify the same call site.
func diagnosticCase(file, src, line string) (string, int) {
	row := 0
	for i, l := range strings.Split(src, "\n") {
		if strings.TrimSpace(l) == line {
			if row != 0 {
				return "", 0
			}
			row = i + 1
		}
	}
	if row == 0 {
		return "", 0
	}
	set := token.NewFileSet()
	f, err := parser.ParseFile(set, file, src, 0)
	if err != nil {
		return "", 0
	}
	pos := func(p token.Pos) token.Position { return set.PositionFor(p, false) }
	// Only the direct command dispatch is eligible. A nested case may look
	// identical even after its enclosing command or guard was changed.
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Name.Name != "execute" || fn.Recv == nil {
			continue
		}
		for _, stmt := range fn.Body.List {
			sw, ok := stmt.(*ast.SwitchStmt)
			if !ok || sw.Init != nil || !ident(sw.Tag, "command") {
				continue
			}
			for _, arm := range sw.Body.List {
				c, ok := arm.(*ast.CaseClause)
				if !ok || len(c.List) != 1 {
					continue
				}
				label, ok := c.List[0].(*ast.BasicLit)
				if !ok || label.Kind != token.STRING {
					continue
				}
				start, end := pos(c.Pos()), pos(c.End())
				if row <= start.Line || row > end.Line {
					continue
				}
				found := false
				ast.Inspect(c, func(n ast.Node) bool {
					if _, nested := n.(*ast.FuncLit); nested {
						return false
					}
					ret, ok := n.(*ast.ReturnStmt)
					if !ok || len(ret.Results) != 2 || !ident(ret.Results[0], "nil") || pos(ret.Pos()).Line != row {
						return true
					}
					call, ok := ret.Results[1].(*ast.CallExpr)
					if ok && ident(call.Fun, "diagnostic") && len(call.Args) == 1 && src[pos(ret.Pos()).Offset:pos(ret.End()).Offset] == line {
						arg, literal := call.Args[0].(*ast.BasicLit)
						found = literal && arg.Kind == token.STRING
					}
					return false
				})
				if found {
					return src[pos(fn.Pos()).Offset:pos(fn.Body.Pos()).Offset] + "\n" + src[start.Offset:end.Offset], row
				}
			}
		}
	}
	return "", 0
}

// Only an isolated code rejection citing an unchanged self-host diagnostic
// is eligible. No check, test or functional rejection is reconsidered.
func disputedDiagnostic(s snapshot, j judgment, base, files map[string]string) *diagnosticDispute {
	f := j.Finding
	if f == nil || j.Code != "REJECT" || j.Tests != "PASS" || f.File != s.Policy.CLI+"/main.go" || !strings.HasPrefix(strings.TrimSpace(f.Source), `return nil, diagnostic("`) {
		return nil
	}
	for _, c := range j.Criteria {
		if c.Decision != "PASS" {
			return nil
		}
	}
	for _, v := range []*revisionReview{j.Revision, j.ImportReview, j.FixtureReview} {
		if v != nil && v.Decision != "PASS" {
			return nil
		}
	}
	if _, err := f.project(s, j, base, files); err != nil {
		return nil
	}
	before, a := diagnosticCase(f.File, base[f.File], strings.TrimSpace(f.Source))
	after, b := diagnosticCase(f.File, files[f.File], strings.TrimSpace(f.Source))
	if before == "" || before != after {
		return nil
	}
	return &diagnosticDispute{j, fmt.Sprintf("baseline:%d", a), fmt.Sprintf("candidate:%d", b), before}
}

func citesBaseline(f *finding, base map[string]string) bool {
	if f == nil {
		return true
	}
	for _, l := range strings.Split(base[f.File], "\n") {
		if strings.TrimSpace(l) == strings.TrimSpace(f.Source) {
			return true
		}
	}
	return false
}

func (r *run) selfReviewFields(fields, materials obj, d *diagnosticDispute) string {
	field := schema(obj{"decision": obj{"type": "string", "enum": []string{"PASS", "INCONCLUSIVE"}}, "evidence": str})
	var instruction string
	if r.fixtureFix != nil {
		materials["fixture_change"] = *r.fixtureFix
		fields["fixture_review"] = field
		instruction += " Independently audit fixture_change. In fixture_review.evidence cite every TestTandemProbe/ID literally and explain why the original files list was invalid for intended successes and why all negative cases, commands and assertions survive. Only PASS if every use and execution is justified by the contract, otherwise INCONCLUSIVE."
	}
	if d != nil {
		fields["diagnostic_review"] = field
		instruction += " Independently review the entire candidate again. Resolve dispute.rejection using exact sources, surrounding control flow and observed behavior. In diagnostic_review.evidence include both literal location labels (baseline:N and candidate:M from dispute), the original engineering ID and exact trimmed source line, then explain the discrepancy. PASS this field only if the original claim is conclusively disproved and no part of that finding remains. Identical wording alone does not prove behavior. Otherwise INCONCLUSIVE. Reject any actual defect, citing a changed line. No further supplement is available."
	}
	return instruction
}

func validateSelfReview(j judgment, fix *fixtureChange, d *diagnosticDispute, c Contract) error {
	invalid := errors.New("missing or ungrounded self-host review")
	if (fix != nil) != (j.FixtureReview != nil) || (d != nil) != (j.DiagnosticReview != nil) {
		return invalid
	}
	if fix != nil && !fixtureEvidence(j.FixtureReview.Evidence, c) {
		return invalid
	}
	if d != nil {
		source := strings.TrimSpace(d.Rejection.Finding.Source)
		if !strings.Contains(j.DiagnosticReview.Evidence, source) {
			return invalid
		}
		rest := strings.ReplaceAll(j.DiagnosticReview.Evidence, source, "")
		words := strings.FieldsFunc(rest, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != ':' })
		for _, part := range []string{d.Baseline, d.Candidate, d.Rejection.Finding.Criterion} {
			if !slices.Contains(words, part) {
				return invalid
			}
			rest = strings.ReplaceAll(rest, part, "")
		}
		if strings.IndexFunc(rest, unicode.IsLetter) < 0 {
			return invalid
		}
	}
	return nil
}
