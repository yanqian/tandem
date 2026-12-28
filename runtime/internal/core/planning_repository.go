package core

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Only these structured facts can cross the public planning boundary. The
// Git object names bind the full snapshot, even files outside this view.
type planningRepository struct {
	Revision   string         `json:"revision"`
	Mode       string         `json:"mode"`
	Check      string         `json:"check"`
	HostFormat string         `json:"host_contract_format,omitempty"`
	Files      []planningFile `json:"files"`
	New        []string       `json:"new"`
	Partial    bool           `json:"partial"`
}
type planningFile struct {
	ID        string   `json:"id"`
	Path      string   `json:"path"`
	Package   string   `json:"package"`
	Why       string   `json:"why"`
	Symbols   []string `json:"symbols,omitempty"`
	Imports   []string `json:"imports,omitempty"`
	Uses      []string `json:"uses,omitempty"`
	Interface []string `json:"interface,omitempty"`
	JSONKeys  []string `json:"json_keys,omitempty"`
}
type planImpact struct {
	ID       string   `json:"id"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence"`
}

var (
	planningSensitive  = regexp.MustCompile("(?i)password|passwd|secret|credential|private|api[_-]?key|access[_-]?key|token|bearer|authkey|testdata|(^|/)vendor/|ghp_|AKIA[A-Z0-9]{16}|sk[-_][A-Za-z0-9_-]{16,}")
	planningCredential = regexp.MustCompile("(?i)-----BEGIN [A-Z ]*PRIVATE KEY-----|bearer[ ]+[a-z0-9._-]{12,}|ghp_[a-z0-9]{20,}|AKIA[A-Z0-9]{16}|sk-[A-Za-z0-9_-]{16,}")
	jsonKey            = regexp.MustCompile("^[a-z][a-z0-9_]{0,39}$")
	planningWords      = regexp.MustCompile("[A-Z]?[a-z]+|[A-Z]+|[0-9]+")
	commandWord        = regexp.MustCompile("^[a-z][a-z0-9-]{0,31}$")
	httpPattern        = regexp.MustCompile("^((GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS) )?/[a-zA-Z0-9_/{}/-]{0,63}$")
)

func safePlanningName(name string) bool {
	return identifier.MatchString(name) && !planningSensitive.MatchString(name)
}

// The index is lexical, not a build. Never run package initialization,
// generators, go list or repository scripts to discover context.
type planningIndex struct {
	words    map[string]bool
	dirs     map[string]bool
	modules  map[string]string
	imported map[string]bool
}

func (idx planningIndex) matches(name string) bool {
	for _, word := range planningWords.FindAllString(name, -1) {
		if idx.words[strings.ToLower(word)] {
			return true
		}
	}
	return false
}

// Only the in-repository directory of an imported package is resolved.
// Private module hosts, dependency versions and replace paths stay local.
func (idx planningIndex) dependency(dir, path string) {
	for {
		if mod := idx.modules[dir]; mod != "" {
			if rel, ok := strings.CutPrefix(path, mod+"/"); ok && projectPath.MatchString(rel) {
				idx.imported[filepath.Join(dir, rel)] = true
			}
			return
		}
		if dir == "." {
			return
		}
		dir = filepath.Dir(dir)
	}
}

type planningCandidate struct {
	planningFile
	required, test, entry, partial bool
	score                          int
}

func (c *planningCandidate) addJSONKeys(expr ast.Expr) {
	body, ok := expr.(*ast.StructType)
	if !ok {
		return
	}
	for _, field := range body.Fields.List {
		if field.Tag == nil || len(field.Names) != 1 || !field.Names[0].IsExported() || !safePlanningName(field.Names[0].Name) {
			continue
		}
		tag, _ := strconv.Unquote(field.Tag.Value)
		key, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
		if !jsonKey.MatchString(key) || planningSensitive.MatchString(key) || slices.Contains(c.JSONKeys, key) {
			continue
		}
		if len(c.JSONKeys) >= 16 {
			c.partial = true
			return
		}
		c.JSONKeys = append(c.JSONKeys, key)
	}
}

func (idx planningIndex) inspect(path, src string, required bool, entry string) (planningCandidate, error) {
	dir := filepath.Dir(path)
	c := planningCandidate{planningFile: planningFile{Path: path}, required: required, test: strings.HasSuffix(path, "_test.go"), entry: dir == entry}
	if len(src) > 256<<10 || len(path) > 256 || planningSensitive.MatchString(path) || !goName.MatchString(filepath.Base(path)) {
		return c, ErrPlanningScope
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil || !safePlanningName(f.Name.Name) {
		return c, ErrPlanningScope
	}
	c.Package = f.Name.Name
	aliases := map[string]bool{}
	for _, imp := range f.Imports {
		name, err := strconv.Unquote(imp.Path.Value)
		if err != nil || planningSensitive.MatchString(name) {
			continue
		}
		short := filepath.Base(name)
		if !safePlanningName(short) {
			continue
		}
		if idx.dirs[dir] && !c.test {
			idx.dependency(dir, name)
		}
		if imp.Name != nil {
			short = imp.Name.Name
		}
		if !safePlanningName(short) {
			continue
		}
		aliases[short] = true
		if len(c.Imports) < 12 {
			c.Imports = append(c.Imports, short)
		} else {
			c.partial = true
		}
	}
	// Do not copy source, comments, tags, values or arbitrary literals.
	// Recognize only the grammar of registered routes and command names.
	ast.Inspect(f, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		var target string
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			target = fn.Name
		case *ast.SelectorExpr:
			target = fn.Sel.Name
			if pkg, ok := fn.X.(*ast.Ident); ok && aliases[pkg.Name] && safePlanningName(target) {
				use := pkg.Name + "." + target
				if !slices.Contains(c.Uses, use) && len(c.Uses) < 32 {
					c.Uses = append(c.Uses, use)
				}
			}
		}
		if c.test || len(call.Args) == 0 || len(c.Interface) >= 32 {
			return true
		}
		if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			text, _ := strconv.Unquote(lit.Value)
			if target == "addCommand" {
				text, _, _ = strings.Cut(text, " ")
			}
			if !planningSensitive.MatchString(text) && ((target == "Handle" || target == "HandleFunc") && httpPattern.MatchString(text) || target == "addCommand" && commandWord.MatchString(text)) {
				c.Interface = append(c.Interface, text)
			}
		}
		return true
	})
	add := func(id *ast.Ident, prefix string) {
		if safePlanningName(id.Name) {
			c.Symbols = append(c.Symbols, fmt.Sprintf("%s%s@%d", prefix, id.Name, fset.PositionFor(id.Pos(), false).Line))
		}
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if !c.test || strings.HasPrefix(d.Name.Name, "Test") {
				prefix := ""
				if d.Recv != nil && len(d.Recv.List) == 1 {
					recv := d.Recv.List[0].Type
					if star, ok := recv.(*ast.StarExpr); ok {
						recv = star.X
					}
					if name, ok := recv.(*ast.Ident); ok && safePlanningName(name.Name) {
						prefix = name.Name + "."
					}
				}
				add(d.Name, prefix)
			}
		case *ast.GenDecl:
			if !c.test {
				for _, spec := range d.Specs {
					if t, ok := spec.(*ast.TypeSpec); ok && safePlanningName(t.Name.Name) {
						add(t.Name, "")
						c.addJSONKeys(t.Type)
					}
				}
			}
		}
	}
	if idx.matches(filepath.Base(path)) {
		c.score += 10
	}
	prioritize := func(items []string, rank bool) {
		// Retain matching declarations even late in a long file.
		var matching, other []string
		for _, item := range items {
			if idx.matches(item) {
				matching = append(matching, item)
			} else {
				other = append(other, item)
			}
		}
		if len(matching) > 0 && rank {
			c.score += 4
		}
		copy(items, append(matching, other...))
	}
	prioritize(c.Symbols, true)
	prioritize(c.Interface, true)
	prioritize(c.JSONKeys, true)
	// Imported calls in unrelated library files are often incidental.
	prioritize(c.Uses, c.entry)
	c.partial = c.partial || len(c.Symbols) > 16 || len(c.Uses) > 10 || len(c.Interface) >= 32
	c.Symbols = c.Symbols[:min(16, len(c.Symbols))]
	c.Uses = c.Uses[:min(10, len(c.Uses))]
	return c, nil
}

func repositoryForPlan(p Policy, revision, request string, files map[string]string) (planningRepository, error) {
	r := planningRepository{Revision: revision, Mode: "HTTP", Check: "Go vet and isolated tests; real loopback HTTP", New: []string{}}
	entry := "."
	if p.CLI != "" {
		entry = p.CLI
		r.Mode = "CLI"
		if p.SelfHost {
			// This is the producer's public input format, not a conclusion
			// about the requested behavior of the next version.
			r.HostFormat = "Tandem input contracts may omit files. If present, files requires 2-32 distinct permitted Go paths including both production and _test.go files."
		}
		r.Check = "Go module verification, vet and race tests; real CLI exit and streams"
		if p.Target != "" {
			r.Check += "; make " + p.Target
		}
	}
	idx := planningIndex{words: map[string]bool{}, dirs: map[string]bool{entry: true}, modules: map[string]string{}, imported: map[string]bool{}}
	for _, word := range planningWords.FindAllString(request, -1) {
		key := strings.ToLower(word)
		if len(word) >= 3 && !slices.Contains([]string{"the", "and", "for", "test", "with", "from", "add", "cli", "http", "new"}, key) {
			idx.words[key] = true
		}
	}
	freshTest := false
	for _, path := range p.Allow {
		if len(path) > 256 || planningSensitive.MatchString(path) {
			return r, ErrPlanningScope
		}
		idx.dirs[filepath.Dir(path)] = true
		if _, ok := files[path]; !ok {
			r.New = append(r.New, path)
			freshTest = freshTest || strings.HasSuffix(path, "_test.go")
		}
	}
	if !freshTest || planningSensitive.MatchString(p.CLI) || planningSensitive.MatchString(p.Target) {
		return r, ErrPlanningScope
	}
	for path, src := range files {
		if filepath.Base(path) != "go.mod" {
			continue
		}
		for _, line := range strings.Split(src, "\n") {
			if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "module" {
				idx.modules[filepath.Dir(path)] = fields[1]
				break
			}
		}
	}
	// A related declaration or test can live in a file with a different
	// name. Use terms from authorized filenames as a secondary signal.
	scope := planningIndex{words: map[string]bool{}}
	for _, path := range p.Allow {
		for _, term := range planningWords.FindAllString(filepath.Base(path), -1) {
			w := strings.ToLower(term)
			if len(term) >= 3 && w != "test" && w != "main" {
				scope.words[w] = true
			}
		}
	}
	var candidates []planningCandidate
	for _, direct := range []bool{true, false} {
		for path, src := range files {
			dir := filepath.Dir(path)
			if !strings.HasSuffix(path, ".go") || idx.dirs[dir] != direct || !direct && !idx.imported[dir] {
				continue
			}
			required := slices.Contains(p.Allow, path) && !strings.HasSuffix(path, "_test.go")
			c, err := idx.inspect(path, src, required, entry)
			if err != nil {
				if required {
					return r, err
				}
				r.Partial = true
				continue
			}
			var why []string
			if required {
				why = append(why, "authorized source")
			}
			if c.score > 0 {
				why = append(why, "request match")
			}
			if scope.matches(filepath.Base(path)) || scope.matches(strings.Join(c.Symbols, " ")) {
				why = append(why, "scope match")
				c.score += 5
			}
			if !direct {
				why = append(why, "imported package")
			}
			if c.entry {
				why = append(why, "entry package")
			}
			if c.test {
				why = append(why, "existing test")
			}
			if len(why) == 0 {
				why = append(why, "same package")
			}
			c.Why = strings.Join(why, ", ")
			if c.entry {
				c.score += 3
			}
			if !c.entry && !c.required && c.score == 0 {
				r.Partial = true
				continue
			}
			if len(c.Interface) > 0 || c.entry && filepath.Base(path) == "main.go" {
				c.score += 12
			}
			candidates = append(candidates, c)
		}
	}
	slices.SortFunc(candidates, func(a, b planningCandidate) int {
		if a.required != b.required {
			if a.required {
				return -1
			}
			return 1
		}
		if a.score != b.score {
			return cmp.Compare(b.score, a.score)
		}
		return strings.Compare(a.Path, b.Path)
	})
	var sources, tests int
	for _, c := range candidates {
		if !c.required && (c.test && tests >= 4 || !c.test && sources >= 5) {
			r.Partial = true
			continue
		}
		c.ID = fmt.Sprintf("R%d", len(r.Files)+1)
		r.Files = append(r.Files, c.planningFile)
		r.Partial = r.Partial || c.partial
		if c.test {
			tests++
		} else {
			sources++
		}
	}
	if sources == 0 || len(encode(r)) > 24<<10 {
		return r, ErrPlanningScope
	}
	return r, nil
}

// A claim about an existing production file needs a reference to that
// exact file. Additions still need a real production anchor. Neither a
// test-only reference nor a new path can stand in for implementation evidence.
func (r planningRepository) grounded(f Contract, reason string, evidence []string) bool {
	if strings.TrimSpace(reason) == "" || len(reason) > 2048 || len(evidence) == 0 || len(evidence) > len(r.Files) {
		return false
	}
	referenced := map[string]bool{}
	source := false
	for _, id := range evidence {
		i := slices.IndexFunc(r.Files, func(file planningFile) bool { return file.ID == id })
		if i < 0 || referenced[r.Files[i].Path] {
			return false
		}
		path := r.Files[i].Path
		referenced[path] = true
		source = source || !strings.HasSuffix(path, "_test.go")
	}
	for _, path := range f.Files {
		if !slices.Contains(r.New, path) && !referenced[path] {
			return false
		}
	}
	return source
}

func (d featureDraft) validate(p Policy, files map[string]string, repo planningRepository) error {
	if len(d.Features) == 0 {
		return ErrPlanningScope
	}
	if err := validateDraft(p, files, d.Features); err != nil {
		return err
	}
	if len(d.Impact) != len(d.Features) {
		return errPlan
	}
	for i, f := range d.Features {
		row := d.Impact[i]
		if row.ID != f.ID || !repo.grounded(f, row.Reason, row.Evidence) {
			return errPlan
		}
	}
	return nil
}
