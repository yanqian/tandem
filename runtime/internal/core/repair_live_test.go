//go:build darwin

package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This test-only adapter supplies a known defective first candidate. Its
// absence of provider events is deliberate. All other calls use Codex.
type seededD04 struct {
	subscription
	initial, repairs int
}

func (d *seededD04) Call(ctx context.Context, request, spec []byte) ([]byte, []byte, error) {
	var message struct {
		Role      string
		Materials struct{ Base map[string]string }
	}
	if err := json.Unmarshal(request, &message); err != nil {
		return nil, nil, err
	}
	if message.Role == "code" {
		d.initial++
		src := strings.Replace(message.Materials.Base["catalog.go"], "return items, nil", `if q.Get("page_size")=="1" && len(items)>0 {return items[:1],nil}
  return items,nil`, 1)
		test := `package main
import ("net/url";"testing")
func TestOneItem(t *testing.T){
 got,err:=paginate(url.Values{"page_size":{"1"}},[]Product{{ID:1},{ID:2}})
 if err!=nil || len(got)!=1 || got[0].ID!=1 { t.Fatal(got,err) }
}`
		return encode(proposal{[]change{{"catalog.go", src}, {"pagination_test.go", test}}}), nil, nil
	}
	if strings.HasPrefix(message.Role, "repair.") {
		if bytes.Contains(request, []byte("TestTandemProbe")) || bytes.Contains(request, []byte("TANDEM_ORIGIN")) {
			return nil, nil, errors.New("probe leaked")
		}
		d.repairs++
	}
	return d.subscription.Call(ctx, request, spec)
}

// Run only with a new private copy of the frozen benchmark, never a user
// checkout. No injection option exists in the worker or CLI.
func TestLiveD04Repair(t *testing.T) {
	dir := os.Getenv("TANDEM_M3_LIVE")
	if dir == "" {
		t.Skip("opt in with an isolated D04 directory and subscription")
	}
	home, err := os.UserHomeDir()
	must(t, err)
	root := filepath.Join(home, ".local/share/tandem/m3")
	must(t, privateDir(dir))
	if filepath.Dir(dir) != root || !strings.HasPrefix(filepath.Base(dir), "d04.") {
		t.Fatal("require dedicated private trial directory")
	}
	project, state, err := Locations(filepath.Join(dir, "catalog"))
	must(t, err)
	if project != filepath.Join(dir, "catalog") || git(t, project, "rev-parse", "HEAD") != "6cdf9f4430a3fc90d94421a513117e5fd56323ab" ||
		git(t, project, "status", "--porcelain") != "" || git(t, project, "for-each-ref", "refs/tandem") != "" {
		t.Fatal("unexpected baseline")
	}
	const contract = "../../examples/d04.yaml"
	src, err := os.ReadFile(contract)
	must(t, err)
	if hash(src) != "0a36c89a54d7d7c3a17b652d124ca358a90a32cdb8ae08044a5ea12278f824c6" {
		t.Fatal("benchmark contract changed")
	}
	c, err := LoadContract(contract)
	must(t, err)
	must(t, Init(project, state, "gpt-6-astra", []string{"catalog.go", "pagination_test.go"}))
	e, err := Open(project, state)
	must(t, err)
	defer e.Close()
	e.KeepAwake = true
	driver := &seededD04{subscription: e.agent}
	e.agent = driver
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Second)
	defer cancel()
	must(t, e.Doctor(ctx))
	must(t, e.Add(ctx, c, 0))
	err = e.Work(ctx, true)
	jobs, lookup := e.Status()
	must(t, lookup)
	t.Logf("status=%+v, seeded=%d, repair calls=%d", jobs, driver.initial, driver.repairs)
	must(t, err)
	if len(jobs) != 1 || jobs[0].State != "delivered" || driver.initial != 1 || driver.repairs < 1 || count(t, e, "SELECT count(*) FROM receipts") != 1 {
		t.Fatal("no confirmed repair")
	}
	must(t, e.Verify(ctx))
	if count(t, e, "SELECT count(*) FROM results WHERE step='private' AND substr(value,1,1)=x'00'") != 1 {
		t.Fatal("seeded defect not observed independently")
	}
}
