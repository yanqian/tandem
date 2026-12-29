package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tandem.local/runtime/internal/core"
)

func TestOnboarding(t *testing.T) {
	for _, mode := range []string{"nested", "root", "http"} {
		t.Run(mode, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			dir := t.TempDir()
			git := func(args ...string) {
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
				if b, err := cmd.CombinedOutput(); err != nil {
					t.Fatal(err, string(b))
				}
			}
			put := func(name, src string) {
				p := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(src), 0600); err != nil {
					t.Fatal(err)
				}
			}
			entry := "."
			if mode == "nested" {
				entry = "cmd/app"
				put("helper/main.go", "package main\nfunc main(){}\n")
			}
			put("go.mod", "module sample.local/app\n\ngo 1.23\n")
			put(filepath.Join(entry, "main.go"), "package main\nfunc main(){} // private_marker\n")
			put(filepath.Join(entry, "old_test.go"), "package main\nimport \"testing\"\nfunc TestOld(t *testing.T){}\n")
			git("init", "-q")
			commit := func() {
				git("add", ".")
				git("-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-qm", "fixture")
			}
			commit()
			_, state, err := core.Locations(dir)
			if err != nil {
				t.Fatal(err)
			}
			invoke := func(ok bool, args ...string) onboarding {
				t.Helper()
				var stdout, stderr bytes.Buffer
				code := run(context.Background(), append([]string{"--project", dir, "onboard"}, args...), &stdout, &stderr)
				var report onboarding
				if strings.Contains(stdout.String()+stderr.String(), "private_marker") || strings.Contains(stdout.String()+stderr.String(), dir) {
					t.Fatal("disclosed input")
				}
				if ok {
					if code != 0 || stderr.Len() != 0 || json.Unmarshal(stdout.Bytes(), &report) != nil {
						t.Fatal(args, code, stderr.String())
					}
				} else if code == 0 || stdout.Len() != 0 || !json.Valid(stderr.Bytes()) {
					t.Fatal("accepted", args)
				}
				return report
			}
			scan := invoke(true)
			if !slices.Contains(scan.Commands, entry) || scan.Registered || scan.Confirmation != "" || mode == "nested" && !slices.Equal(scan.Commands, []string{"cmd/app", "helper"}) {
				t.Fatal(scan)
			}
			flags := []string{"--cli", entry}
			if mode == "http" {
				flags = []string{"--http"}

			}
			args := append(flags, "--local-edits", "--allow", filepath.Join(entry, "main.go"), "--allow", filepath.Join(entry, "new_test.go"))
			invoke(false, append(slices.Clone(args), "--allow", filepath.Join(entry, "old_test.go"))...)
			invoke(false, "--cli", entry, "--http")
			invoke(false, "--cli", "missing")
			invoke(false, append(slices.Clone(args), "--allow", "../bad.go")...)
			preview := invoke(true, args...)
			if len(preview.Confirmation) != 64 || preview.Registered || !preview.Local || preview.Model != "gpt-6.2-astra" {
				t.Fatal(preview)
			}
			confirm := append(slices.Clone(args), "--confirm", preview.Confirmation)
			invoke(false, append(slices.Clone(confirm), "--model", "other")...)
			invoke(false, append(slices.Clone(confirm), "--allow", "other.go")...)
			put("README.md", "dirty")
			invoke(false, confirm...)
			commit()
			invoke(false, confirm...)
			if _, err := os.Lstat(state); !os.IsNotExist(err) {
				t.Fatal("preview wrote state")
			}
			next := invoke(true, args...)
			confirm[len(confirm)-1] = next.Confirmation
			if !invoke(true, confirm...).Registered {
				t.Fatal("not registered")
			}
			invoke(false, confirm...)
			data, err := os.ReadFile(filepath.Join(state, "config.yaml"))
			if err != nil || !bytes.Contains(data, []byte("local_edits: true")) || mode != "http" && !bytes.Contains(data, []byte(next.Head)) {
				t.Fatal("wrong enrollment", err)
			}
			var out, diag bytes.Buffer
			if run(context.Background(), []string{"--project", dir, "queue"}, &out, &diag) != 0 || !strings.Contains(out.String(), `"total":0`) {
				t.Fatal("no journal", diag.String())
			}
		})
	}
}
