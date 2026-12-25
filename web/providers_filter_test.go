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
	settingsStart := strings.Index(page, `<section id="tab-settings"`)
	youtubeStart := strings.Index(page, `<section id="tab-youtube"`)
	if discoverStart < 0 || libraryStart <= discoverStart || settingsStart <= libraryStart || youtubeStart <= settingsStart {
		t.Fatal("could not locate the Discover, Library, Settings, and YouTube sections")
	}
	discoverTab := page[discoverStart:libraryStart]
	settingsTab := page[settingsStart:youtubeStart]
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
	if strings.Contains(discoverTab, `id="providerSearchInput"`) || strings.Contains(discoverTab, `id="providerCatChips"`) {
		t.Error("provider-engine filters should live in Settings, not Discover")
	}
	for _, want := range []string{`id="providerSearchInput"`, `id="providerCatChips"`} {
		if !strings.Contains(settingsTab, want) {
			t.Errorf("Settings is missing provider-engine filter %q", want)
		}
	}
	if !strings.Contains(page, `function setProviderCat(cat)`) {
		t.Error("provider category filter behavior was removed")
	}
	for _, want := range []string{`/api/movieofthenight/services?country=tr`, `/api/movieofthenight/movies?country=tr&catalog=`, `&cursor=`, `renderMovieOfTheNightCard`, `id="settingsMovieOfTheNightApiKeyInput"`, `/api/settings/movieofthenight-key`, `saveMovieOfTheNightApiKey('settingsMovieOfTheNightApiKeyInput')`} {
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
