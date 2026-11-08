package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHello(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /hello/{name}", hello)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hello/sbx", nil))

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Hello, sbx") {
		t.Errorf("GET /hello/sbx = %d %q, want 200 with a greeting", rec.Code, rec.Body.String())
	}
}
