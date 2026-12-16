package media

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeMirror starts a Radio Browser look-alike that serves /json/stations/search.
func fakeMirror(t *testing.T, stations []RadioBrowserStation) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/json/stations/search" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(stations)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// mirrorHost turns an httptest URL into the mirror form rbGetJSON expects.
// The explicit "http://" prefix is what lets the client address a plain-HTTP
// fake; real mirrors are bare hosts and therefore use HTTPS.
func mirrorHost(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	if _, err := url.Parse(srv.URL); err != nil {
		t.Fatalf("parse mirror url: %v", err)
	}
	return srv.URL
}

func resetRadioBrowserState(t *testing.T) {
	t.Helper()
	// ListRadioStations() kicks a background refresh when the cache is stale.
	// Tests drive refreshes explicitly, so mute the auto-refresh for isolation.
	SetRadioBrowserAutoRefresh(false)
	t.Cleanup(func() { SetRadioBrowserAutoRefresh(true) })
	SetRadioBrowserServers(nil)
	rbCatalog.mu.Lock()
	rbCatalog.loaded = false
	rbCatalog.stations = nil
	rbCatalog.fetchedAt = time.Time{}
	rbCatalog.country = radioBrowserDefCountry
	rbCatalog.mu.Unlock()
	rbRefreshMu.Lock()
	rbRefreshing = false
	rbLastError = ""
	rbRefreshMu.Unlock()
	t.Cleanup(func() {
		SetRadioBrowserServers(nil)
		rbCatalog.mu.Lock()
		rbCatalog.loaded = false
		rbCatalog.stations = nil
		rbCatalog.fetchedAt = time.Time{}
		rbCatalog.mu.Unlock()
	})
}

// The catalog must survive a restart without any network access, because
// /radio.m3u and /health read it synchronously.
func TestRadioCatalogLoadsFromDiskWithoutNetwork(t *testing.T) {
	resetRadioBrowserState(t)
	dir := t.TempDir()
	SetDataDir(dir)
	SetDefaultRadioCountry("TR")
	// Any mirror list would fail DNS here; make sure it is never consulted.
	SetRadioBrowserServers([]string{"127.0.0.1:1"})

	payload := radioBrowserDiskCache{
		FetchedAt: time.Now().Add(-time.Minute),
		Country:   "TR",
		Stations: []RadioBrowserStation{
			radioTestStation("uuid-1", "Disk One", "https://example.org/one.mp3"),
			radioTestStation("uuid-2", "Disk Two", "https://example.org/two.mp3"),
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal cache: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, radioBrowserCacheFile), raw, 0644); err != nil {
		t.Fatalf("write cache: %v", err)
	}

	catalog := RadioCatalog()
	if len(catalog) != 2 {
		t.Fatalf("expected 2 cached stations, got %d: %+v", len(catalog), catalog)
	}
	if catalog[0].ID != "rb_uuid-1" || catalog[0].URL != "https://example.org/one.mp3" {
		t.Fatalf("unexpected cached station mapping: %+v", catalog[0])
	}
	if RadioCatalogStale() {
		t.Fatalf("catalog written a minute ago should not be stale")
	}
	if info := RadioCatalogInfo(); info["country"] != "TR" {
		t.Fatalf("expected country TR in catalog info, got %+v", info)
	}
}

// A cache older than the TTL is stale but still served.
func TestRadioCatalogServesStaleCache(t *testing.T) {
	resetRadioBrowserState(t)
	dir := t.TempDir()
	SetDataDir(dir)

	payload := radioBrowserDiskCache{
		FetchedAt: time.Now().Add(-2 * radioBrowserCacheTTL),
		Country:   "TR",
		Stations:  []RadioBrowserStation{radioTestStation("old", "Old Station", "https://example.org/old.mp3")},
	}
	raw, _ := json.Marshal(payload)
	if err := os.WriteFile(filepath.Join(dir, radioBrowserCacheFile), raw, 0644); err != nil {
		t.Fatalf("write cache: %v", err)
	}

	if got := len(RadioCatalog()); got != 1 {
		t.Fatalf("expected stale cache to still be served, got %d stations", got)
	}
	if !RadioCatalogStale() {
		t.Fatalf("two-TTL-old cache must report stale")
	}
}

func TestRefreshRadioCatalogPersistsAndSanitizes(t *testing.T) {
	resetRadioBrowserState(t)
	dir := t.TempDir()
	SetDataDir(dir)
	SetDefaultRadioCountry("TR")

	srv := fakeMirror(t, []RadioBrowserStation{
		radioTestStation("good", "Good One", "https://example.org/good.mp3"),
		radioTestStation("good", "Duplicate UUID", "https://example.org/dup.mp3"),
		radioTestStation("nourl", "Broken", "not-a-url"),
		radioTestStation("junk", "   ", "https://example.org/junk.mp3"),
		{UUID: "empty-url", Name: "No Stream"},
	})
	SetRadioBrowserServers([]string{mirrorHost(t, srv)})

	n, err := RefreshRadioCatalog(context.Background(), true)
	if err != nil {
		t.Fatalf("RefreshRadioCatalog failed: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected 1 usable station after sanitising, got %d", n)
	}

	// Persisted for the next process start.
	raw, err := os.ReadFile(filepath.Join(dir, radioBrowserCacheFile))
	if err != nil {
		t.Fatalf("cache file was not written: %v", err)
	}
	var cached radioBrowserDiskCache
	if err := json.Unmarshal(raw, &cached); err != nil {
		t.Fatalf("cache file is not valid JSON: %v", err)
	}
	if len(cached.Stations) != 1 || cached.Stations[0].UUID != "good" || cached.Country != "TR" {
		t.Fatalf("unexpected persisted cache: %+v", cached)
	}
	if !strings.HasPrefix(cached.Stations[0].URLResolved, "https://example.org/") {
		t.Fatalf("expected resolved URL to be kept, got %q", cached.Stations[0].URLResolved)
	}
}

// The mirror list is walked in order; a dead host must not abort the refresh.
func TestRefreshRadioCatalogFailsOverBetweenMirrors(t *testing.T) {
	resetRadioBrowserState(t)
	SetDataDir(t.TempDir())
	SetDefaultRadioCountry("TR")

	good := fakeMirror(t, []RadioBrowserStation{
		radioTestStation("mirror-ok", "Mirror OK", "https://example.org/ok.mp3"),
	})
	SetRadioBrowserServers([]string{"127.0.0.1:1", mirrorHost(t, good)})

	if _, err := RefreshRadioCatalog(context.Background(), true); err != nil {
		t.Fatalf("expected failover to the second mirror, got error: %v", err)
	}
	if got := len(RadioCatalog()); got != 1 {
		t.Fatalf("expected 1 station from the healthy mirror, got %d", got)
	}
}

// When every mirror fails the previous catalog must survive untouched.
func TestRefreshRadioCatalogKeepsOldCatalogOnFailure(t *testing.T) {
	resetRadioBrowserState(t)
	SetDataDir(t.TempDir())
	SetDefaultRadioCountry("TR")
	rbCatalog.mu.Lock()
	rbCatalog.loaded = true
	rbCatalog.fetchedAt = time.Now().Add(-radioBrowserCacheTTL - time.Minute)
	rbCatalog.stations = []RadioBrowserStation{
		radioTestStation("kept", "Kept Station", "https://example.org/kept.mp3"),
	}
	rbCatalog.mu.Unlock()

	SetRadioBrowserServers([]string{"127.0.0.1:1"})
	if _, err := RefreshRadioCatalog(context.Background(), true); err == nil {
		t.Fatalf("expected refresh to fail against an unreachable mirror")
	}
	catalog := RadioCatalog()
	if len(catalog) != 1 || catalog[0].UUID != "kept" {
		t.Fatalf("old catalog must survive a failed refresh, got %+v", catalog)
	}
	if info := RadioCatalogInfo(); info["last_error"] == nil {
		t.Fatalf("expected last_error to be recorded, got %+v", info)
	}
}

func TestSearchRadioBrowserBuildsQuery(t *testing.T) {
	resetRadioBrowserState(t)

	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]RadioBrowserStation{
			radioTestStation("s1", "Search Hit", "https://example.org/s1.mp3"),
		})
	}))
	t.Cleanup(srv.Close)
	SetRadioBrowserServers([]string{mirrorHost(t, srv)})

	stations, err := SearchRadioBrowser(context.Background(), "tr", "jazz", "radio", 25)
	if err != nil {
		t.Fatalf("SearchRadioBrowser failed: %v", err)
	}
	if len(stations) != 1 || stations[0].UUID != "s1" {
		t.Fatalf("unexpected search results: %+v", stations)
	}
	if got.Get("countrycode") != "TR" || got.Get("tag") != "jazz" ||
		got.Get("name") != "radio" || got.Get("limit") != "25" || got.Get("hidebroken") != "true" {
		t.Fatalf("unexpected upstream query: %v", got)
	}
	if !strings.Contains(srv.URL, "127.0.0.1") {
		t.Fatalf("unexpected mirror url %q", srv.URL)
	}
}

// A worldwide search must not send a country filter.
func TestSearchRadioBrowserWorldwideOmitsCountry(t *testing.T) {
	resetRadioBrowserState(t)

	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]RadioBrowserStation{})
	}))
	t.Cleanup(srv.Close)
	SetRadioBrowserServers([]string{mirrorHost(t, srv)})

	if _, err := SearchRadioBrowser(context.Background(), "all", "", "jazz", 10); err != nil {
		t.Fatalf("SearchRadioBrowser failed: %v", err)
	}
	if got.Has("countrycode") {
		t.Fatalf("worldwide search should not filter by country, got %v", got)
	}
}

func TestImportRadioBrowserStationUsesCatalog(t *testing.T) {
	resetRadioBrowserState(t)
	dir := t.TempDir()
	SetDataDir(dir)
	SetDefaultRadioCountry("TR")
	rbCatalog.mu.Lock()
	rbCatalog.loaded = true
	rbCatalog.country = "TR"
	rbCatalog.fetchedAt = time.Now()
	rbCatalog.stations = []RadioBrowserStation{
		{
			UUID:        "import-me",
			Name:        "Import Me",
			URLResolved: "https://example.org/import.mp3",
			Favicon:     "https://example.org/logo.png",
			Tags:        "jazz,smooth",
			CountryCode: "TR",
			Codec:       "AAC",
			Bitrate:     96,
		},
	}
	rbCatalog.mu.Unlock()

	// An unreachable mirror proves the import path resolved from the cache.
	SetRadioBrowserServers([]string{"127.0.0.1:1"})

	imported, err := ImportRadioBrowserStation(context.Background(), "import-me")
	if err != nil {
		t.Fatalf("ImportRadioBrowserStation failed: %v", err)
	}
	if imported.Builtin || imported.URL != "https://example.org/import.mp3" || imported.Logo != "https://example.org/logo.png" {
		t.Fatalf("unexpected imported station: %+v", imported)
	}
	if imported.Country != "TR" || imported.Genre != "Jazz · Smooth" {
		t.Fatalf("unexpected imported metadata: %+v", imported)
	}
	if !strings.Contains(BuildRadioM3U(), "example.org/import.mp3") {
		t.Fatalf("imported station should appear in radio.m3u")
	}
}

func TestRadioBrowserSanitizeRejectsUnusableRows(t *testing.T) {
	in := []RadioBrowserStation{
		{UUID: "a", Name: "A", URL: "http://example.org/a"},          // http is allowed
		{UUID: "a", Name: "A dup", URL: "http://example.org/a-dup"},  // duplicate uuid
		{UUID: "b", Name: "B", URL: "http://example.org/a"},          // duplicate stream
		{UUID: "c", Name: "C", URL: "ftp://example.org/c"},           // bad scheme
		{UUID: "", Name: "D", URL: "http://example.org/d"},           // no uuid
		{UUID: "e", Name: "", URL: "http://example.org/e"},           // no name
		{UUID: "f", Name: "F", URLResolved: "https://example.org/f"}, // resolved wins
	}
	out := rbSanitize(in, 0)
	if len(out) != 2 {
		t.Fatalf("expected 2 usable stations, got %d: %+v", len(out), out)
	}
	if out[0].UUID != "a" || out[1].UUID != "f" {
		t.Fatalf("unexpected sanitised order: %+v", out)
	}
	if out[1].URLResolved != "https://example.org/f" || out[1].URL != "https://example.org/f" {
		t.Fatalf("expected url_resolved to win over url: %+v", out[1])
	}
}

func TestSetDefaultRadioCountryValidates(t *testing.T) {
	resetRadioBrowserState(t)
	SetDefaultRadioCountry("de")
	if got := DefaultRadioCountry(); got != "DE" {
		t.Fatalf("expected DE, got %q", got)
	}
	SetDefaultRadioCountry("nonsense")
	if got := DefaultRadioCountry(); got != radioBrowserDefCountry {
		t.Fatalf("expected fallback to %q, got %q", radioBrowserDefCountry, got)
	}
}

func TestRadioGenreFromTags(t *testing.T) {
	cases := map[string]string{
		"":                          "Radio",
		"pop":                       "Pop",
		"pop, turkish":              "Pop · Turkish",
		"pop,pop,POP":               "Pop",
		"jazz, ,smooth,extra,ignore": "Jazz · Smooth",
	}
	for tags, want := range cases {
		if got := rbGenre(tags); got != want {
			t.Fatalf("rbGenre(%q) = %q, want %q", tags, got, want)
		}
	}
}
