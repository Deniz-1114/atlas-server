package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"anthology-dav/config"
)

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
		`backToStreamingServices()`,
	} {
		if !strings.Contains(discoverTab, want) {
			t.Errorf("Discover menu is missing expected page/navigation element %q", want)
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
	for _, want := range []string{`/api/movieofthenight/services?country=tr`, `/api/movieofthenight/movies?country=tr&catalog=`, `&cursor=`, `renderMovieOfTheNightCard`, `id="movieOfTheNightApiKeyInput"`, `/api/settings/movieofthenight-key`, `saveMovieOfTheNightApiKey()`} {
		if !strings.Contains(page, want) {
			t.Errorf("Discover menu is missing streaming-provider API call %q", want)
		}
	}
	for _, removed := range []string{`id="streamingCatalogModeTabs"`, `/api/providers/catalog?`, `/api/providers/details?`, `function selectAtlasProvider(`} {
		if strings.Contains(page, removed) {
			t.Errorf("removed Atlas-provider catalog feature is still present: %q", removed)
		}
	}
}
