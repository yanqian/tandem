package gitstore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNestedRoundTrip(t *testing.T) {
	ctx := context.Background()
	r, _, _ := fixture(t)
	r.Workspace = true
	save := func(n, s string) {
		p := filepath.Join(r.Dir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("cli.md", "keep")
	save("cli/cmd/app/main.go", "package main")
	save("cli/go.mod", "module sample/cli\n")
	save("large.md", strings.Repeat("x", 200000))
	command(t, r, "add", ".")
	command(t, r, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-qm", "nested")
	head, err := r.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (Repo{Dir: r.Dir}).Head(ctx); err == nil {
		t.Fatal("implicit opt-in")
	}
	files, err := r.Files(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	files["cli/cmd/app/main.go"] = "package main\nfunc main(){}\n"
	i, err := r.Prepare(ctx, head, files, "nested-1")
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Publish(ctx, i, "", head); err != nil {
		t.Fatal(err)
	}
	if got := command(t, r, "show", i.Commit+":cli/cmd/app/main.go"); got != strings.TrimSpace(files["cli/cmd/app/main.go"]) {
		t.Fatal(got)
	}
	if got, err := r.Head(ctx); err != nil || got != head {
		t.Fatal(got, err)
	}
	for _, n := range []string{"../outside", "a//name", "CLI/cmd/app/y.go", "go.mod/child", "a/.git/HEAD", "a/./file", "cli/cmd/app/MAIN.go"} {
		files[n] = "bad"
		if validateTree(files) == nil {
			t.Fatal(n)
		}
		delete(files, n)
	}
	save("cli/cmd/app/main.go", "altered")
	if _, err := r.Head(ctx); err == nil {
		t.Fatal("missed checkout mutation")
	}
	if err = os.Symlink("cli.md", filepath.Join(r.Dir, "link")); err != nil {
		t.Fatal(err)
	}
	command(t, r, "add", "link")
	command(t, r, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-qm", "link")
	if _, err := r.Files(ctx, command(t, r, "rev-parse", "HEAD")); err == nil {
		t.Fatal("symlink accepted")
	}
}
