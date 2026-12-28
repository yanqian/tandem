package gocheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// None of these requests may reach the compiler or filesystem. In particular,
// knowing a relay token does not authorize new source, commands, or a retry.
func TestFixtureRelayBoundary(t *testing.T) {
	h := &fixtureHost{path: "/private", done: map[string]bool{"check": true}}
	post := func(path, body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
	}
	valid, _ := json.Marshal(fixtureRequest{Op: "check"})
	post("/wrong", string(valid), http.StatusNotFound)
	post(h.path, string(valid), http.StatusConflict)
	post(h.path, strings.Repeat(" ", 8193), http.StatusBadRequest)
	post(h.path, `{"Op":"check","Files":null,"Probe":"","Success":true}`, http.StatusForbidden)
	for _, q := range []fixtureRequest{
		{Op: "exec"},
		{Op: "check", Files: map[string]string{}},
		{Op: "compile", Probe: "package main"},
		{Op: "run", Files: map[string]string{"go.mod": fixtureModule, "../app.go": "", "One_test.go": ""}},
		{Op: "run", Files: map[string]string{"go.mod": fixtureModule, "app.go": "package main", "One_test.go": ""}},
	} {
		body, _ := json.Marshal(q)
		post(h.path, string(body), http.StatusForbidden)
	}
	if len(h.done) != 1 || !h.done["check"] {
		t.Fatal("rejected request changed evidence")
	}
}

func TestFixtureRelayRequiresAllChecks(t *testing.T) {
	endpoint, closeRelay, err := startFixtureRelay(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer closeRelay()
	if !strings.HasPrefix(endpoint, "127.0.0.1:") {
		t.Fatal("relay not on loopback")
	}
	if closeRelay() == nil || closeRelay() == nil {
		t.Fatal("accepted empty test session")
	}
}
