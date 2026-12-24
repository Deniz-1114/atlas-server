package providers

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMovieOfTheNightSearchUsesCursorAndOnlyOneCatalog(t *testing.T) {
	endpoint, err := movieOfTheNightSearchEndpoint("TR", "prime", "1790000000:Title & More")
	if err != nil {
		t.Fatalf("build endpoint: %v", err)
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		t.Fatalf("parse endpoint: %v", err)
	}
	q := parsed.Query()
	for key, want := range map[string]string{
		"country": "tr", "catalogs": "prime.subscription", "show_type": "movie",
		"series_granularity": "show", "order_by": "popularity_1year",
		"order_direction": "desc", "output_language": "tr", "cursor": "1790000000:Title & More",
	} {
		if got := q.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	tabiiEndpoint, err := movieOfTheNightSearchEndpoint("TR", "Tabii", "")
	if err != nil {
		t.Fatalf("build Tabii endpoint: %v", err)
	}
	tabiiQuery, err := url.Parse(tabiiEndpoint)
	if err != nil {
		t.Fatalf("parse Tabii endpoint: %v", err)
	}
	tabiiParams := tabiiQuery.Query()
	if got := tabiiParams.Get("show_original_language"); got != "tr" {
		t.Fatalf("Tabii original-language filter = %q, want tr", got)
	}
	if got := tabiiParams.Get("catalogs"); got != "tabii.subscription,tabii.free" {
		t.Fatalf("Tabii catalogs = %q, want subscription and free", got)
	}
	if got := tabiiParams.Get("show_type"); got != "" {
		t.Fatalf("Tabii should include movies and series, got show_type=%q", got)
	}
	if got := q.Get("show_original_language"); got != "" {
		t.Fatalf("non-Tabii catalog unexpectedly has original-language filter %q", got)
	}
	if _, err := movieOfTheNightSearchEndpoint("tr", "../netflix", ""); err == nil {
		t.Fatal("invalid catalog ID accepted")
	}
}

func TestMovieOfTheNightMapsSeriesType(t *testing.T) {
	item, ok := (movieOfTheNightShow{ID: "tabii-series", Title: "İskender", ShowType: "series"}).toSearchResult()
	if !ok {
		t.Fatal("series with a title should map to a result")
	}
	if item.Title != "İskender" || item.Type != "series" {
		t.Fatalf("unexpected Tabii series mapping: %+v", item)
	}
}

func TestMovieOfTheNightMapsDateWhenReleaseYearIsMissing(t *testing.T) {
	item, ok := (movieOfTheNightShow{Title: "Tabii film", ReleaseDate: "2023-05-19"}).toSearchResult()
	if !ok {
		t.Fatal("title with a release date should map to a result")
	}
	if item.Year != "2023" {
		t.Fatalf("year = %q, want year extracted from release date", item.Year)
	}
	series, ok := (movieOfTheNightShow{Title: "Tabii series", ShowType: "series", FirstAirDate: "2024-03-01"}).toSearchResult()
	if !ok || series.Year != "2024" {
		t.Fatalf("first air date was not mapped: %+v, ok=%v", series, ok)
	}
}

func TestMovieOfTheNightCatalogCachePersistsAndMapsShows(t *testing.T) {
	dir := t.TempDir()
	endpoint, err := movieOfTheNightSearchEndpoint("tr", "netflix", "")
	if err != nil {
		t.Fatal(err)
	}
	cachePath, err := movieOfTheNightCachePath(dir, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"shows":[{"id":"82","tmdbId":"movie/238","title":"The Godfather","originalTitle":"The Godfather","overview":"A crime drama","showType":"movie","releaseYear":1972,"rating":87,"imageSet":{"verticalPoster":{"w360":"https://img.example/poster.jpg"},"horizontalBackdrop":{"w720":"https://img.example/backdrop.jpg"}},"genres":[{"name":"Drama"}]},{"id":"show-abc","title":"Unmatched title","showType":"movie"},{"id":"kid-1","title":"Children title","genres":[{"id":"kids","name":"Kids"}]},{"id":"family-1","title":"Family title","genres":[{"id":"family","name":"Family"}]},{"id":"animation-1","title":"Animation title","genres":[{"id":"animation","name":"Animation"}]}],"hasMore":true,"nextCursor":"cursor:next"}`)
	if err := writeMovieOfTheNightCache(cachePath, endpoint, body); err != nil {
		t.Fatalf("write cache: %v", err)
	}

	page, err := SearchMovieOfTheNightMovies(t.Context(), dir, "", "TR", "netflix", "")
	if err != nil {
		t.Fatalf("read cached page without network key: %v", err)
	}
	if !page.HasMore || page.NextCursor != "cursor:next" || len(page.Items) != 4 {
		t.Fatalf("unexpected page: %+v", page)
	}
	first := page.Items[0]
	if first.ID != 238 || first.Title != "The Godfather" || first.Year != "1972" || first.Rating != 8.7 || first.PosterURL != "https://img.example/poster.jpg" {
		t.Fatalf("unexpected mapped show: %+v", first)
	}
	if page.Items[1].ID != 0 || page.Items[1].SourceID != "show-abc" {
		t.Fatalf("unmatched show should not be misrepresented as a TMDB ID: %+v", page.Items[1])
	}
	if page.Items[2].Title != "Family title" || page.Items[3].Title != "Animation title" {
		t.Fatalf("the kids filter removed non-explicit kids genres: %+v", page.Items)
	}

	entry, err := readMovieOfTheNightCache(filepath.Clean(cachePath))
	if err != nil || time.Since(entry.FetchedAt) > time.Minute || !strings.Contains(string(entry.Body), "The Godfather") {
		t.Fatalf("persistent cache entry = %+v, err = %v", entry, err)
	}

	var decoded movieOfTheNightShowsResponse
	if err := json.Unmarshal(entry.Body, &decoded); err != nil || len(decoded.Shows) != 5 {
		t.Fatalf("cached response did not survive JSON storage: shows=%d err=%v", len(decoded.Shows), err)
	}
}

func TestMovieOfTheNightServicesUsePersistentCache(t *testing.T) {
	dir := t.TempDir()
	endpoint := "/countries/tr"
	cachePath, err := movieOfTheNightCachePath(dir, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"countryCode":"tr","name":"Turkey","services":[{"id":"netflix","name":"Netflix","imageSet":{"lightThemeImage":"https://img.example/netflix.svg"}}]}`)
	if err := writeMovieOfTheNightCache(cachePath, endpoint, body); err != nil {
		t.Fatal(err)
	}
	services, err := GetMovieOfTheNightServices(t.Context(), dir, "", "TR")
	if err != nil {
		t.Fatalf("read cached services without network key: %v", err)
	}
	if len(services) != 1 || services[0].ID != "netflix" || services[0].Name != "Netflix" || services[0].LogoURL != "https://img.example/netflix.svg" {
		t.Fatalf("unexpected services: %+v", services)
	}
}

func TestMovieOfTheNightWeeklyChangesRefreshInvalidatesAndThenWaitsAWeek(t *testing.T) {
	dir := t.TempDir()
	endpoint, err := movieOfTheNightSearchEndpoint("tr", "netflix", "")
	if err != nil {
		t.Fatal(err)
	}
	searchPath, err := movieOfTheNightCachePath(dir, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeMovieOfTheNightCache(searchPath, endpoint, []byte(`{"shows":[],"hasMore":false}`)); err != nil {
		t.Fatal(err)
	}

	originalFetch := movieOfTheNightFetchJSON
	defer func() { movieOfTheNightFetchJSON = originalFetch }()
	calls := 0
	movieOfTheNightFetchJSON = func(_ context.Context, _ string, endpoint string) ([]byte, error) {
		calls++
		query, err := url.Parse(endpoint)
		if err != nil {
			return nil, err
		}
		params := query.Query()
		changeType := params.Get("change_type")
		if params.Get("country") != "tr" || params.Get("item_type") != "show" || params.Get("show_type") != "movie" || params.Get("from") == "" {
			t.Fatalf("incorrect changes endpoint parameters: %s", endpoint)
		}
		changes := `[]`
		if changeType == "new" {
			changes = `[{"changeType":"new","showId":"82"}]`
		}
		return []byte(`{"changes":` + changes + `,"hasMore":false}`), nil
	}

	if err := RefreshMovieOfTheNightChanges(t.Context(), dir, "test-key", "tr"); err != nil {
		t.Fatalf("refresh weekly changes: %v", err)
	}
	if calls != 3 {
		t.Fatalf("weekly changes API requests = %d, want one for each type", calls)
	}
	if _, err := os.Stat(searchPath); !os.IsNotExist(err) {
		t.Fatalf("changed country search page was not invalidated: %v", err)
	}
	if err := RefreshMovieOfTheNightChanges(t.Context(), dir, "test-key", "tr"); err != nil {
		t.Fatalf("repeat weekly changes check: %v", err)
	}
	if calls != 3 {
		t.Fatalf("weekly check made duplicate requests within the seven-day window: %d", calls)
	}
}

func TestMovieOfTheNightChangesInvalidateOnlyMatchingCountryPages(t *testing.T) {
	dir := t.TempDir()
	searchTR, err := movieOfTheNightSearchEndpoint("tr", "netflix", "")
	if err != nil {
		t.Fatal(err)
	}
	searchBG, err := movieOfTheNightSearchEndpoint("bg", "netflix", "")
	if err != nil {
		t.Fatal(err)
	}
	countryPath, err := movieOfTheNightCachePath(dir, "/countries/tr")
	if err != nil {
		t.Fatal(err)
	}
	trPath, err := movieOfTheNightCachePath(dir, searchTR)
	if err != nil {
		t.Fatal(err)
	}
	bgPath, err := movieOfTheNightCachePath(dir, searchBG)
	if err != nil {
		t.Fatal(err)
	}
	for path, endpoint := range map[string]string{countryPath: "/countries/tr", trPath: searchTR, bgPath: searchBG} {
		if err := writeMovieOfTheNightCache(path, endpoint, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := invalidateMovieOfTheNightSearchCache(dir, "tr"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(trPath); !os.IsNotExist(err) {
		t.Fatalf("Turkey search page was not invalidated, stat err=%v", err)
	}
	for _, preserved := range []string{countryPath, bgPath} {
		if _, err := os.Stat(preserved); err != nil {
			t.Fatalf("unrelated cache %s should remain: %v", preserved, err)
		}
	}
}
