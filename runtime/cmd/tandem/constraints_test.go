package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func constraintFixture(feature, criterion, constraints string) string {
	return fmt.Sprintf(`id: %s
goal: private goal
interface: private interface
constraints: %s
criteria:
  - id: %s
    requirement: private functional requirement
depends: []
`, feature, constraints, criterion)
}

func writeConstraintFixture(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private-contract.yaml")
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConstraintsIDs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	missingProject := filepath.Join(t.TempDir(), "absent")
	for _, tc := range []struct {
		name, contents string
		ids            []string
	}{
		{"legacy", constraintFixture("Feature", "AC01", "First. Second."), []string{"EC01", "EC02"}},
		{"legacy collisions", constraintFixture("EC01", "EC03", "First. Second."), []string{"EC02", "EC04"}},
		{"structured order", constraintFixture("Feature", "AC01", `
  - id: Zulu
    requirement: private first constraint
  - id: Alpha
    requirement: private second constraint`), []string{"Zulu", "Alpha"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConstraintFixture(t, tc.contents)
			var out, stderr bytes.Buffer
			code := run(context.Background(), []string{"--project", missingProject, "constraints", path}, &out, &stderr)
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("exit %d, stderr %q", code, stderr.String())
			}
			var got map[string][]string
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, map[string][]string{"ids": tc.ids}) {
				t.Fatalf("got %v, want only ids %v", got, tc.ids)
			}
		})
	}
}

func TestConstraintsInvalidInputs(t *testing.T) {
	valid := writeConstraintFixture(t, constraintFixture("Feature", "AC01", "First. Second."))
	structured := func(secondID string) string {
		return writeConstraintFixture(t, constraintFixture("Feature", "AC01", fmt.Sprintf(`
  - id: Existing
    requirement: private first requirement
  - id: %s
    requirement: private second requirement`, secondID)))
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing argument", nil},
		{"extra argument", []string{valid, "confidential-extra"}},
		{"missing file", []string{filepath.Join(t.TempDir(), "confidential-missing.yaml")}},
		{"malformed YAML", []string{writeConstraintFixture(t, "[confidential-unclosed")}},
		{"duplicate constraint", []string{structured("Existing")}},
		{"feature collision", []string{structured("Feature")}},
		{"criterion collision", []string{structured("AC01")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			code := run(context.Background(), append([]string{"constraints"}, tc.args...), &out, &stderr)
			if code == 0 || out.Len() != 0 {
				t.Fatalf("exit %d, stdout %q", code, out.String())
			}
			var got map[string]string
			if err := json.Unmarshal(stderr.Bytes(), &got); err != nil || len(got) != 1 || got["error"] != "invalid arguments, see tandem --help" {
				t.Fatalf("unexpected diagnostic %q", stderr.String())
			}
		})
	}
}
