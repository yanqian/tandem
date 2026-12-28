package core

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalEditsExactAnchors(t *testing.T) {
	const src = "甲\talpha beta\r\nxy"
	// Replacements refer to the same original bytes. One introduces text
	// matching another anchor, two are adjacent, and one deletes its match.
	got, err := applyReplacements(src, []replacement{{"x", ""}, {"y", "z"}, {"beta", "B"}, {"甲\talpha", "甲\tbeta"}})
	must(t, err)
	if got != "甲\tbeta B\r\nz" {
		t.Fatal(got)
	}
	for _, bad := range [][]replacement{
		{{"", "x"}}, {{src, "x"}}, {{"alpha", "alpha"}}, {{"absent", "x"}},
		{{"alpha", "one"}, {"alpha", "two"}}, {{"beta", "one"}, {"alpha b", "two"}},
		{{"alpha", "one"}, {"one", "two"}}, {{"x", "xy"}, {"y", ""}},
	} {
		if _, err := applyReplacements(src, bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	for _, ambiguous := range []string{"aa aa", "aaa"} {
		if _, err := applyReplacements(ambiguous, []replacement{{"aa", "a"}}); err == nil {
			t.Fatal("ambiguous", ambiguous)
		}
	}
}

func TestLocalEditsScopeAndPolicy(t *testing.T) {
	const src = "package main\nfunc Version() int{return 0}\n"
	const test = "package main\nimport \"testing\"\nfunc TestVersion(t *testing.T){if Version()!=1{t.Fatal()}}"
	base := map[string]string{"app.go": src, "prior_test.go": test}
	allow := []string{"app.go", "new_test.go", "prior_test.go"}
	replace := []replacement{{"return 0", "return 1"}}
	impl := fileEdit{"app.go", hash([]byte(src)), "", replace}
	add := fileEdit{"new_test.go", "", test, []replacement{}}
	expand := func(files ...fileEdit) (proposal, error) {
		return expandEdits(encode(editProposal{files}), base, allow)
	}
	for _, bad := range [][]fileEdit{
		{}, {impl, impl}, {add, add}, {{"other.go", "", src, []replacement{}}},
		{{"../app.go", impl.BaseSHA256, "", replace}}, {{"app.go", hash([]byte(src + " ")), "", replace}},
		{{"app.go", "", src, []replacement{}}}, {{"app.go", impl.BaseSHA256, src, replace}},
		{{"app.go", impl.BaseSHA256, "", []replacement{}}}, {{"new_test.go", impl.BaseSHA256, test, []replacement{}}},
		{{"new_test.go", "", test, replace}}, {{"new_test.go", "", "", []replacement{}}},
		{{"new_test.go", "", test, nil}},
	} {
		if _, err := expand(bad...); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	for _, raw := range []string{
		`{"files":[{"path":"new_test.go","content":"x"}]}`,
		`{"files":[{"path":"new_test.go","content":"x","base_sha256":"","replacements":[],"extra":""}]}`,
	} {
		if _, err := expandEdits([]byte(raw), base, allow); err == nil {
			t.Fatal("accepted malformed shape", raw)
		}
	}
	protected := fileEdit{"prior_test.go", hash([]byte(test)), "", []replacement{{"!=1", "!=0"}}}
	unsafe := impl
	unsafe.Replacements = []replacement{{"func Version", "func init() {}\nfunc Version"}}
	oversize := impl
	oversize.Replacements = []replacement{{"return 0", "return 1" + strings.Repeat(" ", 128<<10)}}
	for _, invalid := range [][]fileEdit{{impl}, {impl, protected, add}, {unsafe, add}, {oversize, add}} {
		p, err := expand(invalid...)
		must(t, err)
		if _, err = candidateFor(p, base, allow, Policy{CLI: "."}); err == nil {
			t.Fatal("missed candidate gate")
		}
	}
	p, err := expand(impl, add)
	must(t, err)
	c, err := candidateFor(p, base, allow, Policy{})
	must(t, err)
	if !strings.Contains(c["app.go"], "return 1") || base["app.go"] != src || c["prior_test.go"] != test || c["new_test.go"] == "" {
		t.Fatal("wrong expansion or mutated baseline")
	}
}

type localEditScript struct {
	*scripted
	t         *testing.T
	app, test string
	stale     bool
	original  string
}

func (s *localEditScript) Call(ctx context.Context, request, shape []byte) ([]byte, []byte, error) {
	t := s.t
	var req struct {
		Role         string
		Instructions string
		Materials    struct {
			Base      map[string]string
			Hashes    map[string]string `json:"edit_base_sha256"`
			Allowed   []string          `json:"allowed"`
			Candidate json.RawMessage
			Original  string `json:"original_instructions"`
		}
	}
	must(t, json.Unmarshal(request, &req))
	m := req.Materials
	switch req.Role {
	case "code", "repair.1":
		if !bytes.Equal(shape, encode(editSchema(m.Allowed, m.Hashes))) || !strings.Contains(req.Instructions, "splice boundaries") || !strings.Contains(req.Instructions, "edit_base_sha256") || bytes.Contains(request, []byte("private-witness")) || bytes.Contains(request, []byte("hidden-review")) {
			t.Fatal("wrong edit protocol or private evidence leak")
		}
		if req.Role == "code" {
			s.original = req.Instructions
			if len(m.Hashes) != 1 || m.Hashes[s.app] != hash([]byte(m.Base[s.app])) {
				t.Fatal("wrong baseline scope")
			}
			return encode(editProposal{[]fileEdit{
				{s.app, m.Hashes[s.app], "", []replacement{{`"old"`, `"bad"`}}},
				{s.test, "", `package main
import "testing"
func TestVersion(t *testing.T){if Version()!="One"{t.Fatal()}}`, []replacement{}},
			}}), []byte("trace-code"), nil
		}
		if m.Original != s.original {
			t.Fatal("repair lost original instructions")
		}
		var files map[string]string
		if strings.HasPrefix(s.app, "runtime/") {
			var view struct {
				Files map[string]string `json:"complete_replacements_and_additions"`
			}
			must(t, json.Unmarshal(m.Candidate, &view))
			files = view.Files
		} else {
			must(t, json.Unmarshal(m.Candidate, &files))
		}
		if len(m.Hashes) != 2 || m.Hashes[s.app] != hash([]byte(files[s.app])) || m.Hashes[s.test] != hash([]byte(files[s.test])) {
			t.Fatal("repair did not bind the formatted previous candidate")
		}
		digest := m.Hashes[s.app]
		if !s.stale {
			s.stale = true
			digest = hash([]byte(m.Base[s.app]))
		}
		return encode(editProposal{[]fileEdit{{s.app, digest, "", []replacement{{`"bad"`, `"One"`}}}}}), []byte("trace-repair"), nil
	case "review":
		issue := finding{Kind: "wrong_value", Criterion: "A", File: s.app, Source: `func Version() string { return "bad" }`}
		return encode(obj{"tests": "PASS", "code": "REJECT", "finding": issue, "supplement": "", "rationale": "hidden-review", "criteria": []obj{{"id": "A", "decision": "REJECT", "evidence": "TestTandemProbe/A hidden-review"}}}), []byte("trace-review"), nil
	case "review.1":
		request = bytes.Replace(request, []byte(`"role":"review.1"`), []byte(`"role":"review"`), 1)
	}
	return s.scripted.Call(ctx, request, shape)
}

func TestLocalEditsWorkerRepairAndReplay(t *testing.T) {
	for _, tc := range []struct{ name, pkg, target string }{
		{"HTTP", "", ""}, {"CLI", "cmd/check", ""}, {"station", "runtime/cmd/tandem", "check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkEditWorker(t, tc.pkg, tc.target)
		})
	}
}

func checkEditWorker(t *testing.T, pkg, target string) {
	ctx := context.Background()
	root := fixture(t)
	project, state := filepath.Join(root, "repo"), filepath.Join(root, "local")
	app, test := filepath.Join(pkg, "app.go"), filepath.Join(pkg, "One_test.go")
	base := ""
	if pkg != "" {
		must(t, os.MkdirAll(filepath.Join(project, pkg), 0700))
		must(t, os.Rename(filepath.Join(project, "app.go"), filepath.Join(project, app)))
		git(t, project, "add", ".")
		git(t, project, "commit", "-qm", "CLI")
		base = git(t, project, "rev-parse", "HEAD")
	}
	must(t, InitProjectWithEdits(project, state, "fixture", []string{app, test, filepath.Join(pkg, "other.go")}, pkg, target, base, target != "", EditOptions{Local: true, PreserveDiagnostics: target != ""}))
	e, err := Open(project, state)
	must(t, err)
	defer e.Close()
	s := &localEditScript{scripted: &scripted{}, t: t, app: app, test: test}
	e.agent, e.tests = s, s
	c := sample("One")
	c.Files = []string{app, test}
	must(t, e.Add(ctx, c, 0))
	must(t, e.Work(ctx, true))
	s.mode = "forbid"
	must(t, e.Verify(ctx))
	if count(t, e, "SELECT count(*) FROM attempts WHERE step='repair.1' AND outcome='failed'") != 1 ||
		count(t, e, "SELECT count(*) FROM results WHERE step IN ('full','private','review','full.1','private.1','review.1')") != 6 ||
		!strings.Contains(git(t, project, "show", "refs/tandem/delivered:"+app), `return "One"`) ||
		!strings.Contains(git(t, project, "show", "refs/tandem/delivered:"+test), "TestVersion") {
		t.Fatal("missing required rejection, verification, repair or candidate")
	}
	_, err = e.db.Exec("UPDATE results SET value=? WHERE step='repair.1'", []byte(`{"files":[]}`))
	must(t, err)
	if e.Verify(ctx) == nil {
		t.Fatal("replay accepted changed edit evidence")
	}
}

func TestLocalEditsConstrainedFields(t *testing.T) {
	src := "package main\nfunc value() int {return 42}\n"
	sha := hash([]byte(src))
	allow := []string{"main.go", "copy.go", "new_test.go"}
	digests := map[string]string{"main.go": sha, "copy.go": sha}
	shape := string(encode(editSchema(allow, digests)))
	if !strings.Contains(shape, `"enum":["","`+sha+`"]`) || !strings.Contains(shape, `"enum":["main.go","copy.go","new_test.go"]`) {
		t.Fatal("schema must enumerate only allowed paths and exact unique digests", shape)
	}
	if strings.Contains(string(encode(editSchema(nil, nil))), "enum") || strings.Contains(string(encode(editSchema(allow[:2], digests))), `"enum":["",`) {
		t.Fatal("wrong protocol or blank digest")
	}
	old := snapshot{Policy: Policy{LocalEdits: true}}
	if old.validEdits(false) || !old.validEdits(true) {
		t.Fatal("historical schema allowed for new coding")
	}
	old.ConstrainedEdits = true
	if !old.validEdits(false) {
		t.Fatal("constrained protocol rejected")
	}
	old.Policy.LocalEdits = false
	if old.validEdits(true) {
		t.Fatal("unbound edit schema")
	}
	// A digit error and another file's valid digest must both fail at
	// the deterministic application layer, even for a nonconforming role.
	for _, bad := range []string{sha[:16] + "x" + sha[17:], hash([]byte("other source"))} {
		reply := editProposal{[]fileEdit{{"main.go", bad, "", []replacement{{"42", "43"}}}}}
		if _, err := expandEdits(encode(reply), map[string]string{"main.go": src, "copy.go": "other source"}, allow); err == nil {
			t.Fatal("mismatched digest accepted")
		}
	}
}
