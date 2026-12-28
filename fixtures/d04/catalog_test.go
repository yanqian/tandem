package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCatalog(t *testing.T) {
	rec := httptest.NewRecorder()
	products(rec, httptest.NewRequest("GET", "/products", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var body struct {
		Items []struct {
			ID             int
			Category, Name string
		}
		Total int
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Total != 110 || len(body.Items) != 110 {
		t.Fatalf("want 110 items, got len=%d total=%d", len(body.Items), body.Total)
	}
	previous := 0
	for _, p := range body.Items {
		if p.ID <= previous || p.ID > 137 || p.ID%5 == 0 {
			t.Fatalf("unexpected id %d after %d", p.ID, previous)
		}
		previous = p.ID
	}
	if p := body.Items[0]; p.Name != "Item 001" || p.Category != "games" {
		t.Fatalf("unexpected first product %+v", p)
	}
}

func TestInvalidQuery(t *testing.T) {
	for _, raw := range []string{"category=books&category=games", "category=%zz"} {
		req := httptest.NewRequest("GET", "/products", nil)
		req.URL.RawQuery = raw
		rec := httptest.NewRecorder()
		products(rec, req)
		var body map[string]string
		if rec.Code != http.StatusBadRequest || json.Unmarshal(rec.Body.Bytes(), &body) != nil || len(body) != 1 || body["error"] != "invalid_query" {
			t.Fatalf("unexpected response for %q: %d %s", raw, rec.Code, rec.Body.String())
		}
	}
}

func TestCatalogHTTP(t *testing.T) {
	server := httptest.NewServer(routes())
	defer server.Close()
	for _, test := range []struct {
		category string
		total    int
	}{
		{"books", 36}, {"Books", 0}, {"", 0},
	} {
		t.Run("category="+test.category, func(t *testing.T) {
			res, err := server.Client().Get(server.URL + "/products?category=" + test.category)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Items []struct {
					ID       int
					Category string
				}
				Total *int
			}
			if res.StatusCode != http.StatusOK || json.Unmarshal(data, &body) != nil || body.Items == nil || body.Total == nil || *body.Total != test.total || len(body.Items) != test.total {
				t.Fatalf("unexpected response: %d %s", res.StatusCode, data)
			}
			for _, item := range body.Items {
				if item.Category != test.category || item.ID%3 != 0 || item.ID%5 == 0 {
					t.Fatalf("unexpected product %+v", item)
				}
			}
		})
	}
}
