package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"anthology-dav/config"
)

func TestTMDBWatchProviderDiscoverRejectsInvalidProviderID(t *testing.T) {
	h := NewHandler(&config.Config{}, nil, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/tmdb/watch/providers/discover?provider_id=bad", nil)
	h.HandleAPI(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid provider ID status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}

func TestProvidersTabIncludesStreamingServiceFilterWithoutReplacingEngineFilters(t *testing.T) {
	h := NewHandler(&config.Config{}, nil, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	page := rec.Body.String()
	for _, want := range []string{
		`id="tab-providers"`,
		`id="streamingProviderSearch"`,
		`id="streamingProviderChips"`,
		`id="streamingProviderResults"`,
		`/api/tmdb/watch/providers?region=TR`,
		`/api/tmdb/watch/providers/discover?provider_id=`,
		`id="providerSearchInput"`,
		`id="providerCatChips"`,
		`function setProviderCat(cat)`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("Providers tab is missing expected filter element %q", want)
		}
	}
}
