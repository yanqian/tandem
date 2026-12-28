package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Only the input delivery uses a scripted role and controlled candidate logs.
// Regression must build and execute a fresh, real service and HTTP probe from
// the exact receipt while another delivery advances the integration ref.
type regressionService struct{ *scripted }

func (f regressionService) Call(ctx context.Context, raw, spec []byte) ([]byte, []byte, error) {
	var request struct{ Role string }
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, nil, err
	}
	switch request.Role {
	case "plan":
		return encode(plan{Probe: `package main
import ("testing";"net/http";"os")
func TestTandemProbe(t *testing.T){
 t.Run("A",func(t *testing.T){
  res,err:=http.Get(os.Getenv("TANDEM_ORIGIN"))
  if err!=nil{t.Fatal(err)}
  defer res.Body.Close()
  if res.StatusCode!=404{t.Fatal("private-witness")}
 })
}`}), nil, nil
	case "code":
		return encode(proposal{Files: []change{
			{"app.go", `package main
import ("net";"net/http";"fmt")
func Version() string {return "One"}
func main(){
 l,err:=net.Listen("tcp","127.0.0.1:0")
 if err!=nil{panic(err)}
 fmt.Printf("http://%s\n",l.Addr())
 http.Serve(l,http.NotFoundHandler())
}`},
			{"One_test.go", `package main
import "testing"
func TestVersion(t *testing.T){if Version()!="One"{t.Fatal("unexpected revision")}}`},
		}}), nil, nil
	}
	return f.scripted.Call(ctx, raw, spec)
}

func TestRegressionRealSandboxDuringDelivery(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS sandbox required")
	}
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Second)
	defer cancel()
	root := fixture(t)
	e := attach(t, root, &scripted{})
	e.agent = regressionService{&scripted{}}
	first := regressionDeliver(t, e, sample("One"))
	worker, err := Open(e.repo.Dir, e.state)
	must(t, err)
	defer worker.Close()
	worker.agent = &scripted{mode: "forbid"}
	done := make(chan error, 1)
	go func() { done <- worker.RegressionWorker(ctx, true) }()
	for {
		report, err := ReadRegressionStatus(ctx, e.repo.Dir, e.state)
		must(t, err)
		if report.Commits[0].State == "running" {
			break
		}
		select {
		case err := <-done:
			t.Fatal("worker stopped before overlap", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	e.agent = &scripted{}
	next := regressionDeliver(t, e, sample("Two"))
	if err := <-done; err != nil {
		var raw []byte
		_ = worker.db.QueryRow("SELECT body FROM regression_attempts ORDER BY seq DESC LIMIT 1").Scan(&raw)
		t.Fatalf("%v: %s", err, raw)
	}
	must(t, worker.ReleaseCheck(ctx, first))
	if worker.ReleaseCheck(ctx, next) == nil {
		t.Fatal("new revision borrowed older Full")
	}
	if _, err := os.Stat(filepath.Join(e.state, "go-build")); !os.IsNotExist(err) {
		t.Fatal("regression used foreground cache")
	}
	dirs, err := filepath.Glob(filepath.Join(e.state, ".regression-*"))
	must(t, err)
	if len(dirs) != 0 {
		t.Fatal("temporary regression cache leaked")
	}
}
