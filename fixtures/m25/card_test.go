package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestDiscovery(t *testing.T) {
	s := httptest.NewServer(routes())
	defer s.Close()
	for _, tc := range []struct {
		query  string
		status int
		want   map[string]any
	}{
		{"view=info", 200, map[string]any{"service": "preview", "version": float64(1)}},
		{"view=info&view=info", 400, map[string]any{"error": "invalid_query"}},
		{"view=other", 400, map[string]any{"error": "invalid_query"}},
	} {
		r, err := http.Get(s.URL + "/preview?" + tc.query)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		err = json.NewDecoder(r.Body).Decode(&got)
		r.Body.Close()
		if err != nil || r.StatusCode != tc.status || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s got %d %v %v", tc.query, r.StatusCode, got, err)
		}
	}
}
