package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealth(t *testing.T) {
	s := httptest.NewServer(routes())
	defer s.Close()
	r, err := http.Get(s.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil || r.StatusCode != 200 || string(b) != "ok\n" {
		t.Fatalf("health: %d %q %v", r.StatusCode, b, err)
	}
}
