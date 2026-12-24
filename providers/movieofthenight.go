package providers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	movieOfTheNightCacheDir = "movieofthenight_catalog"
	movieOfTheNightCacheTTL = 7 * 24 * time.Hour
	movieOfTheNightAPI      = "https://api.movieofthenight.com/v4"
	movieOfTheNightRapidAPI = "https://streaming-availability.p.rapidapi.com"
)

type MovieOfTheNightService struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	LogoURL string `json:"logo_url,omitempty"`
}

type MovieOfTheNightCatalogPage struct {
	Items      []TMDBSearchResult `json:"items"`
	HasMore    bool               `json:"hasMore"`
	NextCursor string             `json:"nextCursor,omitempty"`
}

type movieOfTheNightCacheEntry struct {
	FetchedAt time.Time       `json:"fetched_at"`
	Endpoint  string          `json:"endpoint"`
	Body      json.RawMessage `json:"body"`
}

type movieOfTheNightCountry struct {
	CountryCode string `json:"countryCode"`
	Name        string `json:"name"`
	Services    []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		ImageSet map[string]json.RawMessage `json:"imageSet"`
	} `json:"services"`
}

type movieOfTheNightShowsResponse struct {
	Shows     []movieOfTheNightShow `json:"shows"`
	HasMore   bool                  `json:"hasMore"`
	NextCursor string               `json:"nextCursor"`
}

type movieOfTheNightShow struct {
	ID            string                       `json:"id"`
	TMDBID        string                       `json:"tmdbId"`
	Title         string                       `json:"title"`
	OriginalTitle string                       `json:"originalTitle"`
	Overview      string                       `json:"overview"`
	ShowType      string                       `json:"showType"`
	ReleaseYear   *int                          `json:"releaseYear"`
	ReleaseDate   string                       `json:"releaseDate"`
	FirstAirDate  string                       `json:"firstAirDate"`
	Year          string                       `json:"year"`
	Rating        float64                      `json:"rating"`
	ImageSet      map[string]json.RawMessage `json:"imageSet"`
	Genres        []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"genres"`
}

var (
	movieOfTheNightCacheLocks sync.Map
	movieOfTheNightFetchJSON = fetchMovieOfTheNight
)

// GetMovieOfTheNightServices returns the streaming services for a country. The response is
// cached on disk for a week, so server restarts and upgrades do not trigger another API call.
func GetMovieOfTheNightServices(ctx context.Context, dataDir, apiKey, country string) ([]MovieOfTheNightService, error) {
	country = strings.ToLower(strings.TrimSpace(country))
	if !validMovieOfTheNightCountry(country) {
		return nil, fmt.Errorf("invalid country code")
	}
	var result movieOfTheNightCountry
	if err := movieOfTheNightGetJSON(ctx, dataDir, apiKey, "/countries/"+country, movieOfTheNightCacheTTL, &result); err != nil {
		return nil, err
	}
	services := make([]MovieOfTheNightService, 0, len(result.Services))
	for _, service := range result.Services {
		id := strings.ToLower(strings.TrimSpace(service.ID))
		name := strings.TrimSpace(service.Name)
		if !validMovieOfTheNightCatalog(id) || name == "" {
			continue
		}
		services = append(services, MovieOfTheNightService{
			ID: id, Name: name, LogoURL: movieOfTheNightServiceLogo(service.ImageSet),
		})
	}
	return services, nil
}

// SearchMovieOfTheNightMovies fetches one cursor page for a service's paid subscription
// catalog. Pages are fetched lazily and persistently cached rather than crawling every catalog.
func SearchMovieOfTheNightMovies(ctx context.Context, dataDir, apiKey, country, catalog, cursor string) (MovieOfTheNightCatalogPage, error) {
	endpoint, err := movieOfTheNightSearchEndpoint(country, catalog, cursor)
	if err != nil {
		return MovieOfTheNightCatalogPage{}, err
	}
	var result movieOfTheNightShowsResponse
	if err := movieOfTheNightGetJSON(ctx, dataDir, apiKey, endpoint, movieOfTheNightCacheTTL, &result); err != nil {
		return MovieOfTheNightCatalogPage{}, err
	}
	page := MovieOfTheNightCatalogPage{HasMore: result.HasMore, NextCursor: result.NextCursor}
	for _, show := range result.Shows {
		if show.hasExplicitKidsGenre() {
			continue
		}
		item, ok := show.toSearchResult()
		if ok {
			page.Items = append(page.Items, item)
		}
	}
	if strings.EqualFold(strings.TrimSpace(catalog), "tabii") {
		var wg sync.WaitGroup
		limit := make(chan struct{}, 4)
		for i := range page.Items {
			if page.Items[i].Year != "" || page.Items[i].ID <= 0 {
				continue
			}
			wg.Add(1)
			go func(index int) {
				defer wg.Done()
				select {
				case limit <- struct{}{}:
				case <-ctx.Done():
					return
				}
				defer func() { <-limit }()
				page.Items[index].Year = GetTMDBTitleYear(ctx, page.Items[index].Type, page.Items[index].ID)
			}(i)
		}
		wg.Wait()
	}
	return page, nil
}

func movieOfTheNightSearchEndpoint(country, catalog, cursor string) (string, error) {
	country = strings.ToLower(strings.TrimSpace(country))
	catalog = strings.ToLower(strings.TrimSpace(catalog))
	if !validMovieOfTheNightCountry(country) || !validMovieOfTheNightCatalog(catalog) {
		return "", fmt.Errorf("invalid country or catalog")
	}
	if len(cursor) > 2048 {
		return "", fmt.Errorf("cursor is too long")
	}
	query := url.Values{}
	query.Set("country", country)
	if catalog == "tabii" {
		// Tabii carries free as well as subscription titles, and its originals
		// include series. Other services remain restricted to paid movies.
		query.Set("catalogs", "tabii.subscription,tabii.free")
		query.Set("show_original_language", "tr")
	} else {
		query.Set("catalogs", catalog+".subscription")
		query.Set("show_type", "movie")
	}
	query.Set("series_granularity", "show")
	query.Set("order_by", "popularity_1year")
	query.Set("order_direction", "desc")
	query.Set("output_language", "tr")
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	return "/shows/search/filters?" + query.Encode(), nil
}

func (show movieOfTheNightShow) hasExplicitKidsGenre() bool {
	for _, genre := range show.Genres {
		for _, value := range []string{genre.ID, genre.Name} {
			tag := normalizeMovieOfTheNightGenre(value)
			switch tag {
			case "kid", "kids", "child", "children", "childrens", "kids and family", "children and family",
				"cocuk", "cocuklar", "cocuk filmi", "cocuk filmleri", "cocuk ve aile", "cocuklar ve aile",
				"çocuk", "çocuklar", "çocuk filmi", "çocuk filmleri", "çocuk ve aile", "çocuklar ve aile":
				return true
			}
		}
	}
	return false
}

func normalizeMovieOfTheNightGenre(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.ReplaceAll(value, "&", " and ")
	value = strings.ReplaceAll(value, "'", "")
	value = strings.NewReplacer("-", " ", "_", " ", "/", " ").Replace(value)
	return strings.Join(strings.Fields(value), " ")
}

func (show movieOfTheNightShow) toSearchResult() (TMDBSearchResult, bool) {
	title := strings.TrimSpace(show.Title)
	if title == "" {
		return TMDBSearchResult{}, false
	}
	id := movieOfTheNightTMDBNumericID(show.TMDBID)
	sourceID := ""
	if id <= 0 {
		sourceID = strings.TrimSpace(show.ID)
	}
	year := ""
	if show.ReleaseYear != nil && *show.ReleaseYear > 0 {
		year = strconv.Itoa(*show.ReleaseYear)
	}
	if year == "" {
		year = ExtractYear(show.ReleaseDate)
	}
	if year == "" {
		year = ExtractYear(show.FirstAirDate)
	}
	if year == "" {
		year = ExtractYear(show.Year)
	}
	poster := firstMovieOfTheNightImage(show.ImageSet["verticalPoster"], "w360", "w240", "w480")
	backdrop := firstMovieOfTheNightImage(show.ImageSet["horizontalBackdrop"], "w720", "w1080", "w360")
	genres := make([]string, 0, len(show.Genres))
	for _, genre := range show.Genres {
		if name := strings.TrimSpace(genre.Name); name != "" {
			genres = append(genres, name)
		}
	}
	rating := show.Rating
	if rating > 10 {
		rating /= 10
	}
	mediaType := "movie"
	switch strings.ToLower(strings.TrimSpace(show.ShowType)) {
	case "series", "show", "tv":
		mediaType = "series"
	}
	return TMDBSearchResult{
		ID: id, Title: title, OriginalTitle: show.OriginalTitle, Year: year,
		Type: mediaType, PosterURL: poster, BackdropURL: backdrop,
		Overview: show.Overview, Rating: rating, Genres: genres, SourceID: sourceID,
	}, true
}

func movieOfTheNightTMDBNumericID(value string) int {
	value = strings.TrimSpace(value)
	if slash := strings.LastIndexByte(value, '/'); slash >= 0 {
		value = value[slash+1:]
	}
	id, _ := strconv.Atoi(value)
	return id
}

func firstMovieOfTheNightImage(raw json.RawMessage, sizes ...string) string {
	var direct string
	if json.Unmarshal(raw, &direct) == nil && strings.HasPrefix(strings.TrimSpace(direct), "https://") {
		return strings.TrimSpace(direct)
	}
	var images map[string]string
	if json.Unmarshal(raw, &images) != nil {
		return ""
	}
	for _, size := range sizes {
		if value := strings.TrimSpace(images[size]); strings.HasPrefix(value, "https://") {
			return value
		}
	}
	for _, value := range images {
		if value = strings.TrimSpace(value); strings.HasPrefix(value, "https://") {
			return value
		}
	}
	return ""
}

func movieOfTheNightServiceLogo(images map[string]json.RawMessage) string {
	for _, key := range []string{"lightThemeImage", "darkThemeImage", "whiteImage"} {
		raw := images[key]
		var value string
		if json.Unmarshal(raw, &value) == nil && strings.HasPrefix(value, "https://") {
			return value
		}
		var sizes map[string]string
		if json.Unmarshal(raw, &sizes) == nil {
			for _, candidate := range sizes {
				if strings.HasPrefix(candidate, "https://") {
					return candidate
				}
			}
		}
	}
	return ""
}

func movieOfTheNightGetJSON(ctx context.Context, dataDir, apiKey, endpoint string, cacheTTL time.Duration, out any) error {
	cachePath, err := movieOfTheNightCachePath(dataDir, endpoint)
	if err != nil {
		return err
	}
	lockValue, _ := movieOfTheNightCacheLocks.LoadOrStore(cachePath, &sync.Mutex{})
	lock := lockValue.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()

	cached, cacheErr := readMovieOfTheNightCache(cachePath)
	if cacheErr == nil && (cacheTTL <= 0 || time.Since(cached.FetchedAt) < cacheTTL) {
		return json.Unmarshal(cached.Body, out)
	}
	if strings.TrimSpace(apiKey) == "" {
		if cacheErr == nil {
			return json.Unmarshal(cached.Body, out)
		}
		return fmt.Errorf("Movie of the Night API key is not configured")
	}

	body, fetchErr := movieOfTheNightFetchJSON(ctx, apiKey, endpoint)
	if fetchErr != nil {
		if cacheErr == nil {
			return json.Unmarshal(cached.Body, out)
		}
		return fetchErr
	}
	if err := json.Unmarshal(body, out); err != nil {
		if cacheErr == nil {
			return json.Unmarshal(cached.Body, out)
		}
		return fmt.Errorf("decode Movie of the Night response: %w", err)
	}
	if err := writeMovieOfTheNightCache(cachePath, endpoint, body); err != nil {
		// The fresh response can still be served if cache storage is temporarily unavailable.
		return nil
	}
	return nil
}

func fetchMovieOfTheNight(ctx context.Context, apiKey, endpoint string) ([]byte, error) {
	clients := []struct {
		baseURL string
		header  string
	}{
		{movieOfTheNightAPI, "X-API-Key"},
		{movieOfTheNightRapidAPI, "X-RapidAPI-Key"},
	}
	client := &http.Client{Timeout: 30 * time.Second}
	var lastErr error
	for _, target := range clients {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.baseURL+endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set(target.header, apiKey)
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 24<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return body, nil
		}
		lastErr = fmt.Errorf("Movie of the Night returned HTTP %d", resp.StatusCode)
		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			break
		}
	}
	if lastErr == nil {
		lastErr = errors.New("Movie of the Night request failed")
	}
	return nil, lastErr
}

func movieOfTheNightCachePath(dataDir, endpoint string) (string, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return "", fmt.Errorf("persistent data directory is not configured")
	}
	sum := sha256.Sum256([]byte(endpoint))
	return filepath.Join(dataDir, movieOfTheNightCacheDir, hex.EncodeToString(sum[:])+".json"), nil
}

func readMovieOfTheNightCache(path string) (movieOfTheNightCacheEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return movieOfTheNightCacheEntry{}, err
	}
	var entry movieOfTheNightCacheEntry
	if err := json.Unmarshal(raw, &entry); err != nil || len(entry.Body) == 0 {
		if err == nil {
			err = errors.New("empty cache body")
		}
		return movieOfTheNightCacheEntry{}, err
	}
	return entry, nil
}

func writeMovieOfTheNightCache(path, endpoint string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(movieOfTheNightCacheEntry{FetchedAt: time.Now().UTC(), Endpoint: endpoint, Body: body})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".motn-cache-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

type movieOfTheNightChangeState struct {
	LastSuccessfulAt time.Time         `json:"last_successful_at"`
	WindowFrom       int64             `json:"window_from"`
	Pending          bool              `json:"pending"`
	Cursors          map[string]string `json:"cursors,omitempty"`
	Done             map[string]bool   `json:"done,omitempty"`
	RetryAt          time.Time         `json:"retry_at,omitempty"`
	NeedsInvalidate  bool              `json:"needs_invalidate,omitempty"`
}

type movieOfTheNightChangesResponse struct {
	Changes    []json.RawMessage `json:"changes"`
	HasMore    bool              `json:"hasMore"`
	NextCursor string            `json:"nextCursor"`
}

// RefreshMovieOfTheNightChanges checks the country-wide movie change feed at most once a
// week. It walks changes with cursors, persists progress, then invalidates only saved search
// pages for that country when the upstream catalogue has changed.
func RefreshMovieOfTheNightChanges(ctx context.Context, dataDir, apiKey, country string) error {
	country = strings.ToLower(strings.TrimSpace(country))
	if !validMovieOfTheNightCountry(country) {
		return fmt.Errorf("invalid country code")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil
	}
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return fmt.Errorf("persistent data directory is not configured")
	}
	statePath := filepath.Join(dataDir, movieOfTheNightCacheDir, "changes-"+country+".json")
	lockValue, _ := movieOfTheNightCacheLocks.LoadOrStore(statePath, &sync.Mutex{})
	lock := lockValue.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()

	state := movieOfTheNightChangeState{}
	if raw, err := os.ReadFile(statePath); err == nil {
		if err := json.Unmarshal(raw, &state); err != nil {
			return fmt.Errorf("decode Movie of the Night change state: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if state.Pending {
		if state.Cursors == nil {
			state.Cursors = make(map[string]string)
		}
		if state.Done == nil {
			state.Done = make(map[string]bool)
		}
	}
	now := time.Now().UTC()
	if !state.Pending && !state.LastSuccessfulAt.IsZero() && now.Sub(state.LastSuccessfulAt) < movieOfTheNightCacheTTL {
		return nil
	}
	if state.Pending && now.Before(state.RetryAt) {
		return nil
	}
	if !state.Pending {
		from := now.Add(-30 * 24 * time.Hour)
		if !state.LastSuccessfulAt.IsZero() {
			from = state.LastSuccessfulAt
			if from.Before(now.Add(-30 * 24 * time.Hour)) {
				from = now.Add(-30 * 24 * time.Hour)
			}
		} else {
			state.NeedsInvalidate = true
		}
		state.WindowFrom = from.Unix()
		state.Pending = true
		state.Cursors = make(map[string]string)
		state.Done = make(map[string]bool)
	}

	for _, changeType := range []string{"new", "updated", "removed"} {
		if state.Done[changeType] {
			continue
		}
		query := url.Values{}
		query.Set("country", country)
		query.Set("change_type", changeType)
		query.Set("item_type", "show")
		query.Set("show_type", "movie")
		query.Set("from", strconv.FormatInt(state.WindowFrom, 10))
		query.Set("output_language", "tr")
		if cursor := state.Cursors[changeType]; cursor != "" {
			query.Set("cursor", cursor)
		}
		endpoint := "/changes?" + query.Encode()
		var result movieOfTheNightChangesResponse
		if err := movieOfTheNightGetJSON(ctx, dataDir, apiKey, endpoint, movieOfTheNightCacheTTL, &result); err != nil {
			state.RetryAt = now.Add(15 * time.Minute)
			_ = writeMovieOfTheNightChangeState(statePath, state)
			return err
		}
		if len(result.Changes) > 0 {
			state.NeedsInvalidate = true
		}
		if result.HasMore && result.NextCursor != "" {
			state.Cursors[changeType] = result.NextCursor
		} else {
			state.Done[changeType] = true
			delete(state.Cursors, changeType)
		}
		state.RetryAt = now.Add(15 * time.Minute)
		if err := writeMovieOfTheNightChangeState(statePath, state); err != nil {
			return err
		}
	}

	if state.NeedsInvalidate {
		if err := invalidateMovieOfTheNightSearchCache(dataDir, country); err != nil {
			return err
		}
	}
	allDone := state.Done["new"] && state.Done["updated"] && state.Done["removed"]
	if allDone {
		state.LastSuccessfulAt = now
		state.Pending = false
		state.RetryAt = time.Time{}
		state.Cursors = nil
		state.Done = nil
		state.NeedsInvalidate = false
	}
	return writeMovieOfTheNightChangeState(statePath, state)
}

func writeMovieOfTheNightChangeState(path string, state movieOfTheNightChangeState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".motn-changes-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func invalidateMovieOfTheNightSearchCache(dataDir, country string) error {
	directory := filepath.Join(dataDir, movieOfTheNightCacheDir)
	entries, err := os.ReadDir(directory)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		cached, err := readMovieOfTheNightCache(path)
		if err != nil || !strings.HasPrefix(cached.Endpoint, "/shows/search/filters?") {
			continue
		}
		parsed, err := url.Parse(cached.Endpoint)
		if err != nil || parsed.Query().Get("country") != country {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func validMovieOfTheNightCountry(value string) bool {
	return len(value) == 2 && value[0] >= 'a' && value[0] <= 'z' && value[1] >= 'a' && value[1] <= 'z'
}

func validMovieOfTheNightCatalog(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
