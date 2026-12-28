package core

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Keep the legacy constraints string and its evidence hash intact. New YAML
// may instead supply an explicit list. The public prose is derived, never a
// second, independently editable account of the typed requirements.
func loadStructuredContract(path string) (Contract, error) {
	var raw struct {
		Files       []string    `yaml:"files"`
		ID          string      `yaml:"id"`
		Goal        string      `yaml:"goal"`
		Interface   string      `yaml:"interface"`
		Constraints []Criterion `yaml:"constraints"`
		Criteria    []Criterion `yaml:"criteria"`
		Depends     []string    `yaml:"depends"`
	}
	if _, err := readYAML(path, &raw); err != nil {
		return Contract{}, err
	}
	c := Contract{ID: raw.ID, Goal: raw.Goal, Interface: raw.Interface, Files: raw.Files, Depends: raw.Depends, Criteria: raw.Criteria, Engineering: raw.Constraints, Constraints: constraintText(raw.Constraints)}
	return c, c.validate()
}
func constraintText(items []Criterion) string {
	lines := make([]string, len(items))
	for i, c := range items {
		lines[i] = c.ID + ": " + c.Requirement
	}
	return strings.Join(lines, "\n")
}
func (c Contract) checkEngineering() error {
	if c.Engineering == nil {
		return nil
	}
	invalid := errors.New("invalid or ambiguous engineering requirement")
	if len(c.Engineering) == 0 || len(c.Engineering) > 64 || c.Constraints != constraintText(c.Engineering) {
		return invalid
	}
	used := map[string]bool{c.ID: true}
	for _, item := range c.Criteria {
		used[item.ID] = true
	}
	for _, item := range c.Engineering {
		if !identifier.MatchString(item.ID) || used[item.ID] || strings.TrimSpace(item.Requirement) == "" {
			return invalid
		}
		used[item.ID] = true
	}
	return nil
}

// Only a sentence terminator followed by whitespace starts another English
// clause. Keep file extensions, decimals and wrapped YAML lines intact.
var clauseEnd = regexp.MustCompile(`[.!?][\t\r\n ]+|[。！？]`)

func (c Contract) obligations() []Criterion {
	if c.Engineering != nil {
		return c.Engineering
	}
	used := map[string]bool{c.ID: true}
	for _, item := range c.Criteria {
		used[item.ID] = true
	}
	var items []Criterion
	next := 1
	add := func(text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		for {
			id := fmt.Sprintf("EC%02d", next)
			next++
			if !used[id] {
				items = append(items, Criterion{id, text})
				return
			}
		}
	}
	start := 0
	for _, pos := range clauseEnd.FindAllStringIndex(c.Constraints, 63) {
		add(c.Constraints[start:pos[1]])
		start = pos[1]
	}
	add(c.Constraints[start:])
	return items
}

func groundedFindingSchema(c Contract, engineering []Criterion) obj {
	ids := []string{""}
	for _, group := range [][]Criterion{c.Criteria, engineering} {
		for _, item := range group {
			ids = append(ids, item.ID)
		}
	}
	shape := findingSchema()
	shape["properties"].(obj)["criterion"] = obj{"type": "string", "enum": ids}
	return shape
}

const obligationInstructions = ` The public engineering_constraints list assigns identifiers to the original constraints. It is binding in addition to the functional criteria. Check every engineering constraint when deciding code and tests. Keep criteria[] and TestTandemProbe/ID citations limited to the original functional criteria. For a production regression violating an engineering requirement, reject code and use the precise engineering ID in finding.criterion, never a feature ID or an unrelated output criterion. For functional production defects select the actual rejected functional criterion. For a test defect select the precise affected public requirement and reject tests. Copy one exact distinctive offending source line unique in that file after trimming (avoid repeated returns or braces), not a signature shared with the baseline. Do not invent an ID. The private rationale must explain the violated requirement with the concrete evidence. An unlocatable rejection stays REJECT with kind none.`

// In the flat HTTP runtime, map directly registered public handlers to
// engineering clauses using only the trusted baseline. A location in such
// a handler cannot be assigned to another endpoint or a passing output rule.
// Unmapped projects still require the component's rejection and a real line.
func matchesRoute(c Contract, base, files map[string]string, file string, line int, id string) bool {
	if filepath.Dir(file) != "." {
		return true
	}
	set := token.NewFileSet()
	candidate, err := parser.ParseFile(set, file, files[file], 0)
	if err != nil {
		return false
	}
	handler := ""
	for _, d := range candidate.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Recv == nil && set.Position(f.Pos()).Line <= line && set.Position(f.End()).Line >= line {
			handler = f.Name.Name
		}
	}
	referenced, located, match := false, false, false
	items := c.obligations()
	for name, src := range base {
		if filepath.Dir(name) != "." || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
		if err != nil {
			return false
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "HandleFunc" {
				return true
			}
			path, literal := call.Args[0].(*ast.BasicLit)
			fn, named := call.Args[1].(*ast.Ident)
			if !literal || !named || path.Kind != token.STRING {
				return true
			}
			pattern, err := strconv.Unquote(path.Value)
			parts := strings.Fields(pattern)
			if err != nil || len(parts) == 0 {
				return true
			}
			route := parts[len(parts)-1]
			if !strings.HasPrefix(route, "/") {
				return true
			}
			for _, item := range items {
				for _, word := range strings.Fields(item.Requirement) {
					if strings.Trim(word, ".,;:!?()[]'\"\x60") != route {
						continue
					}
					referenced = referenced || item.ID == id
					located = located || fn.Name == handler
					match = match || item.ID == id && fn.Name == handler
				}
			}
			return true
		})
	}
	return match || !located && !referenced
}
