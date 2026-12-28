package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func collect(t *testing.T, origin, input string) []observation {
	t.Helper()
	var output strings.Builder
	if err := run(context.Background(), []string{"-origin", origin}, strings.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	var got []observation
	if err := json.Unmarshal([]byte(output.String()), &got); err != nil {
		t.Fatal(err)
	}
	var records []map[string]any
	if err := json.Unmarshal([]byte(output.String()), &records); err != nil {
		t.Fatal(err)
	}
	for _, m := range records {
		if len(m) != 4 || m["query"] == nil || m["body"] == nil || m["error"] == nil || m["status"] == nil {
			t.Fatalf("missing or extra fields: %v", m)
		}
	}
	return got
}

func TestRawRequests(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("got method %s", r.Method)
		}
		switch r.RequestURI {
		case "/products":
			io.WriteString(w, "商品\n")
		case "/products?page=%31&page=2":
			w.WriteHeader(400)
			io.WriteString(w, "raw")
		case "/products?redir":
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(302)
			io.WriteString(w, "redirect")
		default:
			t.Errorf("unexpected path %q", r.RequestURI)
		}
	}))
	defer srv.Close()
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	got := collect(t, srv.URL, `["","page=%31&page=2","redir"]`)
	want := []observation{{"", 200, "商品\n", ""}, {"page=%31&page=2", 400, "raw", ""}, {"redir", 302, "redirect", ""}}
	if !reflect.DeepEqual(got, want) || calls.Load() != 3 {
		t.Fatalf("got %+v (%d calls)", got, calls.Load())
	}
	srv.Close()
	got = collect(t, srv.URL, `["","page=1"]`)
	want = []observation{{"", 0, "", "unavailable"}, {"page=1", 0, "", "unavailable"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stopped server: %+v", got)
	}
}

func TestPartialResponses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RawQuery {
		case "large":
			io.WriteString(w, strings.Repeat("x", maxBody+1))
		case "utf8":
			w.Write([]byte{0xff})
		case "short":
			w.Header().Set("Content-Length", "12")
			w.WriteHeader(500)
			io.WriteString(w, "partial")
		case "limit":
			io.WriteString(w, strings.Repeat("x", maxBody))
		}
	}))
	defer srv.Close()
	got := collect(t, srv.URL, `["large","utf8","short","limit"]`)
	want := []observation{{"large", 200, "", "unavailable"}, {"utf8", 200, "", "unavailable"}, {"short", 500, "", "unavailable"}, {"limit", 200, strings.Repeat("x", maxBody), ""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("partial body, invalid UTF-8 or boundary handling")
	}
}

func TestValidation(t *testing.T) {
	for _, origin := range []string{"http://localhost:80", "https://127.0.0.1:8080", "http://127.0.0.1:0", "http://127.0.0.1:1/x", "http://user@127.0.0.1:3", "http://127.0.0.1:65536", "http://127.0.0.1:80#x", "http://127.0.0.1:01"} {
		if validOrigin(origin) {
			t.Errorf("accepted %q", origin)
		}
	}
	if !validOrigin("http://127.0.0.1:65535") {
		t.Fatal("port boundary")
	}
	for _, input := range []string{`null`, `[]`, `[null]`, `["",false]`, `["",""]`, `["abc","ab\u0063"]`, `[""][]`, `["?x#y"]`, `["a b"]`, `["é"]`, `["x\r\ny"]`, `["` + strings.Repeat("q", maxQueryBytes+1) + `"]`} {
		var out strings.Builder
		if run(context.Background(), []string{"-origin", "http://127.0.0.1:1"}, strings.NewReader(input), &out) == nil || out.Len() != 0 {
			t.Errorf("accepted %s", input)
		}
	}
	var q []string
	for i := 0; i < maxQueries+1; i++ {
		q = append(q, fmt.Sprintf("%0512d", i))
	}
	for _, n := range []int{maxQueries, maxQueries + 1} {
		b, _ := json.Marshal(q[:n])
		_, err := readQueries(strings.NewReader(string(b)))
		if (err == nil) != (n == maxQueries) {
			t.Errorf("count %d: %v", n, err)
		}
	}
}

func TestMalformedQueryReachesService(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "/products?test=%zz" {
			t.Errorf("rewritten: %q", r.RequestURI)
		}
		if _, err := url.ParseQuery(r.URL.RawQuery); err != nil {
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	if got := collect(t, srv.URL, `["test=%zz"]`); len(got) != 1 || got[0].Status != 400 || got[0].Error != "" {
		t.Fatalf("%+v", got)
	}
}
