package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const inspectFixture = `id: Preview
goal: private goal
interface: private interface
constraints: private constraints
criteria:
  - id: Second
    requirement: private requirement
  - id: First
    requirement: another private requirement
`

func TestInspectSummary(t *testing.T) {
	for _, tc := range []struct {
		name, fields   string
		depends, files []string
	}{
		{"ordered", "depends: [Zulu, Alpha]\nfiles: [z.go, a_test.go]\n", []string{"Zulu", "Alpha"}, []string{"z.go", "a_test.go"}},
		{"empty", "depends: []\n", []string{}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "contract.yaml")
			if err := os.WriteFile(path, []byte(inspectFixture+tc.fields), 0600); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			args := []string{"--project", filepath.Join(dir, "missing"), "inspect", path}
			if code := run(context.Background(), args, &out, &stderr); code != 0 || stderr.Len() != 0 {
				t.Fatalf("exit %d, stderr %q", code, stderr.String())
			}
			var got, want map[string]any
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want = map[string]any{"id": "Preview", "criteria": []any{"Second", "First"}}
			for key, values := range map[string][]string{"depends": tc.depends, "files": tc.files} {
				items := make([]any, len(values))
				for i, value := range values {
					items[i] = value
				}
				want[key] = items
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("summary = %#v, want %#v", got, want)
			}
		})
	}
}

func TestInspectInvalid(t *testing.T) {
	dir := t.TempDir()
	valid := inspectFixture + "depends: []\n"
	const invalidFile = "cannot read a valid contract, check the YAML schema and unique criterion IDs"
	const invalidArgs = "invalid arguments, see tandem --help"
	for _, tc := range []struct {
		name, contents, message string
		args                    []string
	}{
		{"duplicate", strings.Replace(valid, "id: First", "id: Second", 1), invalidFile, []string{"private.yaml"}},
		{"unknown", valid + "private_key: secret\n", invalidFile, []string{"private.yaml"}},
		{"malformed", "[private_marker", invalidFile, []string{"private.yaml"}},
		{"missing", "", invalidFile, []string{"missing.yaml"}},
		{"no argument", "", invalidArgs, nil},
		{"extra argument", valid, invalidArgs, []string{"private.yaml", "secret"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"inspect"}
			for _, arg := range tc.args {
				args = append(args, filepath.Join(dir, arg))
			}
			if tc.contents != "" {
				if err := os.WriteFile(args[1], []byte(tc.contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var out, stderr bytes.Buffer
			if code := run(context.Background(), args, &out, &stderr); code == 0 || out.Len() != 0 {
				t.Fatalf("exit %d, stdout %q", code, out.String())
			}
			var got map[string]string
			if err := json.Unmarshal(stderr.Bytes(), &got); err != nil || len(got) != 1 || got["error"] != tc.message {
				t.Fatalf("unexpected diagnostic %q", stderr.String())
			}
		})
	}
}
