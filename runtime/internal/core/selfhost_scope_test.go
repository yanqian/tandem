package core

import (
	"strings"
	"testing"
)

func TestSelfHostEnrollmentAndContext(t *testing.T) {
	const (
		cli     = "runtime/cmd/tandem"
		core    = "runtime/internal/core"
		code    = core + "/detail.go"
		test    = core + "/detail_test.go"
		fixture = core + "/fixture_relay_test.go"
	)
	files := map[string]string{
		"runtime/go.mod":   "module tandem.local/runtime\n\ngo 1.23\n",
		"Makefile":         "check:\n\tgo test -race -count=1 ./...\n",
		cli + "/main.go":   "package main",
		core + "/store.go": "package core",
		code:               "package core\nconst field = 1", fixture: "package core",
	}
	scope := []string{code, test}
	if err := ValidateWorkspace(files, cli, "check", scope, true); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		target string
		allow  []string
		self   bool
	}{
		{"check", scope, false},
		{"other", scope, true},
		{"", scope, true},
		{"check", []string{code, fixture}, true},
		{"check", []string{"runtime/internal/gocheck/fixture_relay.go", test}, true},
		{"check", []string{"runtime/cmd/tandemctl/main.go", test}, true},
		{"check", []string{"runtime/internal/core/../core/detail.go", test}, true},
	} {
		if ValidateWorkspace(files, cli, tt.target, tt.allow, tt.self) == nil {
			t.Errorf("unexpected grant %+v", tt)
		}
	}
	if ValidateWorkspace(files, cli, "", scope, false) != nil {
		t.Fatal("ordinary module mode changed")
	}
	policy := Policy{SelfHost: true, CLI: cli, Target: "check", Allow: scope}
	view := projectView(files, policy, scope)
	if view[fixture] != "" || view[code] == "" || view[cli+"/main.go"] == "" {
		t.Fatal("incorrect source boundary")
	}
	prop := proposal{Files: []change{{code, "package core\nconst field=2"}, {test, "package core\nimport \"testing\"\nfunc TestFieldValue(t *testing.T){ if field != 2 { t.Fatal(field) } }"}}}
	candidate, err := candidateFor(prop, files, scope, policy)
	must(t, err)
	result := candidateView(files, candidate, policy, scope).(obj)["complete_replacements_and_additions"].(map[string]string)
	if len(result) != 2 || result[code] != candidate[code] || result[test] != candidate[test] || !strings.Contains(result[test], "TestFieldValue") {
		t.Fatal("incomplete candidate review")
	}
	delete(files, fixture)
	if ValidateWorkspace(files, cli, "check", scope, true) == nil {
		t.Fatal("missing integration support")
	}
}

func TestSelfHostDiagnosticReview(t *testing.T) {
	resolve := `return nil, diagnostic("repair cannot resolve this regression")`
	worker := `return nil, diagnostic("regression worker stopped, inspect regression-status")`
	before := resolve + "\n" + worker + "\n" + worker
	if changes := diagnosticDelta(before, "new code\n\t"+before); len(changes) != 0 {
		t.Fatal("unchanged diagnostic reported as edited", changes)
	}
	short := `return nil, diagnostic("cannot resolve this regression")`
	changes := diagnosticDelta(before, short+"\n"+worker)
	if len(changes) != 3 || changes[resolve] != -1 || changes[worker] != -1 || changes[short] != 1 {
		t.Fatal("lost exact diagnostic change", changes)
	}
}
