package gocheck

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"tandem.local/runtime/internal/gitstore"
	"testing"
)

func TestSelfHostDependencyBoundary(t *testing.T) {
	w := Workspace{Entry: hostEntry, Target: "check"}
	if w.editable(hostCore + "/a.go") {
		t.Fatal("ordinary trusted target acquired core access")
	}
	w.SelfHost = true
	if !w.editable(hostCore+"/a.go") || !w.editable(hostEntry+"/x.go") || w.editable("runtime/internal/gocheck/check.go") {
		t.Fatal("unexpected mutable packages")
	}
	w.Target = "other"
	if w.editable(hostCore + "/a.go") {
		t.Fatal("untrusted recipe")
	}
	trusted, isolated := map[string]bool{}, map[string]bool{}
	listing := "/tree/dependent|sample.test|io tandem.local/runtime/internal/core [sample.test] sync\n/tree/other|independent.test|io"
	if err := isolationMap("/tree", listing, trusted, isolated); err != nil || !trusted["/tree/other"] || !isolated["/tree/dependent"] || isolated["/tree/other"] {
		t.Fatal(err, trusted, isolated)
	}
	if isolationMap("/tree", "/outside|a.test|io", trusted, isolated) == nil {
		t.Fatal("outside accepted")
	}
}

// Opt in with an audited clean checkout, never the developer working tree.
// This test runs the entire nested Makefile without subscription access.
func TestSelfHostIntegratedFull(t *testing.T) {
	repo := os.Getenv("TANDEM_TEST_SELFHOST_CHECKOUT")
	if repo == "" {
		t.Skip("requires a separate trusted clean Tandem checkout")
	}
	ctx := context.Background()
	r := gitstore.Repo{Dir: repo, Workspace: true}
	head, err := r.Head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files, err := r.Files(ctx, head)
	if err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	name := hostCore + "/isolation_control_test.go"
	if _, ok := files[name]; ok {
		t.Fatal("control path occupied")
	}
	files[name] = `package core
import ("testing"; "os")
func TestHostIsolationControl(t *testing.T) {
 if _,err:=os.ReadFile("` + filepath.Join(repo, "go.mod") + `"); err==nil{t.Fatal("checkout visible")}
 if _,err:=os.ReadFile("` + filepath.Join(state, "marker") + `"); err==nil{t.Fatal("private state visible")}
 if err:=os.WriteFile("` + filepath.Join(state, "escaped") + `",[]byte("x"),0600);err==nil{t.Fatal("state writable")}
}`
	if err := os.WriteFile(filepath.Join(state, "marker"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	cliName := hostEntry + "/isolation_cli_test.go"
	if _, ok := files[cliName]; ok {
		t.Fatal("CLI control path occupied")
	}
	files[cliName] = `package main
import("testing";"os";"runtime";"path/filepath";"strings")
func TestCLIIsolationControl(t *testing.T){
 src:=filepath.Join(runtime.GOROOT(),"src","testing")
 if _,err:=os.Stat(src);err!=nil{t.Fatal("standard library metadata unavailable",err)}
 if strings.HasPrefix(src,"/Users/") || strings.HasPrefix(src,"/private/"){
  if _,err:=os.ReadFile(filepath.Join(src,"testing.go"));err==nil{t.Fatal("private toolchain source visible")}
 }
 if _,err:=os.ReadFile("` + filepath.Join(state, "marker") + `");err==nil{t.Fatal("private state visible")}
}`
	w := Workspace{Runner: Runner{Project: repo, State: state}, Entry: hostEntry, Target: "check", SelfHost: true, Base: head, Allow: []string{name, cliName}}
	log, err := w.Run(ctx, files, "")
	if err != nil || !strings.Contains(log, "--- PASS: TestHostIsolationControl") || !strings.Contains(log, "--- PASS: TestCLIIsolationControl") {
		t.Fatal(err, log)
	}
}
