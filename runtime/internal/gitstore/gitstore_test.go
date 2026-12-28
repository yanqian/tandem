package gitstore

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func command(t *testing.T, r Repo, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.Dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, r Repo, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.Dir, name), []byte(data), 0700); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (Repo, string, Intent) {
	t.Helper()
	ctx := context.Background()
	r := Repo{Dir: t.TempDir()}
	command(t, r, "init", "-q")
	if err := os.WriteFile(filepath.Join(r.Dir, "go.mod"), []byte("module example.org/small\n"), 0644); err != nil {
		t.Fatal(err)
	}
	command(t, r, "add", "go.mod")
	command(t, r, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-qm", "baseline")
	head, err := r.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files, err := r.Files(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	files["main.go"] = "package main\nfunc main() {}\n"
	intent, err := r.Prepare(ctx, head, files, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	return r, head, intent
}

func TestReplay(t *testing.T) {
	ctx := context.Background()
	r, head, i := fixture(t)
	before := command(t, r, "hash-object", ".git/index")
	if tip, err := r.Tip(ctx); err != nil || tip != "" {
		t.Fatal(tip, err)
	}
	write(t, r, ".git/hooks/reference-transaction", "#!/bin/sh\nexit 1\n")
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "irrelevant"))
	t.Setenv("GIT_INDEX_FILE", "wrong")
	t.Setenv("GIT_AUTHOR_NAME", "inherited")
	if err := r.Publish(ctx, i, "", head); err != nil {
		t.Fatal(err)
	}
	// Simulate losing the acknowledgement after update-ref and restarting.
	r = Repo{Dir: r.Dir}
	if err := r.Publish(ctx, i, "", head); err != nil {
		t.Fatal(err)
	}
	if tip, err := r.Tip(ctx); err != nil || tip != i.Commit {
		t.Fatal(tip, err)
	}
	if got := command(t, r, "show", "-s", "--format=%an %P %s", i.Commit); got != "Tandem "+head+" Tandem delivery run-1" {
		t.Fatal(got)
	}
	files, err := r.Files(ctx, i.Commit)
	if err != nil || files["main.go"] != "package main\nfunc main() {}\n" {
		t.Fatal(files, err)
	}
	delete(files, "main.go")
	files["README.md"] = "hello\n"
	next, err := r.Prepare(ctx, i.Commit, files, "run-2")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Publish(ctx, next, i.Commit, head); err != nil {
		t.Fatal(err)
	}
	if err := r.Publish(ctx, i, "", head); err == nil {
		t.Fatal("replaced a later publication")
	}
	if tip, err := r.Tip(ctx); err != nil || tip != next.Commit {
		t.Fatal(tip, err)
	}
	if got, err := r.Head(ctx); err != nil || got != head {
		t.Fatal(got, err)
	}
	if after := command(t, r, "hash-object", ".git/index"); before != after {
		t.Fatal("index changed")
	}
}

func TestRejectDrift(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []string{"diverged", "symbolic", "dirty", "staged", "head", "tree", "parent", "merge", "replace"} {
		t.Run(tc, func(t *testing.T) {
			r, head, i := fixture(t)
			switch tc {
			case "diverged":
				command(t, r, "update-ref", delivered, head)
			case "symbolic":
				command(t, r, "symbolic-ref", delivered, command(t, r, "symbolic-ref", "HEAD"))
			case "dirty":
				command(t, r, "update-index", "--assume-unchanged", "go.mod")
				write(t, r, "go.mod", "module example.org/other\n")
			case "staged":
				command(t, r, "rm", "--cached", "go.mod")
			case "head":
				command(t, r, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "--allow-empty", "-qm", "moved")
			case "tree":
				i.Tree = command(t, r, "rev-parse", "HEAD^{tree}")
			case "parent":
				i.Base = i.Commit
			case "merge":
				i.Commit = command(t, r, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit-tree", i.Tree, "-p", head, "-p", i.Commit, "-m", "merge")
			case "replace":
				command(t, r, "replace", head, i.Commit)
				i.Commit = head
			}
			before := command(t, r, "show-ref")
			if err := r.Publish(ctx, i, "", head); err == nil {
				t.Fatal("accepted divergence")
			}
			if after := command(t, r, "show-ref"); before != after {
				t.Fatal("modified refs")
			}
		})
	}
}

func TestSnapshotLimits(t *testing.T) {
	ctx := context.Background()
	r, head, _ := fixture(t)
	for _, name := range []string{"../x", ".git", "X/y", "-a", "a\x00b", "GO.MOD"} {
		if _, err := r.Prepare(ctx, head, map[string]string{"go.mod": "", name: "x"}, "run"); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	for _, data := range []string{"a\x00b", "\xff", strings.Repeat("x", maxBytes+1)} {
		if _, err := r.Prepare(ctx, head, map[string]string{"go.mod": data}, "run"); err == nil {
			t.Fatal("accepted invalid text")
		}
	}
	if _, err := r.Files(ctx, "--help"); err == nil {
		t.Fatal("accepted object expression")
	}
	if err := os.Symlink("go.mod", filepath.Join(r.Dir, "link")); err != nil {
		t.Fatal(err)
	}
	command(t, r, "add", "link")
	command(t, r, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-qm", "symlink")
	if _, err := r.Files(ctx, command(t, r, "rev-parse", "HEAD")); err == nil {
		t.Fatal("accepted symlink")
	}
}
