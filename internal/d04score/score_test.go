package d04score

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sample(t *testing.T) []byte {
	t.Helper()
	data, err := json.Marshal(Suite{Version: 1, Checks: []Check{
		{"a", []string{"AC01", "AC02", "AC03", "AC04", "AC05"}, "", 200, json.RawMessage(`{"total":0,"items":[]}`)},
		{"b", []string{"AC06", "AC07"}, "page=x", 400, json.RawMessage(`{"error":"invalid_query"}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestHTTPScore(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"order", `{ "items": [], "total": 0 }`, Pass},
		{"missing", `{"items":[]}`, Reject},
		{"null", `{"items":null,"total":0}`, Reject},
		{"wrong type", `{"items":[],"total":"0"}`, Reject},
		{"duplicate", `{"items":[],"total":1,"total":0}`, Reject},
		{"trailing", `{"items":[],"total":0}{}`, Reject},
		{"over limit", strings.Repeat("x", maxBody+1), Inconclusive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/products" {
					t.Errorf("bad request %s", r.RequestURI)
				}
				switch r.URL.RawQuery {
				case "":
					fmt.Fprint(w, tc.body)
				case "page=x":
					w.WriteHeader(400)
					fmt.Fprint(w, `{"error":"invalid_query"}`)
				default:
					t.Errorf("unexpected query %q", r.URL.RawQuery)
				}
			}))
			defer server.Close()
			got, err := Score(context.Background(), server.URL, sample(t))
			if err != nil || got.Verdict != tc.want || len(got.Observations) != 2 || got.Observations[1].Result != "match" || len(got.SuiteSHA256) != 64 {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

func TestMissingObservations(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			panic(http.ErrAbortHandler)
		}
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer s.Close()
	report, err := Score(context.Background(), s.URL, sample(t))
	if err != nil || report.Verdict != Reject || report.Observations[0].Status != 302 || report.Observations[1].Result != "unavailable" {
		t.Fatalf("outage masked mismatch: %+v %v", report, err)
	}
	s.Close()
	report, err = Score(context.Background(), s.URL, sample(t))
	if err != nil || report.Verdict != Inconclusive {
		t.Fatalf("unobserved: %+v %v", report, err)
	}
}

func TestInvalidInputs(t *testing.T) {
	raw := string(sample(t))
	for _, bad := range []string{"{}", raw + "{}", strings.Replace(raw, "AC07", "AC01", 1), strings.Replace(raw, `"b"`, `"a"`, 1), strings.Replace(raw, `"total":0`, `"total":-1`, 1), strings.Replace(raw, "400", "403", 1), strings.Replace(raw, "version", "other", 1)} {
		if _, _, err := parse([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	for _, origin := range []string{"https://127.0.0.1:123", "http://localhost:80", "http://127.0.0.1:0", "http://127.0.0.1:9090/path", "http://u@127.0.0.1:1", "http://127.0.0.1:99999"} {
		if _, err := Score(context.Background(), origin, sample(t)); err == nil {
			t.Fatalf("accepted %s", origin)
		}
	}
}
