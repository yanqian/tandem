package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestConstraintLookupCLI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := filepath.Join(t.TempDir(), "missing-project")
	legacyContents := constraintFixture("Feature", "AC01", "First. Second.")
	legacy := writeConstraintFixture(t, legacyContents)
	occupied := writeConstraintFixture(t, constraintFixture("EC01", "EC03", "First. Second."))
	structured := writeConstraintFixture(t, constraintFixture("Feature", "AC01", `
  - id: Zulu
    requirement: private first constraint
  - id: Alpha
    requirement: private second constraint`)+"files: [lookup.go, lookup_test.go]\n")
	incomplete := writeConstraintFixture(t, legacyContents+"files: [lookup.go]\n")
	invalid := writeConstraintFixture(t, "[private malformed contract")
	missing := filepath.Join(t.TempDir(), "private-missing.yaml")
	const known = `{"known":true}`
	const unknown = `{"known":false}`
	for _, tc := range []struct {
		name string
		args []string
		want string // Empty for a rejected invocation.
	}{
		{"structured before", []string{"--id", "Zulu", structured}, known},
		{"structured after", []string{structured, "--id", "Alpha"}, known},
		{"case mismatch", []string{structured, "--id", "alpha"}, unknown},
		{"absent", []string{structured, "--id", "PrivateAbsent"}, unknown},
		{"first generated", []string{legacy, "--id", "EC01"}, known},
		{"second generated", []string{legacy, "--id", "EC02"}, known},
		{"skip feature", []string{occupied, "--id", "EC02"}, known},
		{"skip criterion", []string{occupied, "--id", "EC04"}, known},
		{"feature", []string{occupied, "--id", "EC01"}, unknown},
		{"criterion", []string{occupied, "--id", "EC03"}, unknown},
		{"structured list", []string{structured}, `{"ids":["Zulu","Alpha"]}`},
		{"legacy list", []string{occupied}, `{"ids":["EC02","EC04"]}`},
		{"empty value", []string{"--id", "", legacy}, ""},
		{"empty assignment", []string{legacy, "--id="}, ""},
		{"missing value", []string{legacy, "--id"}, ""},
		{"missing filename", []string{"--id", "EC01"}, ""},
		{"extra filename", []string{legacy, structured, "--id", "EC01"}, ""},
		{"incomplete files lookup", []string{incomplete, "--id", "EC01"}, ""},
		{"incomplete files list", []string{incomplete}, ""},
		{"invalid contract", []string{invalid, "--id", "EC01"}, ""},
		{"missing file", []string{missing, "--id", "EC01"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"--project", project, "constraints"}, tc.args...)
			var out, stderr bytes.Buffer
			code := run(context.Background(), args, &out, &stderr)
			if tc.want == "" {
				const diagnostic = "{\"error\":\"invalid arguments, see tandem --help\"}\n"
				if code == 0 || out.Len() != 0 || stderr.String() != diagnostic {
					t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), stderr.String())
				}
			} else if code != 0 || out.String() != tc.want+"\n" || stderr.Len() != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), stderr.String())
			}
			if _, err := os.Lstat(project); !os.IsNotExist(err) {
				t.Fatalf("expected missing project, got %v", err)
			}
		})
	}
}
