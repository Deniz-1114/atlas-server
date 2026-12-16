package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"anthology-dav/config"
)

func TestRootAndAPIResponsesAreNotCached(t *testing.T) {
	h := NewHandler(&config.Config{}, nil, nil)

	root := httptest.NewRecorder()
	h.ServeHTTP(root, httptest.NewRequest(http.MethodGet, "/", nil))
	if got := root.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("root Cache-Control = %q, want no-store", got)
	}
	if !strings.Contains(root.Body.String(), "bgtv_seirsanduk") {
		t.Fatal("embedded web UI is missing BG TV source metadata")
	}

	api := httptest.NewRecorder()
	h.HandleAPI(api, httptest.NewRequest(http.MethodOptions, "/api/", nil))
	if got := api.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("API Cache-Control = %q, want no-store", got)
	}
}
