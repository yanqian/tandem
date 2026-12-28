package gocheck

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestReal(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires macOS")
	}
	r := Runner{Project: t.TempDir(), State: t.TempDir()}
	files := map[string]string{
		"go.mod":    "module example.org/sample\n\ngo 1.23\n",
		"sample.go": "package sample\nfunc Value()int{return 42}",
		"base_test.go": `package sample
import ("testing"; "net/http"; "net/http/httptest")
func TestValue(t *testing.T){
 if Value()!=42{t.Fatal("wrong value")}
 s:=httptest.NewServer(http.NotFoundHandler());defer s.Close()
 res,err:=s.Client().Get(s.URL)
 if err!=nil{t.Fatal(err)}
 res.Body.Close()
 if res.StatusCode!=404{t.Fatal("wrong status")}
}`}
	for n, data := range files {
		if err := os.WriteFile(r.Project+"/"+n, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if err := r.Check(ctx); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TANDEM_SECRET", "hidden")
	files["isolation_test.go"] = fmt.Sprintf(`package sample
import("testing";"os")
func TestIsolation(t *testing.T){
 if os.Getenv("TANDEM_SECRET")!=""{t.Fatal("env escaped")}
 for _,p:=range []string{%q,%q,%q}{
  if _,err:=os.ReadDir(p);!os.IsPermission(err){t.Fatalf("read %%s: %%v",p,err)}
  if err:=os.WriteFile(p+"/unexpected",nil,0600);!os.IsPermission(err){t.Fatalf("write %%s: %%v",p,err)}
 }
}`, r.Project, r.State, t.TempDir())
	// D04 exposed more than 64 KiB of genuine subtest output. Keep every
	// byte and the final status, including any failure at the tail.
	files["long_test.go"] = `package sample
import ("testing"; "strings")
func TestDetailed(t *testing.T){ t.Log(strings.Repeat("events",16384)); t.Log("last event") }`
	if log, err := r.Run(ctx, files, ""); err != nil || len(log) < 96<<10 || !strings.Contains(log, "last event") {
		t.Fatalf("%v\n%s", err, log)
	}
	files["sample.go"] = "package sample\nfunc Value()int{return 8}"
	if log, err := r.Run(ctx, files, ""); !errors.Is(err, ErrTestFailure) || !strings.Contains(log, "wrong value") || !strings.HasSuffix(log, "FAIL\n") {
		t.Fatalf("%v\n%s", err, log)
	}
	delete(files, "base_test.go")
	if _, err := r.Run(ctx, files, ""); err == nil || !strings.Contains(err.Error(), "base_test.go") {
		t.Fatal(err)
	}
}

// Share TestHTTP's real Go build cache and candidate. Compiling a private
// suite must neither run it nor resolve symbols from that candidate.
func checkProbeCompilation(t *testing.T, r Runner) {
	ctx := context.Background()
	source := func(extra, body string) string {
		return "package main\nimport (\n\t\"testing\"\n" + extra +
			")\nfunc TestTandemProbe(t *testing.T){\n\tt.Run(\"A\",func(t *testing.T){\n\t\t" +
			body + "\n\t})\n}\n"
	}
	const command = "$ go test -c -vet=off -o check.test .\n"
	const header = "# tandem.local/probe [tandem.local/probe.test]\n"
	const unused = "./tandem_probe_test.go:4:2: \"strings\" imported and not used\n"
	const extra = "\t\"strings\"\n"
	valid := source("", "t.Fatal(\"should not execute\")")
	if log, err := r.CompileProbe(ctx, valid); err != nil || log != command || ProbeCompileCommand != command {
		t.Fatalf("compile-only: %v\n%s", err, log)
	}
	for _, tc := range []struct{ probe, diagnostics string }{
		{source(extra, ""), unused},
		{source("", "_ = strings.TrimSpace(\"x\")"), "./tandem_probe_test.go:7:7: undefined: strings\n"},
		{source(extra, "_ = http.MethodPost"), unused + "./tandem_probe_test.go:8:7: undefined: http\n"},
		{source("", "main()"), "./tandem_probe_test.go:7:3: undefined: main\n"},
	} {
		log, err := r.CompileProbe(ctx, tc.probe)
		var exit *exec.ExitError
		if !errors.Is(err, ErrProbeCompile) || !errors.As(err, &exit) || exit.ExitCode() != 1 || log != command+header+tc.diagnostics {
			t.Fatalf("expected %q, got %v\n%s", tc.diagnostics, err, log)
		}
	}
	for _, invalid := range []string{
		"", "package main", valid + "\nfunc TestMain(){}", "//go:build ignore\n" + valid,
		source("\t\"os/exec\"\n", "_ = exec.Command"), valid + strings.Repeat(" ", 128<<10),
	} {
		if log, err := r.CompileProbe(ctx, invalid); err == nil || errors.Is(err, ErrProbeCompile) || log != "" {
			t.Fatalf("inspection failed to stop compiler: %v\n%s", err, log)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.CompileProbe(canceled, valid); !errors.Is(err, context.Canceled) || errors.Is(err, ErrProbeCompile) {
		t.Fatalf("canceled: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := r.CompileProbe(ctx, valid); !errors.Is(err, exec.ErrNotFound) || errors.Is(err, ErrProbeCompile) {
		t.Fatalf("missing tool: %v", err)
	}
}

func TestHTTP(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires macOS")
	}
	r := Runner{Project: t.TempDir(), State: t.TempDir()}
	ctx := context.Background()
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	files := map[string]string{
		"go.mod": "module example.org/sample\n\ngo 1.23\n",
		"sample.go": `package main
import ("fmt";"net";"net/http";"os";"errors")
func main(){
 if os.Getenv("TANDEM_ORIGIN")!=""{panic("shared environment")}
 if _,err:=net.Dial("tcp","OTHER");!errors.Is(err,os.ErrPermission){panic("service outbound allowed")}
 l,err:=net.Listen("tcp","127.0.0.1:0")
 if err!=nil{panic(err)}
 fmt.Printf("http://%s\n",l.Addr())
 http.Serve(l,http.NotFoundHandler())
}`,
		"base_test.go": `package main
import "testing"
func TestValue(t *testing.T){t.Fatal("not part of probe")}`}
	files["sample.go"] = strings.ReplaceAll(files["sample.go"], "OTHER", other.Addr().String())
	for n, data := range files {
		if err := os.WriteFile(r.Project+"/"+n, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("CompileProbe", func(t *testing.T) { checkProbeCompilation(t, r) })
	// CompileProbe mutates PATH inside its own subtest. Wait for its cleanup.
	t.Parallel()
	probe := `package main
import ("testing";"net/http";"os";"errors";"net")
func TestTandemProbe(t *testing.T){t.Run("A1",func(t *testing.T){
 if _,err:=net.Dial("tcp","OTHER");!errors.Is(err,os.ErrPermission){t.Fatal("probe opened unrelated local socket",err)}
 res,err:=http.Get(os.Getenv("TANDEM_ORIGIN"))
 if err!=nil{t.Fatal(err)}
 defer res.Body.Close()
 if res.StatusCode!=404{t.Fatal("probe")}
})}`
	probe = strings.ReplaceAll(probe, "OTHER", other.Addr().String())
	if log, err := r.Run(ctx, files, probe); err != nil || strings.Contains(log, "TestValue") || strings.Contains(log, "go vet") || !strings.Contains(log, "--- PASS: TestTandemProbe/A1") {
		t.Fatalf("%v\n%s", err, log)
	}
	if log, err := r.Run(ctx, files, strings.Replace(probe, "!=404", "!=200", 1)); !errors.Is(err, ErrTestFailure) || !strings.HasSuffix(log, "FAIL\n") {
		t.Fatalf("%v\n%s", err, log)
	}
	if log, err := r.Run(ctx, files, strings.Replace(probe, "if res.", "t.Skip();if res.", 1)); err == nil || errors.Is(err, ErrTestFailure) || !strings.Contains(log, "SKIP") {
		t.Fatalf("%v\n%s", err, log)
	}
	// A successful parent and realistic printed lines cannot stand in for
	// a declared but unreachable criterion. Go also numbers loop duplicates.
	for _, tc := range []struct{ body, reason string }{
		{`if false { t.Run("A1",func(t *testing.T){}) };fmt.Println("=== RUN   TestTandemProbe/A1");fmt.Println("--- PASS: TestTandemProbe/A1 (0.00s)")`, "unframed"},
		{`if false { t.Run("A1",func(t *testing.T){}) };fmt.Println("nothing ran")`, "missing pass"},
		{`for i:=0;i<2;i++ {t.Run("A1",func(t *testing.T){fmt.Println("again")})}`, "duplicate run"},
		{`for _,id:=range []string{"x","y"}{t.Run(id,func(t *testing.T){fmt.Println("extra")})};t.Run("A1",func(t *testing.T){t.Run("nested",func(t *testing.T){})})`, ""},
		{`fmt.Println("supplement")`, ""},
	} {
		src := `package main
import ("testing";"fmt")
func TestTandemProbe(t *testing.T){` + tc.body + `}`
		log, err := r.RunHTTP(ctx, files, src)
		if tc.reason == "" && err != nil || tc.reason != "" && (err == nil || !strings.Contains(err.Error(), tc.reason)) {
			t.Fatalf("%s: %v\n%s", tc.body, err, log)
		}
	}
	// A probe reporting a mismatch after the server has gone away cannot
	// establish a reliable counterexample. Close the listener before replying.
	files["sample.go"] = `package main
import ("fmt";"net";"net/http";"time")
func main(){
 l,_:=net.Listen("tcp","127.0.0.1:0")
 fmt.Printf("http://%s\n",l.Addr())
 http.Serve(l,http.HandlerFunc(func(w http.ResponseWriter,_ *http.Request){
  l.Close()
  w.WriteHeader(200)
 }))
 time.Sleep(time.Minute)
}`
	if log, err := r.Run(ctx, files, probe); err == nil || errors.Is(err, ErrTestFailure) || !strings.Contains(err.Error(), "does not own") || !strings.HasSuffix(log, "FAIL\n") {
		t.Fatalf("%v\n%s", err, log)
	}
	files["sample.go"] = `package main
func main(){}`
	if _, err := r.Run(ctx, files, probe); err == nil {
		t.Fatal("missing origin accepted")
	}
	files["sample.go"] = fmt.Sprintf(`package main
import ("fmt";"time")
func main(){fmt.Println("http://%s");time.Sleep(time.Minute)}`, other.Addr())
	if _, err := r.Run(ctx, files, probe); err == nil || !strings.Contains(err.Error(), "does not own") {
		t.Fatal(err)
	}
}

func TestUnsafe(t *testing.T) {
	for _, decl := range []string{`import "unsafe"`, `import "nonstdlib"`, `import "example.org/other"`, `import "os/exec"`, "func TestMain(){}", "func init(){}", "//go:embed x\nvar x string", "var x=run()", `import "os";func f(){os.Exit(0)}`} {
		if err := inspect("x.go", "package x\n"+decl, map[string]bool{}); err == nil {
			t.Error(decl)
		}
	}
}

func TestIncompleteEvidence(t *testing.T) {
	for _, log := range []string{
		"=== RUN   TestA\n--- PASS: TestA (0.00s)\n\x16PASS\n",
		"\x16=== RUN   TestA\n\x16PASS\n",
		"\x16=== RUN   TestA\nprint\x16--- SKIP: TestA/sub (0.00s)\n\x16--- PASS: TestA (0.00s)\n\x16PASS\n",
	} {
		if err := verify(log, map[string]bool{"TestA": true}); err == nil {
			t.Fatalf("accepted %q", log)
		}
	}
	var o output
	_, _ = o.Write(make([]byte, maxLog+1))
	if !o.overflow || o.data.Len() != maxLog {
		t.Fatal("output cap unenforced")
	}
}

func TestProbeCriteria(t *testing.T) {
	const head = `package main
import "testing"
func TestTandemProbe(root *testing.T){`
	tests := map[string]bool{}
	src := head + `if false{root.Run("A1",func(root *testing.T){root.Run("nested",nil)})}
 root.Run("A2",func(child *testing.T){child.Run("ignored",nil)})
 other.Run("other",nil)
 for _,id:=range ids{root.Run(id,nil)}
 }`
	if err := inspect(probeFile, src, tests); err != nil || len(tests) != 3 || !tests[probeName] || !tests[probeName+"/A1"] || !tests[probeName+"/A2"] {
		t.Fatalf("%v %v", tests, err)
	}
	if err := inspect(probeFile, head+`root.Run("A1",nil);root.Run("A1",nil)}`, map[string]bool{}); err == nil {
		t.Fatal("repeated declared ID")
	}
	const parent = "\x16=== RUN   TestTandemProbe\n"
	const end = "\x16--- PASS: TestTandemProbe (0.00s)\n\x16=== NAME  \n\x16PASS\n"
	const run = "\x16=== RUN   TestTandemProbe/A1\n"
	const pass = "\x16--- PASS: TestTandemProbe/A1 (0.00s)\n"
	body := run + pass + strings.ReplaceAll(run+pass, "A1", "A2")
	if err := verify(parent+body+end, tests); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{run, pass, run + body, body + pass, strings.Replace(body, run, "", 1), strings.Replace(body, pass, "", 1), strings.Replace(body, "\x16--- PASS", "--- PASS", 1)} {
		if err := verify(parent+bad+end, tests); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
