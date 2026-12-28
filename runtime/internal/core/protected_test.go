package core

import (
	"strings"
	"testing"
)

func TestProtectedDiagnostics(t *testing.T) {
	line := `return nil, diagnostic("first")`
	base := `package main
func check(s string) (any, error) {
	switch s {
	case "foo":
		return nil, diagnostic("first")
	case "bar":
		return nil, diagnostic("second")
	}
	return nil, nil
}
`
	changed := strings.Replace(base, line, `return nil, diagnostic("different")`, 1)
	moved := strings.Replace(base, `case "foo":`, `case "other":`, 1)
	added := strings.Replace(base, `switch s {`, "switch s {\n\tcase \"new\":\n\t\treturn nil, diagnostic(\"new\")", 1)
	if !keptDiagnostics(base, added) || keptDiagnostics(base, changed) || keptDiagnostics(base, moved) || keptDiagnostics(base, "invalid") || keptDiagnostics(base, strings.Replace(base, "check", "different", 1)) {
		t.Fatal("diagnostic identity")
	}
	dir := "runtime/cmd/tandem"
	name, test := dir+"/main.go", dir+"/check_test.go"
	before := map[string]string{name: base}
	policy := Policy{CLI: dir, SelfHost: true, PreserveDiagnostics: true}
	propose := func(s string) proposal {
		return proposal{[]change{{name, s}, {test, "package main\nimport \"testing\"\nfunc TestCheck(t *testing.T){if _,err:=check(\"foo\");err==nil{t.Fatal()}}"}}}
	}
	allowed := []string{name, test}
	good, err := candidateFor(propose(added), before, allowed, policy)
	must(t, err)
	if _, err := candidateFor(propose(changed), before, allowed, policy); err == nil {
		t.Fatal("unprotected code")
	}
	if _, err := revisedFor(proposal{[]change{{name, changed}}}, before, good, allowed, nil, policy); err == nil {
		t.Fatal("unprotected repair")
	}
	policy.PreserveDiagnostics = false
	_, err = candidateFor(propose(changed), before, allowed, policy)
	must(t, err)
}
