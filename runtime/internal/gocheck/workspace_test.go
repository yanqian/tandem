package gocheck

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"tandem.local/runtime/internal/gitstore"
)

func TestWorkspaceCLI(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("macOS sandbox")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "cli")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "PATH=/usr/bin:/bin"}
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	for name, text := range map[string]string{"go.mod": "module sample.local/main\n\ngo 1.23\n", "main.go": "package main\n", "cli/go.mod": "module sample.local/tool\n\ngo 1.23\n", "cli/main.go": "package main\nfunc main(){}\n", "cli/old_test.go": "package main\nimport \"testing\"\nfunc TestOld(t *testing.T){}\n", "Makefile": "check:\n\t@true\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("-c", "user.name=Sample", "-c", "user.email=test@localhost", "commit", "-qm", "project")
	ctx := context.Background()
	w := Workspace{Runner: Runner{Project: root, State: t.TempDir()}, Entry: "cli", Base: git("rev-parse", "HEAD"), Allow: []string{"cli/main.go", "cli/new_test.go"}}
	files, err := (gitstore.Repo{Dir: root, Workspace: true}).Files(ctx, w.Base)
	if err != nil {
		t.Fatal(err)
	}
	files["cli/main.go"] = `package main
import("fmt";"os")
func main(){b,err:=os.ReadFile(os.Args[1]);if err!=nil{os.Exit(7)};fmt.Print(string(b))}`
	files["cli/new_test.go"] = `package main
import("os";"testing")
func TestNew(t *testing.T){ if _,err:=os.ReadFile("` + root + `/go.mod");err==nil{t.Fatal("read project")}; if err:=os.WriteFile(t.TempDir()+"/ok",[]byte("ok"),0600);err!=nil{t.Fatal(err)} }`
	if log, err := w.Run(ctx, files, ""); err != nil || !strings.Contains(log, "--- PASS: TestOld") {
		t.Fatal(log, err)
	}
	private := `package main
import("os";"testing";"net/http";"strings";"encoding/json")
func TestTandemProbe(t *testing.T){
 t.Run("Read",func(t *testing.T){
  for _,p:=range []struct{arg string;exit int;stdout string}{{"@input",0,"abc"},{"` + root + `/go.mod",7,""}}{
   res,err:=http.Post(os.Getenv("TANDEM_ORIGIN"),"application/json",strings.NewReader("{\"args\":[\""+p.arg+"\"],\"input\":\"abc\"}"))
   if err!=nil{t.Fatal(err)}
   var r struct{Exit int; Stdout string}
   if err=json.NewDecoder(res.Body).Decode(&r);err!=nil||r.Exit!=p.exit||r.Stdout!=p.stdout{t.Fatalf("%+v %v",r,err)}
   res.Body.Close()
  }
 })
}`
	if log, err := w.Run(ctx, files, private); err != nil || !strings.Contains(log, "--- PASS: TestTandemProbe/Read") {
		t.Fatal(log, err)
	}
	linked := `package main
import("testing";"strings";"net/http";"os";"encoding/json")
func TestTandemProbe(t *testing.T){
 t.Run("Read",func(t *testing.T){
  r,err:=http.Post(os.Getenv("TANDEM_ORIGIN")+"/sequence","application/json",strings.NewReader("{\"steps\":[{\"args\":[\"@input\"],\"input\":\"abc\"},{\"args\":[\"/unreadable\"],\"from\":1},{\"args\":[\"@input\"],\"from\":1}]}"))
  if err!=nil{t.Fatal(err)}
  defer r.Body.Close()
  var got []struct{Exit int; Stdout,Stderr string}
  if r.StatusCode!=200 || json.NewDecoder(r.Body).Decode(&got)!=nil || len(got)!=3 {t.Fatal("invalid sequence")}
  for i,v:=range got{if v.Stderr!="" || i==1 && (v.Exit!=7 || v.Stdout!="") || i!=1 && (v.Exit!=0 || v.Stdout!="abc"){t.Fatal("wrong step")}}
 })
}`
	if log, err := w.Run(ctx, files, linked); err != nil || !HasSequence(log) {
		t.Fatal(log, err)
	}
	if log, err := w.Run(ctx, files, strings.Replace(linked, `v.Exit!=7`, `v.Exit!=0`, 1)); err != ErrTestFailure || !HasSequence(log) {
		t.Fatal("missed intermediate failure", log, err)
	}
	if _, err := w.Run(ctx, files, strings.ReplaceAll(linked, `\"from\":1`, `\"from\":9`)); err == nil || err == ErrTestFailure {
		t.Fatal("invalid bridge request classified as product result")
	}
	w.Target = "check"
	if _, err = w.Run(ctx, files, ""); err == nil {
		t.Fatal("empty Make target replaced Full")
	}
	files["cli/old_test.go"] = ""
	if _, err = w.Run(ctx, files, ""); err == nil {
		t.Fatal("baseline mutation accepted")
	}
}

func TestObservedRegressionExactName(t *testing.T) {
	log := "=== RUN   TestStation\n--- PASS: TestStation (0.01s)\n--- SKIP: TestStationControllerHost (0.01s)\n"
	if !observedRegression(log, "TestStation") || observedRegression(log, "TestStat") || observedRegression(log+"--- SKIP: TestStation/sub (0.01s)\n", "TestStation") || observedRegression(log+"--- SKIP: TestStation (0.00s)\n", "TestStation") {
		t.Fatal("incorrect skip scope")
	}
}
