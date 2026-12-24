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

func TestProviderCatalogRejectsMissingAndUnknownIDs(t *testing.T) {
	h := NewHandler(&config.Config{}, nil, nil)
	for _, test := range []struct {
		path       string
		wantStatus int
	}{
		{path: "/api/providers/catalog", wantStatus: http.StatusBadRequest},
		{path: "/api/providers/catalog?id=provider-that-does-not-exist", wantStatus: http.StatusNotFound},
		{path: "/api/providers/details?id=movie", wantStatus: http.StatusBadRequest},
		{path: "/api/providers/details?provider_id=unknown&id=movie", wantStatus: http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		h.HandleAPI(rec, httptest.NewRequest(http.MethodGet, test.path, nil))
		if rec.Code != test.wantStatus {
			t.Errorf("GET %s status = %d, want %d", test.path, rec.Code, test.wantStatus)
		}
	}
}

func TestDiscoverMenuHasSeparateStreamingServiceAndMoviesPages(t *testing.T) {
	h := NewHandler(&config.Config{}, nil, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	page := rec.Body.String()
	discoverStart := strings.Index(page, `<section id="tab-search"`)
	libraryStart := strings.Index(page, `<section id="tab-library"`)
	providersStart := strings.Index(page, `<section id="tab-providers"`)
	youtubeStart := strings.Index(page, `<section id="tab-youtube"`)
	if discoverStart < 0 || libraryStart <= discoverStart || providersStart < 0 || youtubeStart <= providersStart {
		t.Fatal("could not locate the Discover and Providers sections")
	}
	discoverTab := page[discoverStart:libraryStart]
	providersTab := page[providersStart:youtubeStart]
	for _, want := range []string{
		`id="discoverHomeView"`,
		`openStreamingServicesPage()`,
		`id="searchInput"`,
		`id="searchResults"`,
		`filterSearchResults('movie', this)`,
		`id="streamingServicesPage"`,
		`id="streamingProviderSearch"`,
		`id="streamingServiceList"`,
		`backToDiscoverHome()`,
		`id="streamingMoviesPage"`,
		`id="streamingMovieResults"`,
		`id="streamingMoviesMore"`,
		`loadMoreStreamingProviderMovies()`,
		`id="streamingCatalogModeTabs"`,
		`data-source-mode="tmdb"`,
		`data-source-mode="atlas"`,
		`id="atlasProviderMovieSearch"`,
		`id="atlasProviderMovieResults"`,
		`backToStreamingServices()`,
		`Atlas Film Providers`,
	} {
		if !strings.Contains(discoverTab, want) {
			t.Errorf("Discover menu is missing expected page/navigation element %q", want)
		}
	}
	for _, want := range []string{`loadAtlasProviderCatalogPage(1, false, '')`, `params.set('q', query)`, `/api/providers/catalog?`, `/api/providers/details?`} {
		if !strings.Contains(page, want) {
			t.Errorf("Atlas provider catalog integration is missing %q", want)
		}
	}
	if strings.Contains(providersTab, `id="streamingServicesPage"`) {
		t.Error("streaming-service browser should live in Discover, not the Providers tab")
	}
	for _, want := range []string{`id="providerSearchInput"`, `id="providerCatChips"`, `function setProviderCat(cat)`} {
		if !strings.Contains(page, want) {
			t.Errorf("provider-engine filters were removed: missing %q", want)
		}
	}
	for _, want := range []string{`/api/tmdb/watch/providers?region=TR`, `/api/tmdb/watch/providers/discover?provider_id=`} {
		if !strings.Contains(page, want) {
			t.Errorf("Discover menu is missing streaming-provider API call %q", want)
		}
	}
}
