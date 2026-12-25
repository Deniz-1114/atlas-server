// Package stremio exposes Atlas Server's playable catalogs as a Stremio addon.
// It bridges live TV, the existing TMDB/provider resolver, local media, and radio
// to Stremio's manifest/catalog/meta/stream protocol.
package stremio

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"anthology-dav/config"
	"anthology-dav/live"
	"anthology-dav/media"
	"anthology-dav/providers"
	"anthology-dav/stream"
)

const (
	liveType        = "tv"
	otherType       = "other"
	idPrefix        = "atlas:"
	manifestVersion = "1.1.0"
	maxCatalogItems = 500
)

const (
	catalogLive       = "atlas-live"
	catalogFavorites  = "atlas-live-favorites"
	catalogRadio      = "atlas-radio"
	catalogLocalVideo = "atlas-local-video"
	catalogLocalAudio = "atlas-local-audio"
	catalogMovieTrend = "atlas-movie-trending"
	catalogMoviePop   = "atlas-movie-popular"
	catalogMovieTop   = "atlas-movie-top-rated"
	catalogMovieLib   = "atlas-movie-library"
	catalogSeriesPop  = "atlas-series-popular"
	catalogSeriesTop  = "atlas-series-top-rated"
	catalogSeriesLib  = "atlas-series-library"
	catalogAnimePop   = "atlas-anime-popular"
	catalogAnimeLib   = "atlas-anime-library"
)

// Handler serves a Stremio addon. An empty base URL is resolved per request.
type Handler struct {
	baseURL  string
	resolver *stream.MultiResolver
}

func NewHandler(baseURL string, resolvers ...*stream.MultiResolver) *Handler {
	h := &Handler{baseURL: strings.TrimSpace(baseURL)}
	if len(resolvers) > 0 {
		h.resolver = resolvers[0]
	}
	return h
}

type Manifest struct {
	ID            string        `json:"id"`
	Version       string        `json:"version"`
	Name          string        `json:"name"`
	Description   string        `json:"description"`
	Types         []string      `json:"types"`
	Resources     []interface{} `json:"resources"`
	Catalogs      []Catalog     `json:"catalogs"`
	IDPrefixes    []string      `json:"idPrefixes,omitempty"`
	BehaviorHints BehaviorHints `json:"behaviorHints,omitempty"`
}

type Catalog struct {
	Type  string         `json:"type"`
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Extra []CatalogExtra `json:"extra,omitempty"`
}

type CatalogExtra struct {
	Name       string   `json:"name"`
	IsRequired bool     `json:"isRequired,omitempty"`
	Options    []string `json:"options,omitempty"`
}

type BehaviorHints struct {
	// This addon can serve live channels but does not provide schedule data in
	// Stremio's EPG protocol, so it must not advertise itself as an EPG source.
	EPGProvider bool `json:"epgProvider"`
}

type MetaPreview struct {
	ID            string         `json:"id"`
	Type          string         `json:"type"`
	Name          string         `json:"name"`
	Poster        string         `json:"poster,omitempty"`
	PosterShape   string         `json:"posterShape,omitempty"`
	Description   string         `json:"description,omitempty"`
	Logo          string         `json:"logo,omitempty"`
	Background    string         `json:"background,omitempty"`
	ReleaseInfo   string         `json:"releaseInfo,omitempty"`
	Genres        []string       `json:"genres,omitempty"`
	Runtime       string         `json:"runtime,omitempty"`
	Rating        string         `json:"rating,omitempty"`
	Videos        []Video        `json:"videos,omitempty"`
	Trailers      []Trailer      `json:"trailers,omitempty"`
	Cast          []string       `json:"cast,omitempty"`
	Director      string         `json:"director,omitempty"`
	BehaviorHints map[string]any `json:"behaviorHints,omitempty"`
}

type Trailer struct {
	Source string `json:"source"`
	Type   string `json:"type"`
}

type Video struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Season    int    `json:"season,omitempty"`
	Episode   int    `json:"episode,omitempty"`
	Released  string `json:"released,omitempty"`
	Overview  string `json:"overview,omitempty"`
	Thumbnail string `json:"thumbnail,omitempty"`
}

type Subtitle struct {
	ID   string `json:"id"`
	URL  string `json:"url"`
	Lang string `json:"lang"`
}

type StreamEntry struct {
	Name          string               `json:"name,omitempty"`
	Title         string               `json:"title,omitempty"`
	URL           string               `json:"url,omitempty"`
	Description   string               `json:"description,omitempty"`
	Subtitles     []Subtitle           `json:"subtitles,omitempty"`
	BehaviorHints *StreamBehaviorHints `json:"behaviorHints,omitempty"`
}

// Stream preserves the historical internal name used by the live-only addon tests.
type Stream = StreamEntry

type StreamBehaviorHints struct {
	NotWebReady  bool          `json:"notWebReady,omitempty"`
	ProxyHeaders *ProxyHeaders `json:"proxyHeaders,omitempty"`
}

type ProxyHeaders struct{}

type itemRef struct {
	Kind    string
	ID      string
	Season  int
	Episode int
}

func (h *Handler) Manifest() Manifest {
	searchSkip := []CatalogExtra{{Name: "search"}, {Name: "skip"}}
	movieExtras := append(append([]CatalogExtra(nil), searchSkip...), CatalogExtra{Name: "genre", Options: []string{"Action", "Adventure", "Animation", "Comedy", "Crime", "Documentary", "Drama", "Family", "Fantasy", "History", "Horror", "Music", "Mystery", "Romance", "Science Fiction", "Thriller", "War", "Western"}})
	seriesExtras := append(append([]CatalogExtra(nil), searchSkip...), CatalogExtra{Name: "genre", Options: []string{"Action & Adventure", "Animation", "Comedy", "Crime", "Documentary", "Drama", "Family", "Kids", "Mystery", "News", "Reality", "Sci-Fi & Fantasy", "Soap", "Talk", "War & Politics", "Western"}})
	return Manifest{
		ID:          "app.atlas.server.stremio",
		Version:     manifestVersion,
		Name:        "Atlas Server",
		Description: "Atlas live TV, VOD providers, local media, radio, source choices and subtitle tracks.",
		Types:       []string{"movie", "series", "anime", "tv", otherType},
		Resources: []interface{}{
			"catalog", "meta", "stream",
			map[string]interface{}{"name": "subtitles", "types": []string{"movie", "series", "anime"}, "idPrefixes": []string{idPrefix}},
		},
		Catalogs: []Catalog{
			{Type: liveType, ID: catalogLive, Name: "Atlas Live TV", Extra: append(append([]CatalogExtra(nil), searchSkip...), CatalogExtra{Name: "group"})},
			{Type: liveType, ID: catalogFavorites, Name: "Atlas Live TV · Favorites", Extra: searchSkip},
			{Type: otherType, ID: catalogRadio, Name: "Atlas Internet Radio", Extra: searchSkip},
			{Type: "movie", ID: catalogMovieTrend, Name: "Atlas · Trending Movies", Extra: movieExtras},
			{Type: "movie", ID: catalogMoviePop, Name: "Atlas · Popular Movies", Extra: movieExtras},
			{Type: "movie", ID: catalogMovieTop, Name: "Atlas · Top Rated Movies", Extra: movieExtras},
			{Type: "movie", ID: catalogMovieLib, Name: "Atlas · Movie Library", Extra: searchSkip},
			{Type: "movie", ID: catalogLocalVideo, Name: "Atlas · Local Videos", Extra: searchSkip},
			{Type: "series", ID: catalogSeriesPop, Name: "Atlas · Popular Series", Extra: seriesExtras},
			{Type: "series", ID: catalogSeriesTop, Name: "Atlas · Top Rated Series", Extra: seriesExtras},
			{Type: "series", ID: catalogSeriesLib, Name: "Atlas · Series Library", Extra: searchSkip},
			{Type: "anime", ID: catalogAnimePop, Name: "Atlas · Popular Anime", Extra: searchSkip},
			{Type: "anime", ID: catalogAnimeLib, Name: "Atlas · Anime Library", Extra: searchSkip},
			{Type: otherType, ID: catalogLocalAudio, Name: "Atlas · Local Audio", Extra: searchSkip},
		},
		IDPrefixes:    []string{idPrefix},
		BehaviorHints: BehaviorHints{EPGProvider: false},
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.writeJSON(w, map[string]string{"error": "method not allowed"})
		return
	}

	path := strings.Trim(r.URL.Path, "/")
	if path == "manifest.json" {
		h.writeJSON(w, h.Manifest())
		return
	}
	parts := strings.Split(path, "/")
	if len(parts) > 0 && parts[0] == "stremio" {
		parts = parts[1:]
	}
	if len(parts) < 2 {
		h.writeJSON(w, map[string]string{"error": "unknown addon route"})
		return
	}
	if (parts[0] == "catalog" || parts[0] == "meta" || parts[0] == "stream" || parts[0] == "subtitles") && len(parts) < 3 {
		switch parts[0] {
		case "catalog":
			h.writeJSON(w, map[string]any{"metas": []MetaPreview{}})
		case "meta":
			h.writeJSON(w, map[string]any{"meta": nil})
		case "stream":
			h.writeJSON(w, map[string]any{"streams": []StreamEntry{}})
		case "subtitles":
			h.writeJSON(w, map[string]any{"subtitles": []Subtitle{}})
		}
		return
	}
	switch parts[0] {
	case "catalog":
		h.handleCatalog(w, r, parts)
	case "meta":
		h.handleMeta(w, r, parts)
	case "stream":
		h.handleStream(w, r, parts)
	case "subtitles":
		h.handleSubtitles(w, r, parts)
	default:
		h.writeJSON(w, map[string]string{"error": "unsupported resource"})
	}
}

func (h *Handler) handleCatalog(w http.ResponseWriter, r *http.Request, path []string) {
	if len(path) < 3 {
		h.writeJSON(w, map[string]any{"metas": []MetaPreview{}})
		return
	}
	typeName, catalogID := path[1], strings.TrimSuffix(path[2], ".json")
	search, skip := parseCatalogExtras(strings.Join(path[3:], "/"))
	if search == "" || skip == 0 {
		idSearch, idSkip := parseCatalogExtras(path[2])
		if search == "" {
			search = idSearch
		}
		if skip == 0 {
			skip = idSkip
		}
	}
	if search == "" {
		search = strings.TrimSpace(r.URL.Query().Get("search"))
	}
	if skip == 0 {
		skip, _ = strconv.Atoi(r.URL.Query().Get("skip"))
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	metas := make([]MetaPreview, 0)
	pagedTMDB := isTMDBCatalog(catalogID) && search == ""
	switch catalogID {
	case catalogLive, catalogFavorites:
		channels := live.GetVisibleChannels(ctx)
		if catalogID == catalogFavorites {
			fav := channels[:0]
			for _, ch := range channels {
				if ch.Favorite {
					fav = append(fav, ch)
				}
			}
			channels = fav
		}
		channels = filterChannels(channels, search)
		if group := firstNonEmpty(r.URL.Query().Get("group"), catalogExtraValue(r.URL.Path, "group")); group != "" {
			filtered := channels[:0]
			for _, ch := range channels {
				if strings.EqualFold(firstNonEmpty(ch.CustomGroup, ch.CleanGroup), group) {
					filtered = append(filtered, ch)
				}
			}
			channels = filtered
		}
		metas = make([]MetaPreview, 0, len(channels))
		for i := range channels {
			metas = append(metas, channelToPreview(&channels[i]))
		}
	case catalogRadio:
		for _, st := range media.ListRadioStations() {
			if st.Enabled && (search == "" || containsFold(st.Name+" "+st.Genre+" "+st.Country, search)) {
				metas = append(metas, radioToPreview(st))
			}
		}
	case catalogLocalVideo, catalogLocalAudio:
		kind := "video"
		if catalogID == catalogLocalAudio {
			kind = "audio"
		}
		for _, item := range media.ListItems(kind) {
			if search == "" || containsFold(item.Name+" "+item.Folder, search) {
				metas = append(metas, localMediaToPreview(item))
			}
		}
	case catalogMovieLib, catalogSeriesLib, catalogAnimeLib:
		kind := "movie"
		if catalogID == catalogSeriesLib {
			kind = "series"
		}
		if catalogID == catalogAnimeLib {
			kind = "anime"
		}
		if !config.Get().MultiUser {
			for _, item := range config.Library().GetByType(kind) {
				if search == "" || containsFold(item.Title+" "+item.Overview+" "+item.Year, search) {
					metas = append(metas, libraryToPreview(item))
				}
			}
		}
	default:
		results := h.tmdbCatalog(ctx, catalogID, typeName, search, skip, r)
		for _, result := range results {
			metas = append(metas, tmdbToPreview(result))
		}
	}

	if pagedTMDB {
		pageOffset := skip % 20
		if pageOffset < len(metas) {
			metas = metas[pageOffset:]
		} else {
			metas = []MetaPreview{}
		}
	} else if skip >= 0 && skip < len(metas) {
		metas = metas[skip:]
	} else if skip >= len(metas) && skip > 0 {
		metas = []MetaPreview{}
	}
	if len(metas) > maxCatalogItems {
		metas = metas[:maxCatalogItems]
	}
	h.writeJSON(w, map[string]any{"metas": metas})
}

func (h *Handler) tmdbCatalog(ctx context.Context, id, typeName, search string, skip int, r *http.Request) []providers.TMDBSearchResult {
	if search != "" {
		results, _ := providers.SearchTMDBUnified(ctx, search)
		want := catalogMediaType(id, typeName)
		out := make([]providers.TMDBSearchResult, 0, len(results))
		for _, item := range results {
			if want == "" || item.Type == want || (want == "series" && item.Type == "anime") {
				out = append(out, item)
			}
		}
		return out
	}
	page := skip/20 + 1
	if requested, _ := strconv.Atoi(r.URL.Query().Get("page")); requested > 0 {
		page = requested
	}
	if page < 1 {
		page = 1
	}
	genreName := firstNonEmpty(r.URL.Query().Get("genre"), catalogExtraValue(r.URL.Path, "genre"))
	genre := genreIDForName(typeName, genreName)
	category, mediaType := "trending", "movie"
	switch id {
	case catalogMoviePop:
		category, mediaType = "popular_movies", "movie"
	case catalogMovieTop:
		category, mediaType = "top_rated_movies", "movie"
	case catalogSeriesPop:
		category, mediaType = "popular_series", "series"
	case catalogSeriesTop:
		category, mediaType = "top_rated_series", "series"
	case catalogAnimePop:
		category, mediaType = "popular_anime", "anime"
	case catalogMovieTrend:
		category, mediaType = "trending", "movie"
	default:
		return nil
	}
	var results []providers.TMDBSearchResult
	if genre > 0 {
		results = providers.DiscoverTMDBCatalog(ctx, "", mediaType, genre, page)
	} else {
		results = providers.DiscoverTMDBCatalog(ctx, category, mediaType, 0, page)
	}
	filtered := make([]providers.TMDBSearchResult, 0, len(results))
	for _, item := range results {
		if item.Type == mediaType {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func isTMDBCatalog(id string) bool {
	switch id {
	case catalogMovieTrend, catalogMoviePop, catalogMovieTop, catalogSeriesPop, catalogSeriesTop, catalogAnimePop:
		return true
	default:
		return false
	}
}

func catalogMediaType(catalogID, requestedType string) string {
	switch catalogID {
	case catalogMovieTrend, catalogMoviePop, catalogMovieTop:
		return "movie"
	case catalogSeriesPop, catalogSeriesTop:
		return "series"
	case catalogAnimePop:
		return "anime"
	default:
		switch requestedType {
		case "movie", "series", "anime":
			return requestedType
		default:
			return ""
		}
	}
}

func genreIDForName(typeName, name string) int {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return 0
	}
	movie := map[string]int{"action": 28, "adventure": 12, "animation": 16, "comedy": 35, "crime": 80, "documentary": 99, "drama": 18, "family": 10751, "fantasy": 14, "history": 36, "horror": 27, "music": 10402, "mystery": 9648, "romance": 10749, "science fiction": 878, "thriller": 53, "war": 10752, "western": 37}
	tv := map[string]int{"action & adventure": 10759, "animation": 16, "comedy": 35, "crime": 80, "documentary": 99, "drama": 18, "family": 10751, "kids": 10762, "mystery": 9648, "news": 10763, "reality": 10764, "sci-fi & fantasy": 10765, "soap": soapGenreID, "talk": 10767, "war & politics": 10768, "western": 37}
	if typeName == "series" {
		return tv[name]
	}
	return movie[name]
}

// TMDB's TV genre id for soap is 10766.
const soapGenreID = 10766

func (h *Handler) handleMeta(w http.ResponseWriter, r *http.Request, path []string) {
	ref := parseItemRef(path[2])
	if !refMatchesType(ref, path[1]) {
		h.writeJSON(w, map[string]any{"meta": nil})
		return
	}
	if ref.Kind == "live" {
		ch := live.FindChannel(r.Context(), "tv:"+ref.ID)
		if ch == nil {
			h.writeJSON(w, map[string]any{"meta": nil})
			return
		}
		preview := channelToPreview(ch)
		preview.BehaviorHints = map[string]any{"isLive": true}
		h.writeJSON(w, map[string]any{"meta": preview})
		return
	}
	if ref.Kind == "radio" {
		for _, station := range media.ListRadioStations() {
			if station.ID == ref.ID && station.Enabled {
				h.writeJSON(w, map[string]any{"meta": radioToPreview(station)})
				return
			}
		}
		h.writeJSON(w, map[string]any{"meta": nil})
		return
	}
	if ref.Kind == "media" {
		if item, _, ok := media.ResolveItem(ref.ID); ok {
			h.writeJSON(w, map[string]any{"meta": localMediaToPreview(item)})
			return
		}
		h.writeJSON(w, map[string]any{"meta": nil})
		return
	}
	if ref.ID == "" || ref.TMDBID() <= 0 {
		h.writeJSON(w, map[string]any{"meta": nil})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	details, err := providers.GetTMDBDetails(ctx, ref.Kind, ref.TMDBID())
	if err != nil || details == nil {
		h.writeJSON(w, map[string]any{"meta": tmdbFallbackMeta(ref)})
		return
	}
	meta := tmdbDetailsToPreview(details, ref)
	if ref.Kind == "series" || ref.Kind == "anime" {
		videos := make([]Video, 0)
		seasonCount := 0
		for _, season := range details.Seasons {
			if season.SeasonNumber <= 0 || season.EpisodeCount <= 0 || seasonCount >= 30 {
				continue
			}
			seasonCount++
			episodes, e := providers.GetTMDBSeasonEpisodes(ctx, ref.TMDBID(), season.SeasonNumber)
			if e != nil {
				continue
			}
			for _, ep := range episodes {
				if len(videos) >= 500 {
					break
				}
				videos = append(videos, Video{
					ID:     fmt.Sprintf("%s%d:%d:%d", idPrefix+ref.Kind+":", ref.TMDBID(), ep.SeasonNumber, ep.EpisodeNumber),
					Title:  fmt.Sprintf("S%02dE%02d · %s", ep.SeasonNumber, ep.EpisodeNumber, firstNonEmpty(ep.Name, "Episode")),
					Season: ep.SeasonNumber, Episode: ep.EpisodeNumber,
					Released: ep.AirDate, Overview: ep.Overview,
					Thumbnail: tmdbImage("w500", ep.StillPath),
				})
			}
			if len(videos) >= 500 {
				break
			}
		}
		meta.Videos = videos
	}
	h.writeJSON(w, map[string]any{"meta": meta})
}

func (h *Handler) handleStream(w http.ResponseWriter, r *http.Request, path []string) {
	ref := parseItemRef(path[2])
	if !refMatchesType(ref, path[1]) {
		h.writeJSON(w, map[string]any{"streams": []StreamEntry{}})
		return
	}
	base := h.originFor(r)
	switch ref.Kind {
	case "live":
		ch := live.FindChannel(r.Context(), "tv:"+ref.ID)
		if ch == nil {
			h.writeJSON(w, map[string]any{"streams": []StreamEntry{}})
			return
		}
		streams := make([]StreamEntry, 0, 1+len(live.ChannelSourceChoices(*ch)))
		id := "tv:" + ref.ID
		streams = append(streams, StreamEntry{Name: "Atlas", Title: "Auto · " + firstNonEmpty(ch.Name, ref.ID), URL: base + "/live/stream?id=" + url.QueryEscape(id), Description: "Atlas automatic failover source", BehaviorHints: liveStreamHints()})
		for i, choice := range live.ChannelSourceChoices(*ch) {
			label := firstNonEmpty(strings.TrimSpace(choice.Label), fmt.Sprintf("Source %d", i+1))
			if choice.Pinned {
				label = "📌 " + label
			}
			streams = append(streams, StreamEntry{Name: label, Title: label, URL: fmt.Sprintf("%s/live/stream?id=%s&src=%d", base, url.QueryEscape(id), i), Description: hostOf(choice.URL), BehaviorHints: liveStreamHints()})
		}
		h.writeJSON(w, map[string]any{"streams": streams})
	case "radio":
		for _, station := range media.ListRadioStations() {
			if station.ID == ref.ID && station.Enabled {
				media.ReportRadioBrowserClick(r.Context(), station.UUID)
				h.writeJSON(w, map[string]any{"streams": []StreamEntry{{Name: "Atlas Radio", Title: station.Name, URL: station.URL, Description: firstNonEmpty(station.Genre, station.Country), BehaviorHints: liveStreamHints()}}})
				return
			}
		}
		h.writeJSON(w, map[string]any{"streams": []StreamEntry{}})
	case "media":
		item, _, ok := media.ResolveItem(ref.ID)
		if !ok {
			h.writeJSON(w, map[string]any{"streams": []StreamEntry{}})
			return
		}
		streamURL := fmt.Sprintf("%s/media/file/%s/%s", base, url.PathEscape(item.ID), url.PathEscape(item.Name))
		h.writeJSON(w, map[string]any{"streams": []StreamEntry{{Name: "Atlas Local", Title: item.Name, URL: streamURL, BehaviorHints: &StreamBehaviorHints{NotWebReady: true, ProxyHeaders: &ProxyHeaders{}}}}})
	case "movie", "series", "anime":
		if ref.TMDBID() <= 0 || h.resolver == nil {
			h.writeJSON(w, map[string]any{"streams": []StreamEntry{}})
			return
		}
		title, original, year := tmdbIdentity(ref.Kind, ref.TMDBID())
		if it, ok := config.Library().GetByTMDB(ref.Kind, ref.TMDBID()); ok {
			title, original, year = it.Title, it.OriginalTitle, it.Year
		}
		season, episode := ref.Season, ref.Episode
		if season <= 0 {
			season = 1
		}
		if episode <= 0 {
			episode = 1
		}
		streams := []StreamEntry{{Name: "Atlas Auto", Title: "Automatic · multi-provider", URL: resolverURL(base, ref.Kind, ref.TMDBID(), title, original, year, season, episode, "", "auto", "auto"), Description: "Atlas chooses a working provider, quality and audio track", Subtitles: subtitleTracks(base, ref, title, original, year), BehaviorHints: liveStreamHints()}}
		for _, providerID := range stream.CandidateProvidersForType(ref.Kind) {
			p, ok := providers.GetByID(providerID)
			if !ok {
				continue
			}
			streams = append(streams, StreamEntry{Name: p.Name(), Title: p.Name() + " · Auto", URL: resolverURL(base, ref.Kind, ref.TMDBID(), title, original, year, season, episode, p.ID(), "auto", "auto"), Description: "Provider-specific fallback; availability varies by title", Subtitles: subtitleTracks(base, ref, title, original, year), BehaviorHints: liveStreamHints()})
		}
		for _, pref := range []struct{ audio, quality, label string }{{"sub", "auto", "Original / subtitled"}, {"dub", "auto", "Dubbed"}, {"en_dub", "auto", "English dub"}, {"auto", "1080p", "1080p"}, {"auto", "720p", "720p"}} {
			streams = append(streams, StreamEntry{Name: "Atlas Auto", Title: "Atlas Auto · " + pref.label, URL: resolverURL(base, ref.Kind, ref.TMDBID(), title, original, year, season, episode, "", pref.audio, pref.quality), Description: "Alternative audio or quality preference", Subtitles: subtitleTracks(base, ref, title, original, year), BehaviorHints: liveStreamHints()})
		}
		h.writeJSON(w, map[string]any{"streams": streams})
	default:
		h.writeJSON(w, map[string]any{"streams": []StreamEntry{}})
	}
}

func (h *Handler) handleSubtitles(w http.ResponseWriter, r *http.Request, path []string) {
	ref := parseItemRef(path[2])
	if !refMatchesType(ref, path[1]) {
		h.writeJSON(w, map[string]any{"subtitles": []Subtitle{}})
		return
	}
	if ref.Kind != "movie" && ref.Kind != "series" && ref.Kind != "anime" || ref.TMDBID() <= 0 {
		h.writeJSON(w, map[string]any{"subtitles": []Subtitle{}})
		return
	}
	title, original, year := tmdbIdentity(ref.Kind, ref.TMDBID())
	if item, ok := config.Library().GetByTMDB(ref.Kind, ref.TMDBID()); ok {
		title, original, year = item.Title, item.OriginalTitle, item.Year
	}
	h.writeJSON(w, map[string]any{"subtitles": subtitleTracks(h.originFor(r), ref, title, original, year)})
}

func resolverURL(base, kind string, id int, title, original, year string, season, episode int, provider, audio, quality string) string {
	q := url.Values{}
	q.Set("type", kind)
	q.Set("tmdb_id", strconv.Itoa(id))
	q.Set("title", title)
	q.Set("original_title", original)
	q.Set("year", year)
	q.Set("season", strconv.Itoa(season))
	q.Set("episode", strconv.Itoa(episode))
	q.Set("audio", audio)
	q.Set("quality", quality)
	if provider != "" {
		q.Set("provider", provider)
	}
	return base + "/stream/resolve?" + q.Encode()
}

func subtitleTracks(base string, ref itemRef, title, original, year string) []Subtitle {
	if ref.Kind == "movie" || ref.Kind == "series" || ref.Kind == "anime" {
		out := make([]Subtitle, 0, 2)
		for _, lang := range []string{"tr", "en"} {
			q := url.Values{}
			q.Set("type", ref.Kind)
			q.Set("tmdb_id", strconv.Itoa(ref.TMDBID()))
			q.Set("title", title)
			q.Set("original_title", original)
			q.Set("year", year)
			q.Set("season", strconv.Itoa(max(1, ref.Season)))
			q.Set("episode", strconv.Itoa(max(1, ref.Episode)))
			q.Set("lang", lang)
			q.Set("format", "vtt")
			out = append(out, Subtitle{ID: "atlas-" + lang, URL: base + "/sub/resolve?" + q.Encode(), Lang: lang})
		}
		return out
	}
	return nil
}

func tmdbIdentity(kind string, id int) (title, original, year string) {
	if item, ok := config.Library().GetByTMDB(kind, id); ok {
		return item.Title, item.OriginalTitle, item.Year
	}
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	d, err := providers.GetTMDBDetails(ctx, kind, id)
	if err != nil || d == nil {
		return "", "", ""
	}
	return d.Title, d.OriginalTitle, d.Year
}

func (h *Handler) originFor(r *http.Request) string {
	if h.baseURL != "" {
		return strings.TrimSuffix(h.baseURL, "/")
	}
	forwardedProto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	isHTTPS := r.TLS != nil || strings.EqualFold(strings.TrimSpace(forwardedProto), "https")
	scheme := "http"
	if isHTTPS {
		scheme = "https"
	}
	host := r.Host
	low := strings.ToLower(host)
	if strings.HasPrefix(low, "127.0.0.1") || strings.HasPrefix(low, "localhost") || strings.HasPrefix(low, "[::1]") {
		if p := portFromHost(host); p > 0 {
			if lan := config.DetectLANAddressesWithScheme(p, isHTTPS); lan.PrimaryURL != "" {
				return strings.TrimSuffix(lan.PrimaryURL, "/")
			}
		}
	}
	return scheme + "://" + host
}

func channelToPreview(ch *live.Channel) MetaPreview {
	rawID := strings.TrimPrefix(ch.ID, "tv:")
	name := firstNonEmpty(ch.CustomName, ch.Name, rawID)
	desc := "Atlas Server · live TV"
	if n := len(live.ChannelSourceChoices(*ch)); n > 1 {
		desc = fmt.Sprintf("Atlas Server · %d sources", n)
	}
	return MetaPreview{ID: idPrefix + "live:" + rawID, Type: liveType, Name: name, Poster: ch.Logo, Logo: ch.Logo, PosterShape: "landscape", Description: desc, ReleaseInfo: firstNonEmpty(ch.CustomGroup, ch.CleanGroup), BehaviorHints: map[string]any{"isLive": true}}
}

func tmdbToPreview(item providers.TMDBSearchResult) MetaPreview {
	kind := item.Type
	if kind != "series" && kind != "anime" {
		kind = "movie"
	}
	return MetaPreview{ID: fmt.Sprintf("%s%s:%d", idPrefix, kind, item.ID), Type: kind, Name: firstNonEmpty(item.Title, item.OriginalTitle), Poster: item.PosterURL, PosterShape: "poster", Description: item.Overview, Background: item.BackdropURL, ReleaseInfo: item.Year, Rating: ratingString(item.Rating)}
}

func libraryToPreview(item config.LibraryItem) MetaPreview {
	kind := item.Type
	if kind != "series" && kind != "anime" {
		kind = "movie"
	}
	return MetaPreview{ID: fmt.Sprintf("%s%s:%d", idPrefix, kind, item.TMDBID), Type: kind, Name: item.Title, Poster: item.PosterURL, PosterShape: "poster", Description: item.Overview, Background: item.BackdropURL, ReleaseInfo: item.Year}
}

func tmdbDetailsToPreview(d *providers.TMDBFullDetails, ref itemRef) MetaPreview {
	genres := append([]string(nil), d.Genres...)
	m := MetaPreview{ID: fmt.Sprintf("%s%s:%d", idPrefix, ref.Kind, ref.TMDBID()), Type: ref.Kind, Name: d.Title, Poster: d.PosterURL, PosterShape: "poster", Description: d.Overview, Background: d.BackdropURL, ReleaseInfo: d.Year, Genres: genres, Rating: ratingString(d.Rating)}
	if d.Runtime > 0 {
		m.Runtime = fmt.Sprintf("%d min", d.Runtime)
	}
	if d.TrailerKey != "" {
		m.Trailers = []Trailer{{Source: d.TrailerKey, Type: "Trailer"}}
	}
	for _, person := range d.Cast {
		if name := strings.TrimSpace(person.Name); name != "" {
			m.Cast = append(m.Cast, name)
		}
	}
	m.Director = d.Director
	return m
}

func tmdbFallbackMeta(ref itemRef) *MetaPreview {
	if it, ok := config.Library().GetByTMDB(ref.Kind, ref.TMDBID()); ok {
		m := libraryToPreview(it)
		return &m
	}
	return nil
}

func radioToPreview(st media.RadioStation) MetaPreview {
	return MetaPreview{ID: idPrefix + "radio:" + st.ID, Type: otherType, Name: st.Name, Poster: st.Logo, Logo: st.Logo, PosterShape: "square", Description: strings.TrimSpace(st.Genre + " · " + st.Country), ReleaseInfo: st.Codec}
}

func localMediaToPreview(item media.Item) MetaPreview {
	kind := otherType
	if item.Kind == "video" {
		kind = "movie"
	}
	return MetaPreview{ID: idPrefix + "media:" + item.ID, Type: kind, Name: item.Name, PosterShape: "square", Description: item.Folder, ReleaseInfo: item.Kind}
}

func refMatchesType(ref itemRef, typeName string) bool {
	switch ref.Kind {
	case "live":
		return typeName == "tv"
	case "movie", "series", "anime":
		return typeName == ref.Kind
	case "radio":
		return typeName == otherType
	case "media":
		return typeName == otherType || typeName == "movie"
	default:
		return false
	}
}

func parseItemRef(raw string) itemRef {
	raw = strings.TrimSuffix(raw, ".json")
	// Stremio may percent-encode colons in IDs embedded in resource paths.
	// URL.Path is normally decoded by net/http, but accepting an encoded ID here
	// also makes direct handler use and proxy-preserved paths behave consistently.
	if decoded, err := url.PathUnescape(raw); err == nil {
		raw = decoded
	}
	raw = strings.TrimPrefix(raw, idPrefix)
	parts := strings.Split(raw, ":")
	if len(parts) == 0 {
		return itemRef{}
	}
	switch parts[0] {
	case "live":
		return itemRef{Kind: "live", ID: strings.Join(parts[1:], ":")}
	case "radio":
		return itemRef{Kind: "radio", ID: strings.Join(parts[1:], ":")}
	case "media":
		return itemRef{Kind: "media", ID: strings.Join(parts[1:], ":")}
	case "movie", "series", "anime":
		ref := itemRef{Kind: parts[0]}
		if len(parts) > 1 {
			ref.ID = parts[1]
		}
		if len(parts) > 2 {
			ref.Season, _ = strconv.Atoi(parts[2])
		}
		if len(parts) > 3 {
			ref.Episode, _ = strconv.Atoi(parts[3])
		}
		return ref
	default:
		// Legacy live IDs from older installed addon versions were atlas:<channel>.
		if raw != "" {
			return itemRef{Kind: "live", ID: strings.TrimPrefix(raw, "tv:")}
		}
		return itemRef{}
	}
}

func (r itemRef) TMDBID() int { id, _ := strconv.Atoi(r.ID); return id }

// channelIDFromPath is retained for callers/tests that use the original live-only
// ID form; newer IDs identify the item kind explicitly (atlas:live:<channel>).
func channelIDFromPath(path []string) string {
	if len(path) < 3 {
		return ""
	}
	ref := parseItemRef(path[2])
	if ref.Kind != "live" || ref.ID == "" {
		return ""
	}
	return "tv:" + strings.TrimPrefix(ref.ID, "tv:")
}

func catalogExtraValue(segment, name string) string {
	segment = strings.TrimSuffix(segment, ".json")
	for _, pathPart := range strings.Split(segment, "/") {
		for _, pair := range strings.Split(pathPart, "&") {
			key, value, ok := strings.Cut(pair, "=")
			if !ok || strings.TrimSpace(key) != name {
				continue
			}
			decoded, err := url.QueryUnescape(value)
			if err == nil {
				return strings.TrimSpace(decoded)
			}
		}
	}
	return ""
}

func parseCatalogExtras(segment string) (search string, skip int) {
	segment = strings.TrimSuffix(segment, ".json")
	for _, pathPart := range strings.Split(segment, "/") {
		for _, pair := range strings.Split(pathPart, "&") {
			key, value, ok := strings.Cut(pair, "=")
			if !ok {
				continue
			}
			decoded, _ := url.QueryUnescape(value)
			switch strings.TrimSpace(key) {
			case "search":
				search = strings.TrimSpace(decoded)
			case "skip":
				if n, e := strconv.Atoi(decoded); e == nil && n > 0 {
					skip = n
				}
			}
		}
	}
	return
}

func filterChannels(channels []live.Channel, query string) []live.Channel {
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(terms) == 0 {
		return channels
	}
	out := make([]live.Channel, 0, len(channels))
	for _, ch := range channels {
		if containsFold(ch.Name+" "+ch.ID+" "+ch.CleanGroup+" "+ch.CustomName+" "+ch.CustomGroup, strings.Join(terms, " ")) {
			out = append(out, ch)
		}
	}
	return out
}

func containsFold(haystack, query string) bool {
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	low := strings.ToLower(haystack)
	for _, term := range terms {
		if !strings.Contains(low, term) {
			return false
		}
	}
	return true
}

func tmdbImage(size, path string) string {
	if path == "" {
		return ""
	}
	return "https://image.tmdb.org/t/p/" + size + path
}
func ratingString(r float64) string {
	if r <= 0 {
		return ""
	}
	return strconv.FormatFloat(r, 'f', 1, 64)
}
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
func liveStreamHints() *StreamBehaviorHints {
	return &StreamBehaviorHints{NotWebReady: true, ProxyHeaders: &ProxyHeaders{}}
}
func portFromHost(host string) int {
	_, p, ok := strings.Cut(host, ":")
	if !ok {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(p))
	return n
}
func hostOf(raw string) string {
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || u.Host == "" {
		return raw
	}
	return u.Host
}

func (h *Handler) writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	_ = enc.Encode(v)
}
