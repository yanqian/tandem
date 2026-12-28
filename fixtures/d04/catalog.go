package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

type Product struct {
	ID       int    `json:"id"`
	Category string `json:"category"`
	Name     string `json:"name"`
}

type listing struct {
	Items []Product `json:"items"`
	Total int       `json:"total"`
}

func invalidQuery(w http.ResponseWriter) {
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(map[string]string{"error": "invalid_query"})
}

func products(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["category"]) > 1 {
		invalidQuery(w)
		return
	}

	categories := [...]string{"books", "games", "tools"}
	items := make([]Product, 0)
	for id := 1; id <= 137; id++ {
		if id%5 == 0 { // The catalog hides every fifth product.
			continue
		}
		category := categories[id%len(categories)]
		if query.Has("category") && query.Get("category") != category {
			continue
		}
		items = append(items, Product{ID: id, Category: category, Name: fmt.Sprintf("Item %03d", id)})
	}

	total := len(items)
	items, err = paginate(query, items)
	if err != nil {
		invalidQuery(w)
		return
	}
	json.NewEncoder(w).Encode(listing{Items: items, Total: total})
}

func paginate(q url.Values, items []Product) ([]Product, error) {
	return items, nil
}
