package main

import (
	"net/http"
	"net/url"
)

// The discovery card is used by the existing status page.
func discoveryCard(w http.ResponseWriter) {
	reply(w, http.StatusOK, map[string]any{"service": "preview", "version": 1})
}

func preview(w http.ResponseWriter, r *http.Request) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		invalid(w)
		return
	}
	if len(values) == 1 && len(values["view"]) == 1 && values.Get("view") == "info" {
		discoveryCard(w)
		return
	}
	invalid(w)
}
