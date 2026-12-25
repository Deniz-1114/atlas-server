package web

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"anthology-dav/auth"
	"anthology-dav/config"
	"anthology-dav/live"
	"anthology-dav/media"
	"anthology-dav/providers"
	"anthology-dav/stream"
	"anthology-dav/vfs"
	"anthology-dav/youtube"
)

//go:embed assets/logo.png
var atlasLogoPNG []byte

//go:embed assets/favicon.ico
var atlasFaviconICO []byte

// Handler serves the Atlas Web UI and its JSON APIs.
type Handler struct {
	cfg      *config.Config
	cache    *vfs.MemoryCache
	resolver *stream.MultiResolver
	liveMgr  *live.Manager
	proxy    *stream.ProxyHandler
	ytMu     sync.Mutex
	ytStore  *youtube.Store
	ytErr    error
}

// NewHandler creates a new Web UI Handler.
func NewHandler(cfg *config.Config, cache *vfs.MemoryCache, resolver *stream.MultiResolver) *Handler {
	return &Handler{
		cfg:      cfg,
		cache:    cache,
		resolver: resolver,
		proxy:    stream.NewProxyHandler(cfg, cache),
	}
}

// SetLiveServices wires the Live TV manager and shared stream proxy handler into the Web UI handler.
func (h *Handler) SetLiveServices(mgr *live.Manager, proxy *stream.ProxyHandler) {
	h.liveMgr = mgr
	if proxy != nil {
		h.proxy = proxy
	}
}

func (h *Handler) getLiveManager() *live.Manager {
	if h.liveMgr == nil {
		h.liveMgr = live.NewManager()
	}
	return h.liveMgr
}

// ServeHTTP handles root "/" requests, static embedded assets or routes to APIs.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(glassmorphismHTML))
		return
	}
	if r.URL.Path == "/logo.png" || r.URL.Path == "/assets/logo.png" {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(atlasLogoPNG)
		return
	}
	if r.URL.Path == "/favicon.ico" || r.URL.Path == "/assets/favicon.ico" {
		w.Header().Set("Content-Type", "image/x-icon")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(atlasFaviconICO)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		h.HandleAPI(w, r)
		return
	}
	http.NotFound(w, r)
}

// HandleAPI routes /api/... endpoints.
func (h *Handler) HandleAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS, DELETE")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Atlas-Token, X-File-Name")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api")
	switch {
	case strings.HasPrefix(path, "/youtube/"):
		h.handleYouTubeAPI(w, r, path)
	case path == "/auth/register" && r.Method == http.MethodPost:
		h.handleAuthRegister(w, r)
	case path == "/auth/login" && r.Method == http.MethodPost:
		h.handleAuthLogin(w, r)
	case path == "/auth/logout" && r.Method == http.MethodPost:
		h.handleAuthLogout(w, r)
	case path == "/auth/me" && r.Method == http.MethodGet:
		h.handleAuthMe(w, r)
	case path == "/search":
		h.handleSearch(w, r)
	case path == "/sources":
		h.handleDiscoverSources(w, r)
	case path == "/library" && r.Method == http.MethodGet:
		h.handleLibraryList(w, r)
	case path == "/library/add" && r.Method == http.MethodPost:
		h.handleLibraryAdd(w, r)
	case (path == "/library/remove" && r.Method == http.MethodPost) || (path == "/library" && r.Method == http.MethodDelete):
		h.handleLibraryRemove(w, r)
	case path == "/library/provider" && r.Method == http.MethodPost:
		h.handleLibraryProvider(w, r)
	case path == "/providers":
		h.handleProviders(w, r)
	case path == "/movieofthenight/services" && r.Method == http.MethodGet:
		h.handleMovieOfTheNightServices(w, r)
	case path == "/movieofthenight/movies" && r.Method == http.MethodGet:
		h.handleMovieOfTheNightMovies(w, r)
	case path == "/settings/movieofthenight-key" && r.Method == http.MethodGet:
		h.handleMovieOfTheNightKeyStatus(w, r)
	case path == "/settings/movieofthenight-key" && r.Method == http.MethodPut:
		h.handleMovieOfTheNightKeySave(w, r)
	case path == "/settings/movieofthenight-key" && r.Method == http.MethodDelete:
		h.handleMovieOfTheNightKeyDelete(w, r)
	case path == "/music/search" || path == "/music/resolve" || strings.HasPrefix(path, "/music/stream"):
		h.HandleMusicAPI(w, r, path)
	case path == "/status":
		h.handleStatus(w, r)
	case path == "/live/channels" && r.Method == http.MethodGet:
		h.handleLiveChannels(w, r)
	case path == "/live/sources" && r.Method == http.MethodGet:
		h.handleLiveSources(w, r)
	case path == "/live/epg" && r.Method == http.MethodGet:
		h.handleLiveEPG(w, r)
	case path == "/live/extra-sources" && r.Method == http.MethodGet:
		h.handleLiveExtraSources(w, r)
	case path == "/live/extra-sources" && (r.Method == http.MethodPut || r.Method == http.MethodPost):
		h.handleLiveExtraSourcesUpdate(w, r)
	case path == "/live/extra-sources/upload" && r.Method == http.MethodPost:
		h.handleLiveExtraSourcesUpload(w, r)
	case strings.HasPrefix(path, "/live/extra-sources/") && r.Method == http.MethodDelete:
		h.handleLiveExtraSourcesDelete(w, r, strings.TrimPrefix(path, "/live/extra-sources/"))
	case path == "/live/reload" && r.Method == http.MethodPost:
		h.handleLiveReload(w, r)
	case path == "/live/logo" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		h.handleLiveLogo(w, r)
	case path == "/live/health" && r.Method == http.MethodGet:
		h.handleLiveHealth(w, r)
	case path == "/live/health/check" && r.Method == http.MethodPost:
		h.handleLiveHealthCheck(w, r)
	case strings.HasPrefix(path, "/live/sources/") && r.Method == http.MethodGet:
		h.handleLiveChannelSources(w, r, strings.TrimPrefix(path, "/live/sources/"))
	case path == "/clients" && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		h.handleClients(w, r)
	case path == "/live/prefs" && r.Method == http.MethodGet:
		h.handleLivePrefsList(w, r)
	case path == "/live/prefs/bulk" && r.Method == http.MethodPost:
		h.handleLivePrefsBulk(w, r)
	case strings.HasPrefix(path, "/live/prefs/") && (r.Method == http.MethodPut || r.Method == http.MethodPost):
		h.handleLivePrefUpdate(w, r, strings.TrimPrefix(path, "/live/prefs/"))
	case strings.HasPrefix(path, "/live/prefs/") && r.Method == http.MethodDelete:
		h.handleLivePrefDelete(w, r, strings.TrimPrefix(path, "/live/prefs/"))
	case path == "/live/epg/status" && r.Method == http.MethodGet:
		h.handleLiveEPGStatus(w, r)
	case path == "/live/epg/refresh" && r.Method == http.MethodPost:
		h.handleLiveEPGRefresh(w, r)
	case path == "/live/scheduler" && r.Method == http.MethodGet:
		h.handleLiveSchedulerStatus(w, r)
	case path == "/backup" && r.Method == http.MethodGet:
		h.handleBackupExport(w, r)
	case path == "/backup/restore" && r.Method == http.MethodPost:
		h.handleBackupRestore(w, r)
	case path == "/ui-prefs" && r.Method == http.MethodGet:
		h.handleUIPrefsGet(w, r)
	case path == "/ui-prefs" && (r.Method == http.MethodPut || r.Method == http.MethodPost):
		h.handleUIPrefsUpdate(w, r)
	case path == "/media" && r.Method == http.MethodGet:
		h.handleMediaList(w, r)
	case path == "/media/upload" && r.Method == http.MethodPost:
		h.handleMediaUpload(w, r)
	case strings.HasPrefix(path, "/media/") && r.Method == http.MethodDelete:
		h.handleMediaDelete(w, r, strings.TrimPrefix(path, "/media/"))
	case path == "/radio" && r.Method == http.MethodGet:
		h.handleRadioDirectoryList(w, r)
	case path == "/radio" && r.Method == http.MethodPost:
		h.handleRadioAdd(w, r)
	case path == "/radio/browse" && r.Method == http.MethodGet:
		h.handleRadioBrowse(w, r)
	case path == "/radio/catalog/refresh" && r.Method == http.MethodPost:
		h.handleRadioCatalogRefresh(w, r)
	case path == "/radio/country" && (r.Method == http.MethodGet || r.Method == http.MethodPut || r.Method == http.MethodPost):
		h.handleRadioCountry(w, r)
	case strings.HasPrefix(path, "/radio/import/") && r.Method == http.MethodPost:
		h.handleRadioImport(w, r, strings.TrimPrefix(path, "/radio/import/"))
	case strings.HasPrefix(path, "/radio/click/") && r.Method == http.MethodPost:
		h.handleRadioClick(w, r, strings.TrimPrefix(path, "/radio/click/"))
	case strings.HasPrefix(path, "/radio/") && (r.Method == http.MethodPut || r.Method == http.MethodPost):
		h.handleRadioUpdate(w, r, strings.TrimPrefix(path, "/radio/"))
	case strings.HasPrefix(path, "/radio/") && r.Method == http.MethodDelete:
		h.handleRadioDelete(w, r, strings.TrimPrefix(path, "/radio/"))
	case path == "/tmdb/home" && r.Method == http.MethodGet:
		h.handleTMDBHome(w, r)
	case path == "/tmdb/details" && r.Method == http.MethodGet:
		h.handleTMDBDetails(w, r)
	case path == "/tmdb/season" && r.Method == http.MethodGet:
		h.handleTMDBSeason(w, r)
	case path == "/tmdb/discover" && r.Method == http.MethodGet:
		h.handleTMDBDiscover(w, r)
	case path == "/tmdb/person" && r.Method == http.MethodGet:
		h.handleTMDBPerson(w, r)
	default:
		http.Error(w, `{"error":"endpoint not found"}`, http.StatusNotFound)
	}
}

func (h *Handler) handleAuthRegister(w http.ResponseWriter, r *http.Request) {
	if !h.cfg.MultiUser {
		http.Error(w, `{"error":"çok kullanıcılı mod aktif değil"}`, http.StatusBadRequest)
		return
	}
	if !h.cfg.AllowRegistration {
		http.Error(w, `{"error":"yeni kullanıcı kaydı şu anda kapalıdır"}`, http.StatusForbidden)
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":"geçersiz veri"}`, http.StatusBadRequest)
		return
	}
	u, err := auth.DB().Register(body.Username, body.Password)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusBadRequest)
		return
	}
	sess, err := auth.DB().CreateSession(u.ID)
	if err == nil {
		http.SetCookie(w, &http.Cookie{
			Name:     "anthology_session",
			Value:    sess.Token,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   30 * 24 * 3600,
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "ok",
		"user": map[string]any{
			"id":       u.ID,
			"username": u.Username,
		},
		"token": sess.Token,
	})
}

func (h *Handler) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if !h.cfg.MultiUser {
		http.Error(w, `{"error":"çok kullanıcılı mod aktif değil"}`, http.StatusBadRequest)
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":"geçersiz veri"}`, http.StatusBadRequest)
		return
	}
	u, err := auth.DB().Authenticate(body.Username, body.Password)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusUnauthorized)
		return
	}
	sess, err := auth.DB().CreateSession(u.ID)
	if err == nil {
		http.SetCookie(w, &http.Cookie{
			Name:     "anthology_session",
			Value:    sess.Token,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			MaxAge:   30 * 24 * 3600,
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "ok",
		"user": map[string]any{
			"id":       u.ID,
			"username": u.Username,
		},
		"token": sess.Token,
	})
}

func (h *Handler) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("anthology_session"); err == nil && c.Value != "" {
		_ = auth.DB().DeleteSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "anthology_session",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func (h *Handler) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	if !h.cfg.MultiUser {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"multi_user": false,
			"user":       map[string]string{"username": "local"},
		})
		return
	}
	u := auth.ExtractWebUser(r)
	if u == nil {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"multi_user":     true,
			"user":           nil,
			"login_required": true,
		})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"multi_user": true,
		"user": map[string]any{
			"id":       u.ID,
			"username": u.Username,
		},
	})
}

func (h *Handler) handleSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		_ = json.NewEncoder(w).Encode([]providers.TMDBSearchResult{})
		return
	}

	results, err := providers.SearchTMDBUnified(r.Context(), query)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(results)
}

func (h *Handler) handleDiscoverSources(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	mediaType := strings.ToLower(strings.TrimSpace(q.Get("type")))
	tmdbID, _ := strconv.Atoi(q.Get("tmdb_id"))
	title := strings.TrimSpace(q.Get("title"))
	origTitle := strings.TrimSpace(q.Get("original_title"))
	year := strings.TrimSpace(q.Get("year"))
	season, _ := strconv.Atoi(strings.TrimSpace(q.Get("season")))
	episode, _ := strconv.Atoi(strings.TrimSpace(q.Get("episode")))

	if season <= 0 {
		season = 1
	}
	if episode <= 0 {
		episode = 1
	}

	sources := h.resolver.DiscoverSources(r.Context(), mediaType, tmdbID, title, origTitle, year, season, episode)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"sources": sources,
	})
}

func (h *Handler) handleLibraryList(w http.ResponseWriter, r *http.Request) {
	if h.cfg.MultiUser {
		u := auth.ExtractWebUser(r)
		if u == nil {
			http.Error(w, `{"error":"unauthorized","login_required":true}`, http.StatusUnauthorized)
			return
		}
		items, err := auth.DB().GetUserLibrary(u.ID)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
			return
		}
		if items == nil {
			items = []config.LibraryItem{}
		}
		_ = json.NewEncoder(w).Encode(items)
		return
	}
	items := config.Library().All()
	_ = json.NewEncoder(w).Encode(items)
}

func (h *Handler) handleLibraryAdd(w http.ResponseWriter, r *http.Request) {
	var item config.LibraryItem
	if err := json.NewDecoder(r.Body).Decode(&item); err != nil {
		http.Error(w, `{"error":"invalid json body"}`, http.StatusBadRequest)
		return
	}
	if item.Title == "" || item.TMDBID <= 0 {
		http.Error(w, `{"error":"missing title or tmdb_id"}`, http.StatusBadRequest)
		return
	}
	if item.Type == "" {
		item.Type = "movie"
	}

	if h.cfg.MultiUser {
		u := auth.ExtractWebUser(r)
		if u == nil {
			http.Error(w, `{"error":"unauthorized","login_required":true}`, http.StatusUnauthorized)
			return
		}
		if err := auth.DB().AddUserLibraryItem(u.ID, item); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
			return
		}
		if saved, ok := auth.DB().GetUserLibraryItemByTMDB(u.ID, item.Type, item.TMDBID); ok {
			providers.PrewarmLibraryItemMetadata(r.Context(), saved)
			if len(saved.Seasons) > 0 {
				_ = auth.DB().UpdateUserItemSeasons(u.ID, saved.ID, saved.Seasons, saved.AltTitles)
			}
			item = *saved
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "item": item})
		return
	}

	if err := config.Library().Add(item); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
		return
	}

	if saved, ok := config.Library().GetByTMDB(item.Type, item.TMDBID); ok {
		providers.PrewarmLibraryItemMetadata(r.Context(), &saved)
		item = saved
	}

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "item": item})
}

func (h *Handler) handleLibraryRemove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == "" {
		// Try query param
		body.ID = r.URL.Query().Get("id")
	}
	if body.ID == "" {
		http.Error(w, `{"error":"missing id"}`, http.StatusBadRequest)
		return
	}

	if h.cfg.MultiUser {
		u := auth.ExtractWebUser(r)
		if u == nil {
			http.Error(w, `{"error":"unauthorized","login_required":true}`, http.StatusUnauthorized)
			return
		}
		if err := auth.DB().RemoveUserLibraryItem(u.ID, body.ID); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "removed": body.ID})
		return
	}

	if err := config.Library().Remove(body.ID); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "removed": body.ID})
}

func (h *Handler) handleLibraryProvider(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID       string `json:"id"`
		Provider string `json:"provider"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == "" {
		http.Error(w, `{"error":"missing id or provider"}`, http.StatusBadRequest)
		return
	}

	if h.cfg.MultiUser {
		u := auth.ExtractWebUser(r)
		if u == nil {
			http.Error(w, `{"error":"unauthorized","login_required":true}`, http.StatusUnauthorized)
			return
		}
		if err := auth.DB().UpdateUserProvider(u.ID, body.ID, body.Provider); err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "provider": body.Provider})
		return
	}

	if err := config.Library().UpdateProvider(body.ID, body.Provider); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "provider": body.Provider})
}

func (h *Handler) handleProviders(w http.ResponseWriter, r *http.Request) {
	all := providers.All()
	type ProvInfo struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Title    string `json:"title"`
		Category string `json:"category"`
		Icon     string `json:"icon"`
		Domain   string `json:"domain"`
	}
	var list []ProvInfo
	for _, p := range all {
		id := strings.ToLower(p.ID())
		cat := "Genel"
		cleanTitle := p.Name()
		icon := "bolt"
		domain := ""

		switch id {
		// Anime
		case "animecix":
			cat, cleanTitle, icon, domain = "Anime", "AnimeciX", "anime", "animecix.tv"
		case "anizium":
			cat, cleanTitle, icon, domain = "Anime", "Anizium", "anime", "anizium.co"
		case "sonanime":
			cat, cleanTitle, icon, domain = "Anime", "SonAnime", "anime", "sonanime.com"
		case "animom":
			cat, cleanTitle, icon, domain = "Anime", "AniMom", "anime", "animom.org"
		case "seicode":
			cat, cleanTitle, icon, domain = "Anime", "SeiCode", "anime", "seicode.net"
		case "asyaanimeleri":
			cat, cleanTitle, icon, domain = "Anime", "AsyaAnimeleri", "anime", "asyaanimeleri.top"

		// Diziler
		case "diziboxizle":
			cat, cleanTitle, icon, domain = "Dizi", "DiziBox", "tv", "diziboxizle.com"
		case "diziyou":
			cat, cleanTitle, icon, domain = "Dizi", "DiziYou", "tv", "diziyou.one"
		case "dizimom":
			cat, cleanTitle, icon, domain = "Dizi", "DiziMom", "tv", "dizimom.diy"
		case "dizipod":
			cat, cleanTitle, icon, domain = "Dizi", "DiziPod", "tv", "dizipod.com"
		case "dizibak":
			cat, cleanTitle, icon, domain = "Dizi", "DiziBak", "tv", "dizibak.net"
		case "yabancidizi":
			cat, cleanTitle, icon, domain = "Dizi", "Yabancı Dizi", "tv", "yabancidizi.news"
		case "puhutv":
			cat, cleanTitle, icon, domain = "Dizi", "PuhuTV", "tv", "puhutv.com"
		case "trdiziizle":
			cat, cleanTitle, icon, domain = "Dizi", "TrDiziİzle", "tv", "trdiziizle.tv"
		case "tvdiziler":
			cat, cleanTitle, icon, domain = "Dizi", "TvDiziler", "tv", "tvdiziler.tv"
		case "anthology_diziler":
			cat, cleanTitle, icon, domain = "Dizi", "Anthology Dizi Arşivi", "folder", "github.com/falsisdev/anthology"

		// Filmler
		case "hdfilmcehennemi":
			cat, cleanTitle, icon, domain = "Film", "HDFilmCehennemi (.is)", "film", "hdfilmcehennemi.is"
		case "hdfilmcehennemi_stremio":
			cat, cleanTitle, icon, domain = "Film", "HDFilmCehennemi Stremio (.nl)", "film", "hdfilmcehennemi.nl"
		case "filmmodu":
			cat, cleanTitle, icon, domain = "Film", "FilmModu", "film", "filmmodu.one"
		case "hdfilmizle":
			cat, cleanTitle, icon, domain = "Film", "HDFilmİzle", "film", "hdfilmizle.vip"
		case "hdfilmdelisi":
			cat, cleanTitle, icon, domain = "Film", "HDFilmDelisi", "film", "hdfilmdelisi.one"
		case "kultfilmler":
			cat, cleanTitle, icon, domain = "Film", "Kült Filmler", "film", "kultfilmler.net"
		case "liderfilmizle":
			cat, cleanTitle, icon, domain = "Film", "LiderFilmİzle", "film", "liderfilmizle.vip"
		case "setfilmizle":
			cat, cleanTitle, icon, domain = "Film", "SetFilmİzle", "film", "setfilmizle.ltd"
		case "vidlink":
			cat, cleanTitle, icon, domain = "Film", "VidLink Cloud", "cloud", "vidlink.pro"
		case "vidmody":
			cat, cleanTitle, icon, domain = "Film", "Vidmody", "film", "vidmody.com"
		case "webteizle":
			cat, cleanTitle, icon, domain = "Film", "Webteİzle", "film", "webteizle.info"
		case "youtube_dizifilm":
			cat, cleanTitle, icon, domain = "Film", "YouTube Dizi & Film", "play", "youtube.com"
		case "anthology_m3u":
			cat, cleanTitle, icon, domain = "Film", "Anthology M3U Arşivi", "folder", "github.com/falsisdev/anthology"
		default:
			cat, cleanTitle, icon, domain = "Diğer", p.Name(), "bolt", ""
		}

		list = append(list, ProvInfo{
			ID:       p.ID(),
			Name:     p.Name(),
			Title:    cleanTitle,
			Category: cat,
			Icon:     icon,
			Domain:   domain,
		})
	}
	_ = json.NewEncoder(w).Encode(list)
}

func (h *Handler) handleStatus(w http.ResponseWriter, r *http.Request) {
	libCount := len(config.Library().All())
	var curUser *auth.User
	if h.cfg.MultiUser {
		curUser = auth.ExtractWebUser(r)
		if curUser != nil {
			items, _ := auth.DB().GetUserLibrary(curUser.ID)
			libCount = len(items)
		} else {
			libCount = 0
		}
	}
	lan := config.DetectLANAddressesWithScheme(h.cfg.Port, h.cfg.TLSEnabled)
	liveCount := len(live.GetChannels(r.Context()))
	localMediaCount := len(media.ListItems(""))
	radioCount := media.CountEnabledRadioStations()
	resp := map[string]any{
		"status":               "ok",
		"version":              config.AppVersion,
		"tls_enabled":          h.cfg.TLSEnabled,
		"admin_token_required": h.cfg.AdminTokenActive,
		"apple_silicon":        true,
		"providers_count":      providers.Count(),
		"library_count":        libCount,
		"live_channels_count":  liveCount,
		"local_media_count":    localMediaCount,
		"radio_stations_count": radioCount,
		"webdav_root":          lan.PrimaryURL + "/dav/",
		"live_webdav_root":     lan.PrimaryURL + "/dav/" + vfs.FolderLiveTV + "/",
		"playlist_url":         lan.PrimaryURL + "/playlist.m3u",
		"live_playlist_url":    lan.PrimaryURL + "/live.m3u",
		"media_playlist_url":   lan.PrimaryURL + "/media.m3u",
		"radio_playlist_url":   lan.PrimaryURL + "/radio.m3u",
		"lan":                  lan,
		"multi_user":           h.cfg.MultiUser,
		"ui_prefs":             GetDefaultUIPrefs(),
	}
	for key, value := range currentBuildMetadata() {
		resp[key] = value
	}
	if curUser != nil {
		resp["user"] = map[string]any{
			"id":       curUser.ID,
			"username": curUser.Username,
		}
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func currentBuildMetadata() map[string]any {
	metadata := map[string]any{}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return metadata
	}
	metadata["go_version"] = info.GoVersion
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			metadata["build_revision"] = setting.Value
		case "vcs.time":
			metadata["build_time"] = setting.Value
		case "vcs.modified":
			metadata["build_modified"] = setting.Value == "true"
		}
	}
	return metadata
}

func (h *Handler) clientBaseURL(r *http.Request) string {
	useTLS := (r != nil && r.TLS != nil) ||
		(h.cfg != nil && h.cfg.TLSEnabled) ||
		(r != nil && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"))
	scheme := "http"
	if useTLS {
		scheme = "https"
	}
	baseURL := h.cfg.BaseURL
	reqHost := ""
	if r != nil {
		reqHost = strings.TrimSpace(r.Host)
	}
	if reqHost != "" {
		lowHost := strings.ToLower(reqHost)
		if strings.HasPrefix(lowHost, "127.0.0.1") || strings.HasPrefix(lowHost, "localhost") || strings.HasPrefix(lowHost, "[::1]") {
			lan := config.DetectLANAddressesWithScheme(h.cfg.Port, useTLS)
			if lan.PrimaryIP != "" && lan.PrimaryIP != "127.0.0.1" && (h.cfg.Host == "" || h.cfg.Host == "0.0.0.0" || h.cfg.Host == "::") {
				return lan.PrimaryURL
			}
			return scheme + "://" + reqHost
		}
		return scheme + "://" + reqHost
	}
	return baseURL
}

func (h *Handler) handleLiveChannels(w http.ResponseWriter, r *http.Request) {
	includeHidden := r.URL.Query().Get("include_hidden") == "1" || strings.EqualFold(r.URL.Query().Get("include_hidden"), "true")
	rawChannels := live.GetChannels(r.Context())
	channels := live.ApplyChannelPrefs(rawChannels, includeHidden)
	prefsSummary := live.GetChannelPrefsSummary()

	groupOrder := make([]string, 0, 12)
	groupCounts := make(map[string]int)
	for _, ch := range channels {
		if _, exists := groupCounts[ch.CleanGroup]; !exists {
			groupOrder = append(groupOrder, ch.CleanGroup)
		}
		groupCounts[ch.CleanGroup]++
	}
	type groupInfo struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	groups := make([]groupInfo, 0, len(groupOrder))
	for _, g := range groupOrder {
		groups = append(groups, groupInfo{Name: g, Count: groupCounts[g]})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":         "ok",
		"total":          len(channels),
		"total_raw":      len(rawChannels),
		"hidden_count":   prefsSummary.HiddenCount,
		"favorite_count": prefsSummary.FavoriteCount,
		"renamed_count":  prefsSummary.RenamedCount,
		"groups":         groups,
		"channels":       channels,
	})
}

func (h *Handler) handleLiveSources(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		http.Error(w, `{"error":"missing id parameter"}`, http.StatusBadRequest)
		return
	}
	ch, sources := h.getLiveManager().DiscoverChannelSources(r.Context(), id)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"channel": ch,
		"sources": sources,
	})
}

func (h *Handler) handleLiveExtraSources(w http.ResponseWriter, r *http.Request) {
	_ = live.GetChannels(r.Context())
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":      "ok",
		"config":      live.GetExtraSourcesConfig(),
		"stats":       live.GetCatalogStats(),
		"presets":     live.BuiltinExtraSources(),
		"epg_regions": live.BuiltinEPGRegions(),
		"epg_status":  live.GetEPGStatus(),
		"scheduler":   live.GetSchedulerStatus(),
		"prefs":       live.GetChannelPrefsSummary(),
	})
}

func (h *Handler) handleLiveReload(w http.ResponseWriter, r *http.Request) {
	_, stats := live.ReloadChannels(r.Context())
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "ok",
		"stats":  stats,
	})
}

func (h *Handler) handleLiveExtraSourcesUpdate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 512*1024)
	var cfg live.ExtraSourcesConfig
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Geçersiz JSON yapılandırması"})
		return
	}
	for i := range cfg.CustomSources {
		if cfg.CustomSources[i].Kind == "" {
			cfg.CustomSources[i].Kind = "url"
		}
		if cfg.CustomSources[i].Kind == "url" && !live.IsValidExtraHTTPURL(cfg.CustomSources[i].URL) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "Geçersiz http:// veya https:// liste adresi"})
			return
		}
	}
	for _, eu := range cfg.CustomEPGURLs {
		if !live.IsValidExtraHTTPURL(eu) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "Geçersiz http:// veya https:// EPG adresi"})
			return
		}
	}
	if err := live.SetExtraSourcesConfig(cfg); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_, stats := live.ReloadChannels(r.Context())
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":      "ok",
		"config":      live.GetExtraSourcesConfig(),
		"stats":       stats,
		"presets":     live.BuiltinExtraSources(),
		"epg_regions": live.BuiltinEPGRegions(),
		"epg_status":  live.GetEPGStatus(),
		"scheduler":   live.GetSchedulerStatus(),
		"prefs":       live.GetChannelPrefsSummary(),
	})
}

func (h *Handler) handleLiveExtraSourcesUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 7*1024*1024)
	var payload struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Dosya okunamadı veya 6 MB sınırını aşıyor"})
		return
	}
	src, err := live.SaveCustomM3UFile(payload.Name, payload.Content)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	cfg := live.GetExtraSourcesConfig()
	cfg.CustomSources = append(cfg.CustomSources, src)
	if err := live.SetExtraSourcesConfig(cfg); err != nil {
		live.DeleteCustomM3UFile(src.FileName)
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_, stats := live.ReloadChannels(r.Context())
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"source":  src,
		"config":  live.GetExtraSourcesConfig(),
		"stats":   stats,
		"presets": live.BuiltinExtraSources(),
	})
}

func (h *Handler) handleLiveExtraSourcesDelete(w http.ResponseWriter, r *http.Request, rawID string) {
	id, err := url.PathUnescape(strings.TrimSpace(rawID))
	if err != nil || id == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Eksik liste kimliği"})
		return
	}
	cfg, removed, err := live.RemoveCustomSourceByID(id)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	if !removed {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Liste bulunamadı"})
		return
	}
	_, stats := live.ReloadChannels(r.Context())
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"config":  cfg,
		"stats":   stats,
		"presets": live.BuiltinExtraSources(),
	})
}

// liveLogoAllowedHosts are the hosts the Bulgarian logo table points at. The
// endpoint is restricted to them so it can never be used to fetch arbitrary URLs.
var liveLogoAllowedHosts = map[string]bool{
	"i.imgur.com":                true,
	"i.postimg.cc":               true,
	"i.ibb.co":                   true,
	"upload.wikimedia.org":       true,
	"thumb.wikimedia.org":        true,
	"static.wikia.nocookie.net":  true,
	"rmtv.bg":                    true,
	"tvsb.bg":                    true,
}

// handleLiveLogo serves a channel logo through our own origin (/live/logo?id=...),
// so M3U players are not made to hot-link third-party image hosts. Anything that
// is not an allow-listed http(s) image URL falls back to a transparent 1x1 PNG.
func (h *Handler) handleLiveLogo(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		id = strings.TrimSpace(r.URL.Query().Get("channel"))
	}

	logoURL := ""
	if id != "" {
		for _, ch := range live.GetVisibleChannels(r.Context()) {
			if strings.EqualFold(ch.ID, id) || (!strings.HasPrefix(id, "tv:") && strings.EqualFold(ch.ID, "tv:"+id)) {
				logoURL = strings.TrimSpace(ch.Logo)
				break
			}
		}
	}

	if u, err := url.Parse(logoURL); err == nil && u.Host != "" && liveLogoAllowedHosts[strings.ToLower(u.Hostname())] {
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err == nil {
			req.Header.Set("User-Agent", h.cfg.UserAgent)
			req.Header.Set("Accept", "image/*")
			if resp, err := (&http.Client{Timeout: 6 * time.Second}).Do(req); err == nil {
				defer resp.Body.Close()
				ct := resp.Header.Get("Content-Type")
				if resp.StatusCode == http.StatusOK && strings.HasPrefix(ct, "image/") {
					w.Header().Set("Content-Type", ct)
					w.Header().Set("Cache-Control", "public, max-age=86400")
					w.Header().Set("Access-Control-Allow-Origin", "*")
					w.WriteHeader(http.StatusOK)
					if r.Method != http.MethodHead {
						_, _ = io.Copy(w, io.LimitReader(resp.Body, 2*1024*1024))
					}
					return
				}
			}
		}
	}

	// 1x1 transparent PNG keeps channel grids tidy when a logo is unavailable.
	blank, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(blank)
	}
}

func (h *Handler) handleLiveHealth(w http.ResponseWriter, r *http.Request) {
	channels := live.GetChannels(r.Context())
	snap := live.GetStreamHealthSnapshot()
	channelHealth := live.BuildChannelHealthMap(channels)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":         "ok",
		"summary":        snap.Summary,
		"channel_health": channelHealth,
	})
}

func (h *Handler) handleLiveHealthCheck(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1" || strings.EqualFold(r.URL.Query().Get("force"), "true")
	summary := live.StartStreamHealthCheck(force)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"summary": summary,
	})
}

func (h *Handler) handleLivePrefsList(w http.ResponseWriter, r *http.Request) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"summary": live.GetChannelPrefsSummary(),
		"prefs":   live.GetChannelPrefs(),
	})
}

func (h *Handler) handleLivePrefUpdate(w http.ResponseWriter, r *http.Request, rawID string) {
	id, err := url.PathUnescape(strings.TrimSpace(rawID))
	if err != nil || id == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Eksik kanal kimliği"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
	var pref live.ChannelPref
	if err := json.NewDecoder(r.Body).Decode(&pref); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Geçersiz kanal tercihi JSON verisi"})
		return
	}
	saved, err := live.UpdateChannelPref(id, pref)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"id":      id,
		"pref":    saved,
		"summary": live.GetChannelPrefsSummary(),
	})
}

// handleClients reports which players are connected to the server and what they
// have been asking for. Read-only: it is a view of live.NoteClientRequest state.
func (h *Handler) handleClients(w http.ResponseWriter, r *http.Request) {
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("reset")), "1") && r.Method == http.MethodPost {
		live.ResetClients()
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"clients": live.GetClientsSnapshot(),
	})
}

// handleLiveChannelSources lists the stream URLs a channel carries, which is what
// the app's per-channel source picker shows. The pinned one is first and flagged.
func (h *Handler) handleLiveChannelSources(w http.ResponseWriter, r *http.Request, rawID string) {
	id, err := url.PathUnescape(strings.TrimSpace(rawID))
	if err != nil || id == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Eksik kanal kimliği"})
		return
	}
	ch := live.FindChannel(r.Context(), id)
	if ch == nil {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Kanal bulunamadı"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":   "ok",
		"id":       ch.ID,
		"name":     ch.Name,
		"preferred": ch.PreferredSource,
		"sources":  live.ChannelSourceChoices(*ch),
	})
}

func (h *Handler) handleLivePrefDelete(w http.ResponseWriter, r *http.Request, rawID string) {
	id, err := url.PathUnescape(strings.TrimSpace(rawID))
	if err != nil || id == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Eksik kanal kimliği"})
		return
	}
	if err := live.DeleteChannelPref(id); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"summary": live.GetChannelPrefsSummary(),
	})
}

func (h *Handler) handleLivePrefsBulk(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
	var payload struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Geçersiz istek"})
		return
	}
	act := strings.ToLower(strings.TrimSpace(payload.Action))
	if act != "hide_geo" && act != "hide_dead" && act != "unhide_all" && act != "reset_all" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Desteklenmeyen toplu işlem"})
		return
	}
	channels := live.GetChannels(r.Context())
	affected, err := live.ApplyBulkChannelPrefAction(channels, act)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":   "ok",
		"affected": affected,
		"summary":  live.GetChannelPrefsSummary(),
	})
}

func (h *Handler) handleLiveEPGStatus(w http.ResponseWriter, r *http.Request) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"epg":     live.GetEPGStatus(),
		"regions": live.BuiltinEPGRegions(),
	})
}

func (h *Handler) handleLiveEPGRefresh(w http.ResponseWriter, r *http.Request) {
	st := live.RefreshEPG(r.Context())
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "ok",
		"epg":    st,
	})
}

func (h *Handler) handleLiveSchedulerStatus(w http.ResponseWriter, r *http.Request) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":    "ok",
		"scheduler": live.GetSchedulerStatus(),
	})
}

func (h *Handler) backupDataDir() string {
	if h.cfg != nil && strings.TrimSpace(h.cfg.LibraryPath) != "" {
		return filepath.Dir(h.cfg.LibraryPath)
	}
	return ""
}

func (h *Handler) handleUIPrefsGet(w http.ResponseWriter, r *http.Request) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "ok",
		"prefs":  GetDefaultUIPrefs(),
	})
}

func (h *Handler) handleUIPrefsUpdate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4*1024)
	var body UIPrefs
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid ui prefs json"})
		return
	}
	saved := SetDefaultUIPrefs(body.Theme, body.Palette, body.Lang)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "ok",
		"prefs":  saved,
	})
}

func (h *Handler) handleBackupExport(w http.ResponseWriter, r *http.Request) {
	bundle, err := live.ExportBackupBundle(h.backupDataDir())
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	if r.URL.Query().Get("download") == "1" {
		fname := fmt.Sprintf("atlas-server-backup-%s.json", time.Now().UTC().Format("20060102"))
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fname))
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(bundle)
}

func (h *Handler) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 18*1024*1024)
	var bundle live.ServerBackupBundle
	if err := json.NewDecoder(r.Body).Decode(&bundle); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Geçersiz yedek JSON dosyası"})
		return
	}
	summary, err := live.ImportBackupBundle(h.backupDataDir(), bundle)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	if summary.RadioStationsRestored {
		media.SetDataDir(h.backupDataDir())
		media.ReloadRadioState()
	}
	_, stats := live.ReloadChannels(r.Context())
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":    "ok",
		"restored":  summary,
		"config":    live.GetExtraSourcesConfig(),
		"stats":     stats,
		"presets":   live.BuiltinExtraSources(),
		"scheduler": live.GetSchedulerStatus(),
		"prefs":     live.GetChannelPrefsSummary(),
	})
}

// HandleLiveM3U dynamically generates an IPTV M3U8 playlist (/live.m3u & /live.m3u8)
// backed by Anthology's Live TV catalog, Kool.ws pools, and Sports platform resolvers.
func (h *Handler) HandleLiveM3U(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="atlas-canli-tv.m3u"`)
	} else {
		w.Header().Set("Content-Disposition", `inline; filename="atlas-canli-tv.m3u"`)
	}

	if h.cfg.MultiUser {
		u := auth.ExtractWebUser(r)
		if u == nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="Atlas Live TV"`)
			http.Error(w, "#EXTM3U\n#EXTINF:-1,Yetkisiz Erisim - Lutfen kullanici adi ve sifrenizi girin\n", http.StatusUnauthorized)
			return
		}
	}

	baseURL := h.clientBaseURL(r)
	q := r.URL.Query()
	filterGroup := strings.ToLower(strings.TrimSpace(q.Get("group")))
	filterQuery := strings.ToLower(strings.TrimSpace(q.Get("q")))
	preferredSource := strings.TrimSpace(q.Get("source"))
	// ?sources=all lists every alternative a channel has as its own entry, so the
	// player's own source switcher can cycle them. Default stays one entry per
	// channel: players that do not group duplicates would otherwise show the same
	// channel several times.
	includeAllSources := func() bool {
		v := strings.ToLower(strings.TrimSpace(q.Get("sources")))
		return v == "all" || v == "1" || v == "true"
	}()

	channels := live.GetVisibleChannels(r.Context())
	var sb strings.Builder
	sb.WriteString("#EXTM3U\n")

	for _, ch := range channels {
		groupLabel := ch.CleanGroup
		if ch.Favorite && ch.CustomGroup == "" {
			groupLabel = live.FavoriteGroupLabel
		}
		if filterGroup != "" && !strings.Contains(strings.ToLower(ch.Group+" "+ch.CleanGroup+" "+groupLabel), filterGroup) {
			continue
		}
		if filterQuery != "" && !strings.Contains(strings.ToLower(ch.Name+" "+ch.ID), filterQuery) {
			continue
		}
		cleanTitle := strings.ReplaceAll(ch.Name, ",", " ")
		// BG channels recover their logo from an embedded table of external URLs
		// (i.imgur.com, wikimedia, …). Players fetch tvg-logo directly, so point
		// them at our own origin instead of hot-linking third-party hosts.
		logoURL := strings.TrimSpace(ch.Logo)
		if strings.HasPrefix(logoURL, "http://") || strings.HasPrefix(logoURL, "https://") {
			logoURL = fmt.Sprintf("%s/live/logo?id=%s", baseURL, url.QueryEscape(ch.ID))
		}
		streamURL := fmt.Sprintf("%s/live/stream?id=%s", baseURL, url.QueryEscape(ch.ID))
		if preferredSource != "" {
			streamURL += "&source=" + url.QueryEscape(preferredSource)
		}

		if !includeAllSources {
			sb.WriteString(fmt.Sprintf("#EXTINF:-1 tvg-id=\"%s\" tvg-name=\"%s\" tvg-logo=\"%s\" group-title=\"%s\",%s\n%s\n",
				strings.TrimPrefix(ch.ID, "tv:"), cleanTitle, logoURL, groupLabel, cleanTitle, streamURL))
			continue
		}

		// One entry per source. The first one is the plain entry (the resolver's
		// own pick, or the pin); mirrors carry the source name in the title so a
		// player that shows duplicates still lets a person tell them apart.
		sb.WriteString(fmt.Sprintf("#EXTINF:-1 tvg-id=\"%s\" tvg-name=\"%s\" tvg-logo=\"%s\" group-title=\"%s\",%s\n%s\n",
			strings.TrimPrefix(ch.ID, "tv:"), cleanTitle, logoURL, groupLabel, cleanTitle, streamURL))
		for idx, mirror := range live.ChannelSourceChoices(ch) {
			if strings.TrimSpace(mirror.URL) == "" || mirror.URL == strings.TrimSpace(ch.PreferredSource) {
				continue
			}
			label := strings.ReplaceAll(cleanTitle+" · "+mirror.Label, ",", " ")
			mirrorURL := fmt.Sprintf("%s/live/stream?id=%s&src=%s", baseURL, url.QueryEscape(ch.ID), strconv.Itoa(idx))
			sb.WriteString(fmt.Sprintf("#EXTINF:-1 tvg-id=\"%s_%d\" tvg-name=\"%s\" tvg-logo=\"%s\" group-title=\"%s\",%s\n%s\n",
				strings.TrimPrefix(ch.ID, "tv:"), idx+1, label, logoURL, groupLabel, label, mirrorURL))
		}
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(sb.String()))
}

// HandleLiveStream resolves and proxies a Live TV channel stream (/live/stream?id=...&source=...).
func (h *Handler) HandleLiveStream(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.WriteHeader(http.StatusOK)
		return
	}

	q := r.URL.Query()
	id := strings.TrimSpace(q.Get("id"))
	if id == "" {
		id = strings.TrimSpace(q.Get("channel"))
	}
	if id == "" {
		http.Error(w, "missing id parameter", http.StatusBadRequest)
		return
	}
	source := strings.TrimSpace(q.Get("source"))
	// ?src=<n> addresses one of the channel's sources by index, which is how the
	// playlist's "all sources" entries point at their mirror (the URL itself is
	// never exposed in the playlist).
	if rawIdx := strings.TrimSpace(q.Get("src")); rawIdx != "" {
		if idx, convErr := strconv.Atoi(rawIdx); convErr == nil {
			if ch := live.FindChannel(r.Context(), id); ch != nil {
				if choices := live.ChannelSourceChoices(*ch); idx >= 0 && idx < len(choices) && choices[idx].URL != "" {
					source = choices[idx].URL
				}
			}
		}
	}

	res, err := h.getLiveManager().ResolveChannel(r.Context(), id, source)
	if err != nil || res == nil || res.Primary.URL == "" {
		msg := "no live stream sources resolved"
		if err != nil {
			msg = err.Error()
		}
		http.Error(w, msg, http.StatusBadGateway)
		return
	}

	if err := h.proxy.ServeLiveStreamResult(w, r, res); err != nil {
		// A scraped channel's signed URL can die before the server thinks it
		// has: re-resolve it once and retry before reporting the failure. The
		// headers are only written when a candidate actually fails, so nothing
		// has reached the client yet.
		if fresh, ok := live.RefreshScrapedChannelStream(r.Context(), res.Primary.URL); ok && fresh != nil && fresh.URL != "" {
			retry := &providers.StreamResult{Primary: *fresh, Alternates: res.Alternates}
			if retryErr := h.proxy.ServeLiveStreamResult(w, r, retry); retryErr == nil {
				return
			} else {
				err = retryErr
			}
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
	}
}

func appendPlaylistAuthToken(rawURL, token string) string {
	if strings.TrimSpace(token) == "" {
		return rawURL
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	query := parsed.Query()
	query.Set("token", token)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// HandlePlaylistM3U dynamically generates an M3U8 playlist (/playlist.m3u & /playlist.m3u8)
// for VLC (Android, iOS, Desktop), IINA, PotPlayer, and IPTV players that lack a WebDAV browser.
func (h *Handler) HandlePlaylistM3U(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="atlas-kutuphane.m3u"`)
	} else {
		w.Header().Set("Content-Disposition", `inline; filename="atlas-kutuphane.m3u"`)
	}

	// Determine a client-reachable base URL while preserving HTTPS behind TLS or a reverse proxy.
	baseURL := h.cfg.BaseURL
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if forwardedProto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); strings.EqualFold(forwardedProto, "https") {
		scheme = "https"
	}
	reqHost := strings.TrimSpace(r.Host)
	if reqHost != "" {
		lowHost := strings.ToLower(reqHost)
		if strings.HasPrefix(lowHost, "127.0.0.1") || strings.HasPrefix(lowHost, "localhost") || strings.HasPrefix(lowHost, "[::1]") {
			lan := config.DetectLANAddresses(h.cfg.Port)
			if lan.PrimaryIP != "" && lan.PrimaryIP != "127.0.0.1" && (h.cfg.Host == "" || h.cfg.Host == "0.0.0.0" || h.cfg.Host == "::") {
				baseURL = lan.PrimaryURL
				if scheme == "https" {
					baseURL = strings.Replace(baseURL, "http://", "https://", 1)
				}
			} else {
				baseURL = scheme + "://" + reqHost
			}
		} else {
			baseURL = scheme + "://" + reqHost
		}
	}

	q := r.URL.Query()
	playlistToken := strings.TrimSpace(q.Get("token"))
	filterID := strings.TrimSpace(q.Get("id"))
	filterType := strings.ToLower(strings.TrimSpace(q.Get("type")))
	filterSeason, _ := strconv.Atoi(strings.TrimSpace(q.Get("season")))
	filterEpisode, _ := strconv.Atoi(strings.TrimSpace(q.Get("episode")))
	overrideProv := strings.TrimSpace(q.Get("provider"))
	overrideAudio := strings.TrimSpace(q.Get("audio"))
	if overrideAudio == "" {
		overrideAudio = "auto"
	}
	overrideQuality := strings.TrimSpace(q.Get("quality"))
	if overrideQuality == "" {
		overrideQuality = "auto"
	}

	var items []config.LibraryItem
	if h.cfg.MultiUser {
		u := auth.ExtractWebUser(r)
		if u == nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="Atlas Playlist"`)
			http.Error(w, "#EXTM3U\n#EXTINF:-1,Yetkisiz Erisim - Lutfen kullanici adi ve sifrenizi girin\n", http.StatusUnauthorized)
			return
		}
		var err error
		items, err = auth.DB().GetUserLibrary(u.ID)
		if err != nil {
			items = []config.LibraryItem{}
		}
	} else {
		items = config.Library().All()
	}

	var sb strings.Builder
	sb.WriteString("#EXTM3U\n")

	for _, it := range items {
		if filterID != "" && it.ID != filterID {
			continue
		}
		if filterType != "" && !strings.EqualFold(it.Type, filterType) {
			continue
		}

		prov := it.SelectedProvider
		if overrideProv != "" {
			prov = overrideProv
		}
		if prov == "" {
			prov = "auto"
		}

		displayTitle := it.Title
		if it.Year != "" {
			displayTitle = fmt.Sprintf("%s (%s)", it.Title, it.Year)
		}
		cleanTitle := strings.ReplaceAll(displayTitle, ",", " ")
		logo := it.PosterURL

		if it.Type == "movie" {
			subURL := fmt.Sprintf("%s/sub/resolve?type=movie&tmdb_id=%d&title=%s&original_title=%s&year=%s&lang=tr&format=vtt",
				baseURL, it.TMDBID, url.QueryEscape(it.Title), url.QueryEscape(it.OriginalTitle), url.QueryEscape(it.Year))
			streamURL := fmt.Sprintf("%s/stream/resolve?type=movie&tmdb_id=%d&title=%s&original_title=%s&year=%s&provider=%s&audio=%s&quality=%s",
				baseURL, it.TMDBID, url.QueryEscape(it.Title), url.QueryEscape(it.OriginalTitle), url.QueryEscape(it.Year), url.QueryEscape(prov), url.QueryEscape(overrideAudio), url.QueryEscape(overrideQuality))
			subURL = appendPlaylistAuthToken(subURL, playlistToken)
			streamURL = appendPlaylistAuthToken(streamURL, playlistToken)
			sb.WriteString(fmt.Sprintf("#EXTINF:-1 tvg-id=\"%d\" tvg-logo=\"%s\" group-title=\"Filmler\",%s\n#EXTVLCOPT:sub-file=%s\n%s\n",
				it.TMDBID, logo, cleanTitle, subURL, streamURL))
			continue
		}

		// Series or Anime
		itemCopy := it
		seasons := itemCopy.Seasons
		if len(seasons) == 0 {
			providers.PrewarmLibraryItemMetadata(r.Context(), &itemCopy)
			seasons = itemCopy.Seasons
		}
		if len(seasons) == 0 {
			seasons = []config.LibrarySeason{{SeasonNumber: 1, EpisodeCount: 12}}
		}

		catGroup := "Diziler"
		if it.Type == "anime" {
			catGroup = "Animeler"
		}
		groupTitle := fmt.Sprintf("%s - %s", catGroup, cleanTitle)

		for _, s := range seasons {
			if s.SeasonNumber <= 0 {
				continue
			}
			if filterSeason > 0 && s.SeasonNumber != filterSeason {
				continue
			}
			epCount := s.EpisodeCount
			if epCount <= 0 {
				epCount = 12
			}
			for ep := 1; ep <= epCount; ep++ {
				if filterEpisode > 0 && ep != filterEpisode {
					continue
				}
				epLabel := fmt.Sprintf("%s - S%02dE%02d", cleanTitle, s.SeasonNumber, ep)
				subURL := fmt.Sprintf("%s/sub/resolve?type=%s&tmdb_id=%d&title=%s&original_title=%s&year=%s&season=%d&episode=%d&lang=tr&format=vtt",
					baseURL, it.Type, it.TMDBID, url.QueryEscape(it.Title), url.QueryEscape(it.OriginalTitle), url.QueryEscape(it.Year), s.SeasonNumber, ep)
				streamURL := fmt.Sprintf("%s/stream/resolve?type=%s&tmdb_id=%d&title=%s&original_title=%s&year=%s&season=%d&episode=%d&provider=%s&audio=%s&quality=%s",
					baseURL, it.Type, it.TMDBID, url.QueryEscape(it.Title), url.QueryEscape(it.OriginalTitle), url.QueryEscape(it.Year), s.SeasonNumber, ep, url.QueryEscape(prov), url.QueryEscape(overrideAudio), url.QueryEscape(overrideQuality))
				subURL = appendPlaylistAuthToken(subURL, playlistToken)
				streamURL = appendPlaylistAuthToken(streamURL, playlistToken)
				sb.WriteString(fmt.Sprintf("#EXTINF:-1 tvg-id=\"%d_S%02dE%02d\" tvg-logo=\"%s\" group-title=\"%s\",%s\n#EXTVLCOPT:sub-file=%s\n%s\n",
					it.TMDBID, s.SeasonNumber, ep, logo, groupTitle, epLabel, subURL, streamURL))
			}
		}
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(sb.String()))
}

// ── Material 3 (Material You) Native Design Web App (Embedded HTML/CSS/JS) ─────

const material3HTML = `<!DOCTYPE html>
<html lang="tr">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0, viewport-fit=cover">
  <meta name="theme-color" content="#0A101D">
  <title>Atlas Server</title>
  <link rel="icon" type="image/x-icon" href="/favicon.ico?v=atlas">
  <link rel="icon" type="image/png" href="/logo.png?v=atlas">
  <link rel="apple-touch-icon" href="/logo.png?v=atlas">
  <link rel="preconnect" href="https://fonts.googleapis.com">
  <link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
  <link href="https://fonts.googleapis.com/css2?family=Inter:wght@400;500;600;700;800&display=swap" rel="stylesheet">
  <style>
    :root {
      /* Atlas — Soft Sunrise & Midnight Navy Tonal Palette */
      --md-sys-color-primary: #F59879;
      --md-sys-color-on-primary: #17120F;
      --md-sys-color-primary-container: #4A251B;
      --md-sys-color-on-primary-container: #FFD8CB;

      --md-sys-color-secondary: #7DD3FC;
      --md-sys-color-on-secondary: #082334;
      --md-sys-color-secondary-container: #352326;
      --md-sys-color-on-secondary-container: #FFD8CB;

      --md-sys-color-tertiary: #F8B477;
      --md-sys-color-on-tertiary: #2E1A06;
      --md-sys-color-tertiary-container: #4A3016;
      --md-sys-color-on-tertiary-container: #FFE0C2;

      --md-sys-color-error: #EF6B6B;
      --md-sys-color-on-error: #3D0A0A;
      --md-sys-color-error-container: #5C191B;
      --md-sys-color-on-error-container: #FFDAD6;

      --md-sys-color-background: #0A101D;
      --md-sys-color-on-background: #F8FAFC;
      --md-sys-color-surface: #0A101D;
      --md-sys-color-on-surface: #F8FAFC;
      --md-sys-color-surface-dim: #070C16;
      --md-sys-color-surface-bright: #2B3B55;
      --md-sys-color-surface-container-lowest: #070C16;
      --md-sys-color-surface-container-low: #0D1525;
      --md-sys-color-surface-container: #10192B;
      --md-sys-color-surface-container-high: #1A263B;
      --md-sys-color-surface-container-highest: #23324A;

      --md-sys-color-surface-variant: #1A263B;
      --md-sys-color-on-surface-variant: #9FB0C4;
      --md-sys-color-outline: #4A5E7A;
      --md-sys-color-outline-variant: #2B3B55;
      --md-sys-color-scrim: #000000;

      --md-sys-color-inverse-surface: #F8FAFC;
      --md-sys-color-inverse-on-surface: #10192B;
      --md-sys-color-inverse-primary: #B84D32;

      /* Atlas Semantic Tokens */
      --atlas-success: #34D399;
      --atlas-success-soft: #A7F3D0;
      --atlas-gold: #F8B477;
      --atlas-sky: #7DD3FC;

      /* Media Category Badges */
      --badge-movie-bg: rgba(29, 75, 122, 0.88);
      --badge-movie-fg: #DBEAFE;
      --badge-series-bg: rgba(78, 43, 97, 0.88);
      --badge-series-fg: #F3E8FF;
      --badge-anime-bg: rgba(110, 44, 39, 0.88);
      --badge-anime-fg: #FFE1D6;

      /* Shape tokens */
      --md-sys-shape-corner-none: 0px;
      --md-sys-shape-corner-extra-small: 4px;
      --md-sys-shape-corner-small: 8px;
      --md-sys-shape-corner-medium: 12px;
      --md-sys-shape-corner-large: 18px;
      --md-sys-shape-corner-extra-large: 28px;
      --md-sys-shape-corner-full: 9999px;

      /* Elevation Shadows */
      --md-sys-elevation-0: none;
      --md-sys-elevation-1: 0 1px 3px 1px rgba(0,0,0,0.35), 0 1px 2px 0 rgba(0,0,0,0.3);
      --md-sys-elevation-2: 0 2px 6px 2px rgba(0,0,0,0.4), 0 1px 2px 0 rgba(0,0,0,0.3);
      --md-sys-elevation-3: 0 4px 12px 3px rgba(0,0,0,0.45), 0 1px 3px 0 rgba(0,0,0,0.35);
      --md-sys-elevation-4: 0 6px 16px 4px rgba(0,0,0,0.5), 0 2px 4px 0 rgba(0,0,0,0.4);

      /* Motion tokens */
      --md-sys-motion-easing-emphasized: cubic-bezier(0.2, 0, 0, 1);
      --md-sys-motion-easing-emphasized-decelerate: cubic-bezier(0.05, 0.7, 0.1, 1);
      --md-sys-motion-easing-emphasized-accelerate: cubic-bezier(0.3, 0, 0.8, 0.15);
      --md-sys-motion-duration-short: 150ms;
      --md-sys-motion-duration-medium: 300ms;
      --md-sys-motion-duration-long: 500ms;

      --font-family: "Inter", -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, system-ui, sans-serif;
    }

    * {
      box-sizing: border-box;
      margin: 0;
      padding: 0;
      -webkit-font-smoothing: antialiased;
      -moz-osx-font-smoothing: grayscale;
    }

    body {
      font-family: var(--font-family);
      background-color: var(--md-sys-color-background);
      background-image: radial-gradient(ellipse 65% 40% at 50% -10%, rgba(245, 152, 121, 0.08), transparent 70%);
      color: var(--md-sys-color-on-background);
      min-height: 100vh;
      overflow-x: hidden;
      display: flex;
    }

    /* Common M3 Icon styling */
    .m3-icon {
      width: 22px;
      height: 22px;
      fill: currentColor;
      flex-shrink: 0;
      display: inline-block;
      vertical-align: middle;
      transition: transform var(--md-sys-motion-duration-short) var(--md-sys-motion-easing-emphasized);
    }

    /* M3 Ripple Wave Animation */
    .m3-ripple-container {
      position: relative;
      overflow: hidden;
      user-select: none;
    }

    .m3-ripple-wave {
      position: absolute;
      border-radius: 50%;
      background-color: currentColor;
      opacity: 0.18;
      pointer-events: none;
      transform: scale(0);
      animation: m3-ripple-anim 550ms var(--md-sys-motion-easing-emphasized-decelerate) forwards;
    }

    @keyframes m3-ripple-anim {
      to {
        transform: scale(2.6);
        opacity: 0;
      }
    }

    /* App Root Layout */
    .m3-app-root {
      display: flex;
      width: 100%;
      min-height: 100vh;
      position: relative;
    }

    /* Desktop Navigation Rail (>= 840px) */
    .m3-nav-rail {
      width: 88px;
      height: 100vh;
      position: fixed;
      top: 0;
      left: 0;
      background-color: var(--md-sys-color-surface-container-low);
      border-right: 1px solid var(--md-sys-color-outline-variant);
      display: flex;
      flex-direction: column;
      align-items: center;
      padding: 20px 0;
      z-index: 90;
      gap: 20px;
    }

    .m3-rail-brand {
      display: flex;
      align-items: center;
      justify-content: center;
      width: 52px;
      height: 52px;
      border-radius: 50%;
      background: linear-gradient(145deg, var(--md-sys-color-surface-container), var(--md-sys-color-surface-container-high));
      border: 1px solid rgba(245, 152, 121, 0.32);
      box-shadow: var(--md-sys-elevation-1);
      margin-bottom: 8px;
      overflow: hidden;
    }

    .m3-brand-logo {
      width: 44px;
      height: 44px;
      border-radius: 50%;
      object-fit: cover;
      filter: drop-shadow(0 2px 8px rgba(245, 152, 121, 0.35));
    }

    .m3-rail-nav {
      display: flex;
      flex-direction: column;
      align-items: center;
      gap: 16px;
      flex: 1;
      width: 100%;
    }

    .m3-rail-item {
      display: flex;
      flex-direction: column;
      align-items: center;
      gap: 6px;
      background: none;
      border: none;
      cursor: pointer;
      color: var(--md-sys-color-on-surface-variant);
      width: 100%;
      padding: 4px 0;
      transition: color var(--md-sys-motion-duration-short) var(--md-sys-motion-easing-emphasized);
      font-family: inherit;
    }

    .m3-rail-indicator {
      width: 56px;
      height: 32px;
      border-radius: var(--md-sys-shape-corner-full);
      display: flex;
      align-items: center;
      justify-content: center;
      position: relative;
      transition: all var(--md-sys-motion-duration-medium) var(--md-sys-motion-easing-emphasized);
    }

    .m3-rail-item:hover .m3-rail-indicator {
      background-color: rgba(255, 255, 255, 0.06);
      color: var(--md-sys-color-on-surface);
    }

    .m3-rail-item.active {
      color: var(--md-sys-color-on-surface);
    }

    .m3-rail-item.active .m3-rail-indicator {
      background-color: var(--md-sys-color-secondary-container);
      color: var(--md-sys-color-on-secondary-container);
      box-shadow: var(--md-sys-elevation-1);
    }

    .m3-rail-label {
      font-size: 11px;
      font-weight: 500;
      letter-spacing: 0.1px;
    }

    .m3-rail-badge {
      position: absolute;
      top: -3px;
      right: 6px;
      background-color: var(--md-sys-color-error);
      color: var(--md-sys-color-on-error);
      font-size: 10px;
      font-weight: 700;
      min-width: 18px;
      height: 18px;
      line-height: 18px;
      border-radius: 9px;
      text-align: center;
      padding: 0 4px;
    }

    .m3-rail-footer {
      display: flex;
      flex-direction: column;
      align-items: center;
      gap: 12px;
      width: 100%;
    }

    /* Main Shell */
    .m3-main-shell {
      flex: 1;
      margin-left: 88px;
      display: flex;
      flex-direction: column;
      min-height: 100vh;
      position: relative;
      background-color: var(--md-sys-color-background);
    }

    /* Top App Bar */
    .m3-top-app-bar {
      height: 64px;
      position: sticky;
      top: 0;
      z-index: 80;
      background-color: rgba(10, 16, 29, 0.86);
      backdrop-filter: blur(20px);
      -webkit-backdrop-filter: blur(20px);
      border-bottom: 1px solid var(--md-sys-color-outline-variant);
      padding: 0 32px;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
    }

    .m3-top-brand {
      display: flex;
      align-items: center;
      gap: 12px;
    }

    .atlas-top-logo-button {
      display: inline-flex;
      flex: 0 0 auto;
      align-items: center;
      justify-content: center;
      width: 36px;
      height: 36px;
      padding: 0;
      border: 0;
      border-radius: 12px;
      background: transparent;
      cursor: pointer;
    }
    .atlas-top-logo-button:focus-visible { outline: 2px solid var(--md-sys-color-primary); outline-offset: 2px; }
    .m3-mobile-logo {
      display: block;
      width: 32px;
      height: 32px;
      border-radius: 9px;
      object-fit: cover;
      border: 1px solid rgba(245, 152, 121, 0.32);
      box-shadow: 0 3px 10px rgba(0, 0, 0, .2);
    }

    .m3-top-title {
      font-size: 19px;
      font-weight: 700;
      letter-spacing: -0.3px;
      color: var(--md-sys-color-on-surface);
    }

    .m3-status-chip {
      display: inline-flex;
      align-items: center;
      gap: 6px;
      padding: 4px 12px;
      background-color: rgba(52, 211, 153, 0.12);
      border: 1px solid rgba(52, 211, 153, 0.32);
      border-radius: var(--md-sys-shape-corner-full);
      font-size: 11px;
      font-weight: 600;
      color: var(--atlas-success-soft);
    }

    .m3-status-dot {
      width: 6px;
      height: 6px;
      border-radius: 50%;
      background-color: var(--atlas-success);
      box-shadow: 0 0 8px var(--atlas-success);
      animation: m3-pulse 2s infinite ease-in-out;
    }

    @keyframes m3-pulse {
      0%, 100% { transform: scale(1); opacity: 1; }
      50% { transform: scale(0.85); opacity: 0.5; }
    }

    .m3-top-actions {
      display: flex;
      align-items: center;
      gap: 10px;
    }

    /* M3 Pill Buttons */
    .m3-pill-btn {
      display: inline-flex;
      align-items: center;
      gap: 8px;
      height: 40px;
      padding: 0 18px;
      border-radius: var(--md-sys-shape-corner-full);
      font-family: inherit;
      font-size: 13px;
      font-weight: 500;
      cursor: pointer;
      border: 1px solid var(--md-sys-color-outline-variant);
      background-color: var(--md-sys-color-surface-container);
      color: var(--md-sys-color-on-surface);
      transition: all var(--md-sys-motion-duration-short) var(--md-sys-motion-easing-emphasized);
    }

    .m3-pill-btn:hover {
      background-color: var(--md-sys-color-surface-container-high);
      border-color: var(--md-sys-color-outline);
      box-shadow: var(--md-sys-elevation-1);
    }

    .m3-pill-btn.primary {
      background-color: var(--md-sys-color-primary);
      color: var(--md-sys-color-on-primary);
      border-color: transparent;
      font-weight: 600;
    }

    .m3-pill-btn.primary:hover {
      background-color: #F9B097;
      box-shadow: var(--md-sys-elevation-2);
    }

    .m3-pill-btn.vlc {
      background-color: var(--md-sys-color-tertiary-container);
      color: var(--md-sys-color-on-tertiary-container);
      border-color: rgba(248, 180, 119, 0.32);
      font-weight: 600;
    }

    .m3-pill-btn.vlc:hover {
      background-color: #5F3E1D;
      box-shadow: var(--md-sys-elevation-2);
    }

    .m3-icon-btn {
      width: 44px;
      height: 44px;
      border-radius: 50%;
      border: none;
      background: none;
      color: var(--md-sys-color-on-surface-variant);
      display: inline-flex;
      align-items: center;
      justify-content: center;
      cursor: pointer;
      transition: background-color var(--md-sys-motion-duration-short) var(--md-sys-motion-easing-emphasized), color var(--md-sys-motion-duration-short);
    }

    .m3-icon-btn:hover {
      background-color: rgba(255, 255, 255, 0.08);
      color: var(--md-sys-color-on-surface);
    }

    /* Content Area */
    .m3-content-area {
      flex: 1;
      width: 100%;
      max-width: 1400px;
      margin: 0 auto;
      padding: 32px 32px 80px;
    }

    /* Tab Transition Container */
    .m3-tab-pane {
      display: none;
      opacity: 0;
      transform: translateY(8px);
      transition: opacity var(--md-sys-motion-duration-medium) var(--md-sys-motion-easing-emphasized),
                  transform var(--md-sys-motion-duration-medium) var(--md-sys-motion-easing-emphasized);
    }

    .m3-tab-pane.active {
      display: block;
      opacity: 1;
      transform: translateY(0);
    }

    /* M3 Floating Search Bar */
    .m3-search-anchor {
      max-width: 720px;
      margin: 12px auto 28px;
      position: relative;
    }

    .m3-search-bar {
      display: flex;
      align-items: center;
      height: 56px;
      border-radius: var(--md-sys-shape-corner-full);
      background-color: var(--md-sys-color-surface-container-high);
      border: 1px solid var(--md-sys-color-outline-variant);
      box-shadow: var(--md-sys-elevation-2);
      padding: 0 16px 0 20px;
      gap: 14px;
      transition: all var(--md-sys-motion-duration-medium) var(--md-sys-motion-easing-emphasized);
    }

    .m3-search-bar:focus-within {
      background-color: var(--md-sys-color-surface-container-highest);
      border-color: var(--md-sys-color-primary);
      box-shadow: var(--md-sys-elevation-3);
    }

    .m3-search-input {
      flex: 1;
      height: 100%;
      background: none;
      border: none;
      outline: none;
      color: var(--md-sys-color-on-surface);
      font-family: inherit;
      font-size: 16px;
    }

    .m3-search-input::placeholder {
      color: var(--md-sys-color-on-surface-variant);
    }

    .m3-search-clear {
      display: none;
      width: 32px;
      height: 32px;
      border-radius: 50%;
      border: none;
      background: none;
      color: var(--md-sys-color-on-surface-variant);
      align-items: center;
      justify-content: center;
      cursor: pointer;
    }

    .m3-search-clear:hover {
      background-color: rgba(255, 255, 255, 0.1);
      color: var(--md-sys-color-on-surface);
    }

    .m3-search-shortcut {
      font-size: 11px;
      font-weight: 600;
      color: var(--md-sys-color-on-surface-variant);
      background-color: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      border-radius: var(--md-sys-shape-corner-small);
      padding: 3px 8px;
      user-select: none;
    }

    /* M3 Filter Chips Row */
    .m3-chips-row {
      display: flex;
      align-items: center;
      justify-content: center;
      gap: 10px;
      margin-top: 14px;
      flex-wrap: wrap;
    }

    .m3-filter-chip {
      display: inline-flex;
      align-items: center;
      gap: 8px;
      height: 36px;
      padding: 0 16px;
      border-radius: var(--md-sys-shape-corner-small);
      background-color: var(--md-sys-color-surface-container-low);
      border: 1px solid var(--md-sys-color-outline-variant);
      color: var(--md-sys-color-on-surface-variant);
      font-family: inherit;
      font-size: 13px;
      font-weight: 500;
      cursor: pointer;
      transition: all var(--md-sys-motion-duration-short) var(--md-sys-motion-easing-emphasized);
    }

    .m3-filter-chip:hover {
      background-color: var(--md-sys-color-surface-container-high);
      color: var(--md-sys-color-on-surface);
    }

    .m3-filter-chip.active {
      background-color: var(--md-sys-color-secondary-container);
      color: var(--md-sys-color-on-secondary-container);
      border-color: transparent;
      font-weight: 600;
      box-shadow: var(--md-sys-elevation-1);
    }

    .m3-chip-check {
      display: none;
      width: 16px;
      height: 16px;
    }

    .m3-filter-chip.active .m3-chip-check {
      display: inline-block;
    }

    /* Compact, horizontally scrollable category bars for live TV and radio. */
    #liveGroupChips,
    #mrRadioGenreChips {
      justify-content: flex-start;
      flex-wrap: nowrap;
      gap: 6px;
      max-width: 100%;
      overflow-x: auto;
      overflow-y: hidden;
      padding: 2px 0 6px;
      scrollbar-width: thin;
      scrollbar-color: var(--md-sys-color-outline-variant) transparent;
      -webkit-overflow-scrolling: touch;
    }

    #liveGroupChips .m3-filter-chip,
    #mrRadioGenreChips .m3-filter-chip {
      flex: 0 0 auto;
      height: 28px;
      min-height: 28px;
      gap: 5px;
      padding: 0 10px;
      border-radius: 999px;
      font-size: 11.5px;
      line-height: 1;
      white-space: nowrap;
      box-shadow: none;
    }

    #liveGroupChips .m3-chip-check,
    #mrRadioGenreChips .m3-chip-check {
      display: none !important;
    }

    /* Section Headers */
    .m3-section-header {
      display: flex;
      align-items: center;
      justify-content: space-between;
      margin-top: 24px;
      margin-bottom: 20px;
    }

    .m3-section-title {
      font-size: 22px;
      font-weight: 700;
      letter-spacing: -0.4px;
      color: var(--md-sys-color-on-surface);
    }

    .m3-section-subtitle {
      font-size: 13px;
      color: var(--md-sys-color-on-surface-variant);
    }

    /* M3 Banner Card (Library VLC info) */
    .m3-banner-card {
      background-color: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      border-radius: var(--md-sys-shape-corner-large);
      padding: 20px 24px;
      margin-bottom: 28px;
      display: flex;
      flex-direction: column;
      gap: 16px;
      box-shadow: var(--md-sys-elevation-1);
    }

    .m3-banner-header {
      display: flex;
      align-items: flex-start;
      justify-content: space-between;
      gap: 16px;
      flex-wrap: wrap;
    }

    .m3-banner-title {
      font-size: 15px;
      font-weight: 700;
      color: var(--md-sys-color-on-surface);
      display: flex;
      align-items: center;
      gap: 8px;
    }

    .m3-banner-desc {
      font-size: 13px;
      color: var(--md-sys-color-on-surface-variant);
      margin-top: 4px;
      line-height: 1.5;
    }

    .atlas-streaming-cta {
      display: flex;
      flex-direction: row;
      align-items: center;
      gap: 15px;
      margin: 18px 0 24px;
      padding: 16px 20px;
      border: 1px solid var(--md-sys-color-outline-variant);
      border-radius: 18px;
      background: linear-gradient(110deg, var(--md-sys-color-surface-container-high), var(--md-sys-color-surface-container) 68%);
      box-shadow: var(--md-sys-elevation-1);
    }
    .atlas-streaming-cta-icon {
      display: grid;
      flex: 0 0 42px;
      width: 42px;
      height: 42px;
      place-items: center;
      border-radius: 14px;
      color: var(--md-sys-color-primary);
      background: var(--md-sys-color-primary-container);
    }
    .atlas-streaming-cta-icon svg { width: 22px; height: 22px; fill: currentColor; }
    .atlas-streaming-cta-copy { flex: 1 1 auto; min-width: 0; text-align: left; }
    .atlas-streaming-cta-title {
      margin: 0;
      color: var(--md-sys-color-on-surface);
      font-size: 15px;
      font-weight: 700;
      letter-spacing: -.2px;
      line-height: 1.3;
    }
    .atlas-streaming-cta-desc {
      margin: 4px 0 0;
      color: var(--md-sys-color-on-surface-variant);
      font-size: 12.5px;
      line-height: 1.45;
    }
    .atlas-streaming-cta-button { flex: 0 0 auto; gap: 8px; white-space: nowrap; }
    .atlas-streaming-cta-button svg { width: 16px; height: 16px; fill: currentColor; }
    @media (max-width: 600px) {
      .atlas-streaming-cta { align-items: flex-start; flex-wrap: wrap; gap: 11px 12px; padding: 15px; }
      .atlas-streaming-cta-icon { flex-basis: 38px; width: 38px; height: 38px; border-radius: 12px; }
      .atlas-streaming-cta-copy { flex-basis: calc(100% - 50px); }
      .atlas-streaming-cta-button { width: 100%; justify-content: center; }
    }

    .m3-banner-actions {
      display: flex;
      gap: 10px;
      flex-wrap: wrap;
    }

    /* Media Grid & Cards */
    .m3-media-grid {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(210px, 1fr));
      gap: 22px;
    }

    .m3-media-card {
      background-color: var(--md-sys-color-surface-container-low);
      border: 1px solid var(--md-sys-color-outline-variant);
      border-radius: var(--md-sys-shape-corner-large);
      overflow: hidden;
      display: flex;
      flex-direction: column;
      position: relative;
      box-shadow: var(--md-sys-elevation-1);
      transition: transform var(--md-sys-motion-duration-medium) var(--md-sys-motion-easing-emphasized),
                  box-shadow var(--md-sys-motion-duration-medium) var(--md-sys-motion-easing-emphasized),
                  border-color var(--md-sys-motion-duration-short);
    }

    .m3-media-card:hover {
      transform: translateY(-4px);
      box-shadow: var(--md-sys-elevation-3);
      border-color: var(--md-sys-color-outline);
    }

    .m3-poster-box {
      width: 100%;
      height: 295px;
      background-color: var(--md-sys-color-surface-container-highest);
      position: relative;
      overflow: hidden;
    }

    .m3-poster-img {
      width: 100%;
      height: 100%;
      object-fit: cover;
      transition: transform var(--md-sys-motion-duration-long) var(--md-sys-motion-easing-emphasized);
    }

    .m3-media-card:hover .m3-poster-img {
      transform: scale(1.04);
    }

    .m3-poster-scrim {
      position: absolute;
      bottom: 0;
      left: 0;
      right: 0;
      height: 80px;
      background: linear-gradient(to top, rgba(10, 16, 29, 0.96), transparent);
      pointer-events: none;
    }

    .m3-badge-type {
      position: absolute;
      top: 10px;
      left: 10px;
      padding: 4px 10px;
      border-radius: var(--md-sys-shape-corner-small);
      font-size: 10.5px;
      font-weight: 700;
      letter-spacing: 0.5px;
      text-transform: uppercase;
      backdrop-filter: blur(10px);
      box-shadow: var(--md-sys-elevation-1);
    }

    .m3-badge-movie { background-color: var(--badge-movie-bg); color: var(--badge-movie-fg); }
    .m3-badge-series { background-color: var(--badge-series-bg); color: var(--badge-series-fg); }
    .m3-badge-anime { background-color: var(--badge-anime-bg); color: var(--badge-anime-fg); }

    .m3-rating-badge {
      position: absolute;
      top: 10px;
      right: 10px;
      background-color: rgba(0, 0, 0, 0.75);
      border: 1px solid rgba(255, 255, 255, 0.15);
      backdrop-filter: blur(10px);
      padding: 3px 8px;
      border-radius: var(--md-sys-shape-corner-small);
      font-size: 11px;
      font-weight: 600;
      color: var(--atlas-gold);
      display: flex;
      align-items: center;
      gap: 4px;
      box-shadow: var(--md-sys-elevation-1);
    }

    .m3-card-body {
      padding: 16px;
      display: flex;
      flex-direction: column;
      flex: 1;
      justify-content: space-between;
      gap: 10px;
    }

    .m3-card-title {
      font-size: 14.5px;
      font-weight: 700;
      color: var(--md-sys-color-on-surface);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
      line-height: 1.3;
    }

    .m3-card-meta {
      font-size: 12px;
      color: var(--md-sys-color-on-surface-variant);
      display: flex;
      align-items: center;
      gap: 6px;
    }

    .m3-card-select {
      width: 100%;
      height: 38px;
      background-color: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      border-radius: var(--md-sys-shape-corner-small);
      color: var(--md-sys-color-on-surface);
      font-family: inherit;
      font-size: 12px;
      padding: 0 10px;
      outline: none;
      cursor: pointer;
    }

    .m3-card-select:focus {
      border-color: var(--md-sys-color-primary);
    }

    .m3-card-btn {
      width: 100%;
      height: 38px;
      border-radius: var(--md-sys-shape-corner-full);
      font-family: inherit;
      font-size: 12.5px;
      font-weight: 600;
      cursor: pointer;
      display: flex;
      align-items: center;
      justify-content: center;
      gap: 8px;
      border: 1px solid var(--md-sys-color-outline-variant);
      background-color: var(--md-sys-color-surface-container-high);
      color: var(--md-sys-color-on-surface);
      transition: all var(--md-sys-motion-duration-short) var(--md-sys-motion-easing-emphasized);
    }

    .m3-card-btn:hover {
      background-color: var(--md-sys-color-surface-container-highest);
      border-color: var(--md-sys-color-outline);
    }

    .m3-card-btn.add-btn {
      background-color: var(--md-sys-color-primary-container);
      color: var(--md-sys-color-on-primary-container);
      border-color: transparent;
    }

    .m3-card-btn.add-btn:hover {
      background-color: #613124;
      box-shadow: var(--md-sys-elevation-1);
    }

    .m3-card-btn.added {
      background-color: rgba(52, 211, 153, 0.14);
      border-color: rgba(52, 211, 153, 0.35);
      color: var(--atlas-success);
      cursor: default;
    }

    .m3-card-btn.vlc {
      background-color: var(--md-sys-color-tertiary-container);
      color: var(--md-sys-color-on-tertiary-container);
      border-color: transparent;
    }

    .m3-card-btn.vlc:hover {
      background-color: #5F3E1D;
      box-shadow: var(--md-sys-elevation-1);
    }

    .m3-card-btn.danger {
      background: none;
      border-color: transparent;
      color: var(--md-sys-color-error);
    }

    .m3-card-btn.danger:hover {
      background-color: rgba(239, 107, 107, 0.12);
    }

    /* Providers Grid & Cards */
    .m3-providers-grid {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(290px, 1fr));
      gap: 16px;
    }

    .m3-provider-card {
      background-color: var(--md-sys-color-surface-container-low);
      border: 1px solid var(--md-sys-color-outline-variant);
      border-radius: var(--md-sys-shape-corner-large);
      padding: 16px;
      display: flex;
      align-items: center;
      gap: 14px;
      box-shadow: var(--md-sys-elevation-1);
      transition: all var(--md-sys-motion-duration-short) var(--md-sys-motion-easing-emphasized);
    }

    .m3-provider-card:hover {
      background-color: var(--md-sys-color-surface-container);
      border-color: var(--md-sys-color-outline);
      box-shadow: var(--md-sys-elevation-2);
      transform: translateY(-2px);
    }

    .atlas-streaming-service-card {
      width: 100%;
      color: var(--md-sys-color-on-surface);
      font: inherit;
      text-align: left;
      cursor: pointer;
    }

    .atlas-streaming-service-card:focus-visible {
      outline: 2px solid var(--md-sys-color-primary);
      outline-offset: 3px;
    }

    .atlas-streaming-page[hidden] { display: none !important; }

    .m3-provider-logo-box {
      width: 44px;
      height: 44px;
      border-radius: var(--md-sys-shape-corner-medium);
      background-color: var(--md-sys-color-surface-container-high);
      display: flex;
      align-items: center;
      justify-content: center;
      flex-shrink: 0;
      overflow: hidden;
      border: 1px solid var(--md-sys-color-outline-variant);
    }

    .m3-provider-logo-img {
      width: 28px;
      height: 28px;
      object-fit: contain;
    }

    .m3-provider-info {
      flex: 1;
      overflow: hidden;
    }

    .m3-provider-name {
      font-size: 14px;
      font-weight: 700;
      color: var(--md-sys-color-on-surface);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }

    .m3-provider-meta {
      font-size: 11.5px;
      color: var(--md-sys-color-on-surface-variant);
      display: flex;
      align-items: center;
      gap: 6px;
      margin-top: 3px;
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }

    .m3-provider-cat-tag {
      padding: 1px 6px;
      border-radius: var(--md-sys-shape-corner-extra-small);
      background-color: var(--md-sys-color-surface-container-highest);
      color: var(--md-sys-color-primary);
      font-size: 10px;
      font-weight: 600;
    }

    /* M3 Adaptive Modals & Bottom Sheets */
    .m3-scrim {
      position: fixed;
      top: 0;
      left: 0;
      right: 0;
      bottom: 0;
      background-color: rgba(0, 0, 0, 0.72);
      backdrop-filter: blur(8px);
      -webkit-backdrop-filter: blur(8px);
      z-index: 1000;
      display: flex;
      align-items: center;
      justify-content: center;
      opacity: 0;
      pointer-events: none;
      transition: opacity var(--md-sys-motion-duration-medium) var(--md-sys-motion-easing-emphasized);
      padding: 16px;
    }

    .m3-scrim.open {
      opacity: 1;
      pointer-events: auto;
    }

    .m3-dialog {
      background-color: var(--md-sys-color-surface-container-high);
      border: 1px solid var(--md-sys-color-outline-variant);
      border-radius: var(--md-sys-shape-corner-extra-large);
      box-shadow: var(--md-sys-elevation-4);
      width: 100%;
      max-width: 660px;
      max-height: 88vh;
      overflow-y: auto;
      display: flex;
      flex-direction: column;
      transform: scale(0.92);
      transition: transform var(--md-sys-motion-duration-medium) var(--md-sys-motion-easing-emphasized);
    }

    .m3-scrim.open .m3-dialog {
      transform: scale(1);
    }

    .m3-sheet-handle {
      display: none;
      width: 36px;
      height: 4px;
      border-radius: 2px;
      background-color: var(--md-sys-color-outline-variant);
      margin: 12px auto 4px auto;
    }

    .m3-dialog-header {
      padding: 24px 24px 16px;
      display: flex;
      align-items: center;
      justify-content: space-between;
      border-bottom: 1px solid var(--md-sys-color-outline-variant);
    }

    .m3-dialog-title {
      font-size: 20px;
      font-weight: 700;
      color: var(--md-sys-color-on-surface);
      display: flex;
      align-items: center;
      gap: 10px;
    }

    .m3-dialog-body {
      padding: 24px;
      display: flex;
      flex-direction: column;
      gap: 16px;
      overflow-y: auto;
    }

    .m3-source-row {
      display: flex;
      align-items: center;
      justify-content: space-between;
      padding: 14px 16px;
      border-radius: var(--md-sys-shape-corner-medium);
      background-color: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      gap: 12px;
      flex-wrap: wrap;
    }

    .m3-source-row-info {
      flex: 1;
      min-width: 200px;
    }

    .m3-source-row-name {
      font-size: 13.5px;
      font-weight: 700;
      color: var(--md-sys-color-on-surface);
      display: flex;
      align-items: center;
      gap: 8px;
    }

    .m3-source-row-sub {
      font-size: 11.5px;
      color: var(--md-sys-color-on-surface-variant);
      margin-top: 2px;
    }

    .m3-source-row-actions {
      display: flex;
      align-items: center;
      gap: 8px;
      flex-wrap: wrap;
    }

    /* M3 Outlined Text Field */
    .m3-text-field {
      display: flex;
      flex-direction: column;
      gap: 6px;
    }

    .m3-text-field-label {
      font-size: 12px;
      font-weight: 500;
      color: var(--md-sys-color-primary);
    }

    .m3-text-field-input {
      width: 100%;
      height: 48px;
      padding: 0 16px;
      border-radius: var(--md-sys-shape-corner-small);
      background-color: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline);
      color: var(--md-sys-color-on-surface);
      font-family: inherit;
      font-size: 14px;
      outline: none;
      transition: border-color var(--md-sys-motion-duration-short);
    }

    .m3-text-field-input:focus {
      border-color: var(--md-sys-color-primary);
      border-width: 2px;
    }

    /* M3 Code Snippet Container */
    .m3-code-snippet {
      background-color: var(--md-sys-color-surface-container-lowest);
      border: 1px solid var(--md-sys-color-outline-variant);
      border-radius: var(--md-sys-shape-corner-medium);
      padding: 14px 16px;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
      font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
      font-size: 12.5px;
      color: #93C5FD;
      word-break: break-all;
    }

    /* M3 Snackbar (Toast) */
    .m3-snackbar {
      position: fixed;
      bottom: 28px;
      left: 50%;
      transform: translateX(-50%) translateY(40px);
      background-color: var(--md-sys-color-inverse-surface);
      color: var(--md-sys-color-inverse-on-surface);
      padding: 14px 22px;
      border-radius: var(--md-sys-shape-corner-extra-small);
      font-size: 13.5px;
      font-weight: 500;
      box-shadow: var(--md-sys-elevation-3);
      display: flex;
      align-items: center;
      gap: 12px;
      z-index: 2000;
      opacity: 0;
      pointer-events: none;
      transition: all var(--md-sys-motion-duration-medium) var(--md-sys-motion-easing-emphasized);
    }

    .m3-snackbar.show {
      transform: translateX(-50%) translateY(0);
      opacity: 1;
      pointer-events: auto;
    }

    /* Mobile Bottom Navigation Bar (< 840px) */
    .m3-bottom-nav {
      display: none;
      overflow-x:auto;
      position: fixed;
      bottom: 0;
      left: 0;
      right: 0;
      height: 76px;
      background-color: var(--md-sys-color-surface-container);
      border-top: 1px solid var(--md-sys-color-outline-variant);
      z-index: 95;
      padding-bottom: env(safe-area-inset-bottom, 0px);
      align-items: center;
      justify-content: space-around;
    }

    .m3-bottom-item {
      display: flex;
      min-width:52px;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      flex: 1;
      height: 100%;
      background: none;
      border: none;
      color: var(--md-sys-color-on-surface-variant);
      cursor: pointer;
      gap: 4px;
      padding: 8px 0;
      transition: color var(--md-sys-motion-duration-short);
      font-family: inherit;
    }

    .m3-bottom-indicator {
      width: 64px;
      height: 32px;
      border-radius: var(--md-sys-shape-corner-full);
      display: flex;
      align-items: center;
      justify-content: center;
      position: relative;
      transition: all var(--md-sys-motion-duration-medium) var(--md-sys-motion-easing-emphasized);
    }

    .m3-bottom-item.active {
      color: var(--md-sys-color-on-surface);
    }

    .m3-bottom-item.active .m3-bottom-indicator {
      background-color: var(--md-sys-color-secondary-container);
      color: var(--md-sys-color-on-secondary-container);
      box-shadow: var(--md-sys-elevation-1);
    }

    .m3-bottom-label {
      font-size: 11.5px;
      font-weight: 500;
    }

    .m3-bottom-badge {
      position: absolute;
      top: -2px;
      right: 12px;
      background-color: var(--md-sys-color-error);
      color: var(--md-sys-color-on-error);
      font-size: 10px;
      font-weight: 700;
      min-width: 18px;
      height: 18px;
      line-height: 18px;
      border-radius: 9px;
      text-align: center;
      padding: 0 4px;
    }

    /* Empty States */
    .m3-empty-state {
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      padding: 60px 20px;
      text-align: center;
      color: var(--md-sys-color-on-surface-variant);
      gap: 12px;
    }

    .m3-empty-icon {
      width: 56px;
      height: 56px;
      color: var(--md-sys-color-outline);
    }

    /* Responsive Rules */
    @media (max-width: 839px) {
      .m3-nav-rail {
        display: none;
      }
      .m3-main-shell {
        margin-left: 0;
        padding-bottom: 84px;
      }
      .m3-bottom-nav {
        display: flex;
      }
      .m3-mobile-logo {
        display: block;
      }
      .m3-top-app-bar {
        padding: 0 16px;
      }
      .m3-content-area {
        padding: 20px 16px 88px;
      }
      .m3-media-grid {
        grid-template-columns: repeat(auto-fill, minmax(160px, 1fr));
        gap: 14px;
      }
      .m3-poster-box {
        height: 230px;
      }
      .m3-search-shortcut {
        display: none;
      }
      .m3-snackbar {
        bottom: 96px;
      }

      /* M3 Modal Bottom Sheet in Mobile */
      .m3-scrim {
        align-items: flex-end;
        padding: 0;
      }
      .m3-dialog {
        border-radius: 28px 28px 0 0;
        max-height: 85vh;
        transform: translateY(100%);
        border-bottom: none;
      }
      .m3-scrim.open .m3-dialog {
        transform: translateY(0);
      }
      .m3-sheet-handle {
        display: block;
      }
    }

    /* Live TV Styles */
    .m3-live-grid {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(260px, 1fr));
      gap: 16px;
    }
    .m3-live-card {
      background-color: var(--md-sys-color-surface-container-low);
      border: 1px solid var(--md-sys-color-outline-variant);
      border-radius: var(--md-sys-shape-corner-large);
      padding: 16px;
      display: flex;
      flex-direction: column;
      gap: 12px;
      box-shadow: var(--md-sys-elevation-1);
      transition: transform var(--md-sys-motion-duration-short), border-color var(--md-sys-motion-duration-short), box-shadow var(--md-sys-motion-duration-short);
    }
    .m3-live-card:hover {
      transform: translateY(-2px);
      border-color: var(--md-sys-color-primary);
      box-shadow: var(--md-sys-elevation-2);
    }
    .m3-live-head {
      display: flex;
      align-items: center;
      gap: 12px;
    }
    .m3-live-logo {
      width: 52px;
      height: 52px;
      border-radius: 14px;
      background-color: var(--md-sys-color-surface-container-highest);
      border: 1px solid var(--md-sys-color-outline-variant);
      object-fit: contain;
      padding: 6px;
      flex-shrink: 0;
    }
    .m3-live-meta {
      min-width: 0;
      flex: 1;
    }
    .m3-live-name {
      font-size: 14.5px;
      font-weight: 700;
      color: var(--md-sys-color-on-surface);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }
    .m3-live-group {
      font-size: 11.5px;
      color: var(--md-sys-color-on-surface-variant);
      margin-top: 2px;
      display: flex;
      align-items: center;
      gap: 6px;
    }
    .m3-live-actions {
      display: flex;
      gap: 8px;
      flex-wrap: wrap;
    }
    .m3-live-player-video {
      width: 100%;
      max-height: 60vh;
      background: #000;
      border-radius: 14px;
      outline: none;
    }

    /* Atlas Extra Sources & Stream Health */
    .atlas-summary-bar {
      margin-top: 12px;
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      gap: 8px;
      font-size: 12px;
    }
    .atlas-tag {
      display: inline-flex;
      align-items: center;
      gap: 5px;
      padding: 3px 10px;
      border-radius: 9999px;
      font-size: 11px;
      font-weight: 600;
      background: var(--md-sys-color-surface-container-high);
      border: 1px solid var(--md-sys-color-outline-variant);
      color: var(--md-sys-color-on-surface-variant);
    }
    .atlas-tag.ok {
      background: rgba(52, 211, 153, 0.12);
      border-color: rgba(52, 211, 153, 0.35);
      color: var(--atlas-success-soft);
    }
    .atlas-tag.geo {
      background: rgba(248, 180, 119, 0.14);
      border-color: rgba(248, 180, 119, 0.38);
      color: var(--atlas-gold);
    }
    .atlas-tag.dead {
      background: rgba(239, 107, 107, 0.14);
      border-color: rgba(239, 107, 107, 0.38);
      color: var(--md-sys-color-error);
    }
    .atlas-tag.accent {
      background: rgba(245, 152, 121, 0.14);
      border-color: rgba(245, 152, 121, 0.36);
      color: var(--md-sys-color-primary);
    }
    .atlas-kpi-grid {
      display: grid;
      grid-template-columns: repeat(3, 1fr);
      gap: 10px;
      margin-bottom: 14px;
    }
    .atlas-kpi {
      background: var(--md-sys-color-surface-container-high);
      border: 1px solid var(--md-sys-color-outline-variant);
      border-radius: 14px;
      padding: 12px 8px;
      text-align: center;
    }
    .atlas-kpi-val {
      font-size: 20px;
      font-weight: 700;
      color: var(--md-sys-color-on-surface);
    }
    .atlas-kpi-lbl {
      font-size: 11px;
      color: var(--md-sys-color-on-surface-variant);
      margin-top: 2px;
    }
    .atlas-src-section {
      font-size: 12px;
      font-weight: 700;
      text-transform: uppercase;
      letter-spacing: 0.6px;
      color: var(--md-sys-color-primary);
      margin: 16px 0 8px;
    }
    .atlas-src-row {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
      padding: 11px 14px;
      border-radius: 12px;
      background: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      margin-bottom: 8px;
    }
    .atlas-src-meta {
      min-width: 0;
      flex: 1;
    }
    .atlas-src-name {
      font-size: 13.5px;
      font-weight: 600;
      color: var(--md-sys-color-on-surface);
    }
    .atlas-src-sub {
      font-size: 11.5px;
      color: var(--md-sys-color-on-surface-variant);
      overflow: hidden;
      text-overflow: ellipsis;
      white-space: nowrap;
      margin-top: 2px;
    }
    .atlas-switch {
      position: relative;
      display: inline-block;
      width: 42px;
      height: 24px;
      flex-shrink: 0;
    }
    .atlas-switch input {
      opacity: 0;
      width: 0;
      height: 0;
    }
    .atlas-slider {
      position: absolute;
      cursor: pointer;
      inset: 0;
      background: var(--md-sys-color-surface-container-highest);
      border: 1px solid var(--md-sys-color-outline);
      border-radius: 9999px;
      transition: 0.2s;
    }
    .atlas-slider:before {
      content: "";
      position: absolute;
      height: 16px;
      width: 16px;
      left: 3px;
      top: 3px;
      background: var(--md-sys-color-on-surface-variant);
      border-radius: 50%;
      transition: 0.2s;
    }
    .atlas-switch input:checked + .atlas-slider {
      background: var(--md-sys-color-primary);
      border-color: var(--md-sys-color-primary);
    }
    .atlas-switch input:checked + .atlas-slider:before {
      transform: translateX(18px);
      background: var(--md-sys-color-on-primary);
    }
    .atlas-health-dot {
      display: inline-block;
      width: 7px;
      height: 7px;
      border-radius: 50%;
      flex-shrink: 0;
    }
    .atlas-health-dot.ok { background: var(--atlas-success); box-shadow: 0 0 6px var(--atlas-success); }
    .atlas-health-dot.geo { background: var(--atlas-gold); }
    .atlas-health-dot.dead { background: var(--md-sys-color-error); }

    /* Tier 3: Light theme & accent palette sync with Android Theme.kt */
    html[data-theme="light"] {
      --md-sys-color-primary: #B84D32;
      --md-sys-color-on-primary: #FFFFFF;
      --md-sys-color-primary-container: #FDE4DC;
      --md-sys-color-on-primary-container: #5C2012;
      --md-sys-color-secondary: #1D6B96;
      --md-sys-color-on-secondary: #FFFFFF;
      --md-sys-color-secondary-container: #E7EDF5;
      --md-sys-color-on-secondary-container: #131E2E;
      --md-sys-color-tertiary: #A15D00;
      --md-sys-color-on-tertiary: #FFFFFF;
      --md-sys-color-tertiary-container: #FDEBD2;
      --md-sys-color-on-tertiary-container: #542F00;
      --md-sys-color-error: #C22D25;
      --md-sys-color-on-error: #FFFFFF;
      --md-sys-color-error-container: #FDE2E1;
      --md-sys-color-on-error-container: #63110D;
      --md-sys-color-background: #F3F6FA;
      --md-sys-color-on-background: #131E2E;
      --md-sys-color-surface: #F3F6FA;
      --md-sys-color-on-surface: #131E2E;
      --md-sys-color-surface-dim: #E7EDF5;
      --md-sys-color-surface-bright: #FFFFFF;
      --md-sys-color-surface-container-lowest: #FFFFFF;
      --md-sys-color-surface-container-low: #F8FAFC;
      --md-sys-color-surface-container: #FFFFFF;
      --md-sys-color-surface-container-high: #E7EDF5;
      --md-sys-color-surface-container-highest: #DCE4EF;
      --md-sys-color-surface-variant: #E7EDF5;
      --md-sys-color-on-surface-variant: #526275;
      --md-sys-color-outline: #98A6B8;
      --md-sys-color-outline-variant: #CFD8E4;
      --md-sys-color-inverse-surface: #131E2E;
      --md-sys-color-inverse-on-surface: #F8FAFC;
      --md-sys-color-inverse-primary: #F59879;
      --atlas-success: #147A4B;
      --atlas-success-soft: #0F5B38;
      --atlas-gold: #A15D00;
      --atlas-sky: #1D6B96;
      --md-sys-elevation-1: 0 1px 3px rgba(19,30,46,0.08), 0 1px 2px rgba(19,30,46,0.05);
      --md-sys-elevation-2: 0 2px 8px rgba(19,30,46,0.10), 0 1px 2px rgba(19,30,46,0.06);
      --md-sys-elevation-3: 0 6px 18px rgba(19,30,46,0.12), 0 2px 6px rgba(19,30,46,0.06);
      --md-sys-elevation-4: 0 10px 24px rgba(19,30,46,0.15), 0 2px 8px rgba(19,30,46,0.08);
    }
    html[data-accent="ocean"] {
      --md-sys-color-primary: #73B7FF;
      --md-sys-color-on-primary: #071A2F;
      --md-sys-color-primary-container: #133457;
      --md-sys-color-on-primary-container: #D3E8FF;
      --md-sys-color-secondary-container: #172E4A;
      --md-sys-color-on-secondary-container: #D3E8FF;
    }
    html[data-theme="light"][data-accent="ocean"] {
      --md-sys-color-primary: #1769AA;
      --md-sys-color-on-primary: #FFFFFF;
      --md-sys-color-primary-container: #D8ECFF;
      --md-sys-color-on-primary-container: #0B3559;
    }
    html[data-accent="forest"] {
      --md-sys-color-primary: #72D6A0;
      --md-sys-color-on-primary: #072215;
      --md-sys-color-primary-container: #123D28;
      --md-sys-color-on-primary-container: #D0F6E1;
      --md-sys-color-secondary-container: #153526;
      --md-sys-color-on-secondary-container: #D0F6E1;
    }
    html[data-theme="light"][data-accent="forest"] {
      --md-sys-color-primary: #18764A;
      --md-sys-color-on-primary: #FFFFFF;
      --md-sys-color-primary-container: #D4F5E4;
      --md-sys-color-on-primary-container: #0A3E25;
    }
    html[data-accent="violet"] {
      --md-sys-color-primary: #C2A0FF;
      --md-sys-color-on-primary: #1D0B38;
      --md-sys-color-primary-container: #35205C;
      --md-sys-color-on-primary-container: #EDE2FF;
      --md-sys-color-secondary-container: #2D1E4D;
      --md-sys-color-on-secondary-container: #EDE2FF;
    }
    html[data-theme="light"][data-accent="violet"] {
      --md-sys-color-primary: #7043B5;
      --md-sys-color-on-primary: #FFFFFF;
      --md-sys-color-primary-container: #ECE2FF;
      --md-sys-color-on-primary-container: #391B66;
    }
    .atlas-ap-label {
      font-size: 11px;
      font-weight: 600;
      text-transform: uppercase;
      letter-spacing: 0.05em;
      color: var(--md-sys-color-on-surface-variant);
      margin: 8px 0 6px;
    }
    .atlas-ap-label:first-child { margin-top: 0; }
    .atlas-ap-row { display: flex; gap: 6px; flex-wrap: wrap; }
    .atlas-ap-chip {
      flex: 1;
      border: 1px solid var(--md-sys-color-outline-variant);
      background: var(--md-sys-color-surface-container-high);
      color: var(--md-sys-color-on-surface);
      border-radius: 999px;
      padding: 6px 10px;
      font-size: 12px;
      font-weight: 500;
      cursor: pointer;
    }
    .atlas-ap-chip.active {
      background: var(--md-sys-color-primary);
      color: var(--md-sys-color-on-primary);
      border-color: var(--md-sys-color-primary);
    }
    .atlas-swatch-btn {
      width: 30px;
      height: 30px;
      border-radius: 999px;
      border: 2px solid transparent;
      cursor: pointer;
      display: inline-flex;
      align-items: center;
      justify-content: center;
    }
    .atlas-swatch-btn.active {
      border-color: var(--md-sys-color-on-surface);
      transform: scale(1.1);
    }
    .atlas-ap-sync {
      margin-top: 10px;
      width: 100%;
      background: transparent;
      border: 1px dashed var(--md-sys-color-outline-variant);
      color: var(--md-sys-color-on-surface-variant);
      border-radius: 10px;
      padding: 6px 8px;
      font-size: 11px;
      cursor: pointer;
    }
    .atlas-ap-sync:hover {
      color: var(--md-sys-color-primary);
      border-color: var(--md-sys-color-primary);
    }

    /* ================================================================
       Atlas v1.2.1 — Internet radio directory: the hardcoded station table is
       replaced by the Radio Browser directory (country-configurable, 6h
       on-disk cache, offline-safe) with worldwide search and import
       ================================================================ */
    :root {
      --atlas-topbar-bg: rgba(10, 16, 29, 0.82);
      --atlas-glow-color: rgba(245, 152, 121, 0.10);
      --atlas-glass-border: rgba(255, 255, 255, 0.06);
      --atlas-mini-player-h: 76px;
    }
    html[data-theme="light"] {
      --atlas-topbar-bg: rgba(243, 246, 250, 0.86);
      --atlas-glow-color: rgba(184, 77, 50, 0.08);
      --atlas-glass-border: rgba(19, 30, 46, 0.07);
    }
    html[data-accent="ocean"] { --atlas-glow-color: rgba(115, 183, 255, 0.11); }
    html[data-theme="light"][data-accent="ocean"] { --atlas-glow-color: rgba(23, 105, 170, 0.08); }
    html[data-accent="forest"] { --atlas-glow-color: rgba(114, 214, 160, 0.10); }
    html[data-theme="light"][data-accent="forest"] { --atlas-glow-color: rgba(24, 118, 74, 0.08); }
    html[data-accent="violet"] { --atlas-glow-color: rgba(194, 160, 255, 0.11); }
    html[data-theme="light"][data-accent="violet"] { --atlas-glow-color: rgba(112, 67, 181, 0.08); }

    body {
      background-image:
        radial-gradient(ellipse 70% 42% at 50% -12%, var(--atlas-glow-color), transparent 72%),
        radial-gradient(ellipse 40% 30% at 92% 8%, var(--atlas-glow-color), transparent 70%);
      background-attachment: fixed;
      font-feature-settings: "cv02", "cv03", "cv04", "cv11";
    }
    body.has-mini-player .m3-content-area {
      padding-bottom: 132px;
    }
    @media (max-width: 839px) {
      body.has-mini-player .m3-content-area {
        padding-bottom: 184px;
      }
    }

    /* Custom subtle scrollbars */
    ::-webkit-scrollbar { width: 8px; height: 8px; }
    ::-webkit-scrollbar-track { background: transparent; }
    ::-webkit-scrollbar-thumb {
      background: var(--md-sys-color-outline-variant);
      border-radius: 999px;
      border: 2px solid transparent;
      background-clip: content-box;
    }
    ::-webkit-scrollbar-thumb:hover { background: var(--md-sys-color-outline); background-clip: content-box; }

    /* Accessible keyboard focus rings */
    button:focus-visible, a:focus-visible, input:focus-visible, select:focus-visible, [tabindex]:focus-visible {
      outline: 2px solid var(--md-sys-color-primary);
      outline-offset: 2px;
    }
    .m3-search-input:focus-visible { outline: none; }

    /* Fix light-mode top app bar & polish frosted glass */
    .m3-top-app-bar {
      background-color: var(--atlas-topbar-bg);
      backdrop-filter: blur(20px) saturate(145%);
      -webkit-backdrop-filter: blur(20px) saturate(145%);
      border-bottom: 1px solid var(--md-sys-color-outline-variant);
    }
    .m3-top-title {
      font-weight: 800;
      letter-spacing: -0.025em;
    }
    .atlas-ver-pill {
      display: inline-flex;
      align-items: center;
      gap: 4px;
      height: 24px;
      padding: 0 8px;
      border-radius: 999px;
      font-size: 10.5px;
      font-weight: 600;
      font-variant-numeric: tabular-nums;
      letter-spacing: 0.01em;
      color: var(--md-sys-color-on-surface-variant);
      background: var(--md-sys-color-surface-container-high);
      border: 1px solid var(--md-sys-color-outline-variant);
      font-family: inherit;
      cursor: pointer;
      transition: color 150ms, border-color 150ms, background 150ms;
    }
    .atlas-ver-pill:hover {
      color: var(--md-sys-color-primary);
      border-color: var(--md-sys-color-primary);
      background: var(--md-sys-color-primary-container);
    }
    .atlas-ver-pill:focus-visible { outline: 2px solid var(--md-sys-color-primary); outline-offset: 2px; }
    .atlas-sec-pill {
      display: inline-flex;
      align-items: center;
      gap: 5px;
      height: 26px;
      padding: 0 9px;
      border-radius: 999px;
      font-size: 11px;
      font-weight: 600;
      border: 1px solid var(--md-sys-color-outline-variant);
      background: var(--md-sys-color-surface-container);
      color: var(--md-sys-color-on-surface-variant);
      cursor: pointer;
      transition: border-color 150ms, color 150ms, background 150ms;
    }
    .atlas-sec-pill.ok {
      color: var(--atlas-success);
      border-color: rgba(52, 211, 153, 0.35);
      background: rgba(52, 211, 153, 0.10);
    }
    .atlas-sec-pill.warn {
      color: var(--atlas-gold);
      border-color: rgba(248, 180, 119, 0.42);
      background: rgba(248, 180, 119, 0.12);
    }
    html[data-theme="light"] .atlas-sec-pill.ok {
      border-color: rgba(20, 122, 75, 0.28);
      background: rgba(20, 122, 75, 0.08);
    }
    html[data-theme="light"] .atlas-sec-pill.warn {
      border-color: rgba(161, 93, 0, 0.28);
      background: rgba(161, 93, 0, 0.09);
    }
    @media (max-width: 640px) {
      .atlas-ver-pill, .atlas-hide-xs { display: none !important; }
    }

    /* Smooth tab entrance */
    @keyframes atlasTabIn {
      from { opacity: 0; transform: translateY(6px); }
      to { opacity: 1; transform: translateY(0); }
    }
    .m3-tab-pane.active {
      animation: atlasTabIn 220ms var(--md-sys-motion-easing-emphasized-decelerate);
    }

    /* Unified crisp vector icons */
    .atlas-ico {
      width: 16px;
      height: 16px;
      display: inline-block;
      vertical-align: -0.18em;
      flex-shrink: 0;
      fill: currentColor;
    }
    .atlas-ico-stroke {
      fill: none;
      stroke: currentColor;
      stroke-width: 1.9;
      stroke-linecap: round;
      stroke-linejoin: round;
    }
    .atlas-ico-xs { width: 13px; height: 13px; }
    .atlas-ico-sm { width: 15px; height: 15px; }
    .atlas-ico-md { width: 18px; height: 18px; }
    .atlas-ico-lg { width: 22px; height: 22px; }
    .atlas-ico-xl { width: 28px; height: 28px; }

    /* Consistent icon+label alignment */
    .m3-pill-btn, .m3-filter-chip, .m3-card-btn, .m3-dialog-title, .atlas-tag,
    .atlas-ap-chip, .atlas-ap-sync, .m3-badge-type, .m3-rating-badge, .m3-banner-title, .atlas-src-name {
      display: inline-flex;
      align-items: center;
      gap: 6px;
    }
    .m3-dialog-title { gap: 9px; }
    .m3-banner-title { display: flex; gap: 9px; }
    .atlas-src-name { display: flex; gap: 7px; }
    .atlas-ap-chip, .atlas-ap-sync { justify-content: center; gap: 5px; }
    .m3-pill-btn { font-weight: 600; letter-spacing: -0.005em; transition: transform 140ms, background 150ms, border-color 150ms, box-shadow 150ms; }
    .m3-pill-btn:active { transform: scale(0.98); }

    /* Keyboard shortcut pill */
    .atlas-kbd-group {
      display: inline-flex;
      align-items: center;
      gap: 3px;
      flex-shrink: 0;
    }
    .atlas-kbd {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      min-width: 22px;
      height: 22px;
      padding: 0 6px;
      border-radius: 6px;
      font-family: var(--font-family);
      font-size: 10.5px;
      font-weight: 600;
      color: var(--md-sys-color-on-surface-variant);
      background: var(--md-sys-color-surface-container-highest);
      border: 1px solid var(--md-sys-color-outline-variant);
      box-shadow: 0 1px 0 var(--md-sys-color-outline-variant);
      line-height: 1;
    }
    @media (max-width: 720px) { .atlas-kbd-group { display: none; } }

    /* CSS border loading spinner */
    @keyframes atlasSpin { to { transform: rotate(360deg); } }
    .atlas-spinner {
      display: inline-block;
      width: 15px;
      height: 15px;
      border: 2px solid currentColor;
      border-right-color: transparent;
      border-radius: 50%;
      animation: atlasSpin 0.72s linear infinite;
      flex-shrink: 0;
    }
    .atlas-spinner.lg { width: 28px; height: 28px; border-width: 2.5px; color: var(--md-sys-color-primary); }

    /* Animated 3-bar equalizer for active radio / audio track */
    @keyframes atlasEq1 { 0%, 100% { height: 4px; } 50% { height: 14px; } }
    @keyframes atlasEq2 { 0%, 100% { height: 12px; } 45% { height: 4px; } 80% { height: 15px; } }
    @keyframes atlasEq3 { 0%, 100% { height: 6px; } 35% { height: 14px; } 70% { height: 5px; } }
    .atlas-eq {
      display: inline-flex;
      align-items: flex-end;
      gap: 2px;
      height: 15px;
      width: 14px;
      flex-shrink: 0;
    }
    .atlas-eq i {
      display: block;
      width: 3px;
      border-radius: 2px;
      background: currentColor;
      height: 4px;
    }
    .atlas-eq.playing i:nth-child(1) { animation: atlasEq1 0.8s ease-in-out infinite; }
    .atlas-eq.playing i:nth-child(2) { animation: atlasEq2 0.65s ease-in-out infinite; }
    .atlas-eq.playing i:nth-child(3) { animation: atlasEq3 0.9s ease-in-out infinite; }

    /* Skeleton shimmer loaders */
    @keyframes atlasShimmer {
      0% { background-position: -200% 0; }
      100% { background-position: 200% 0; }
    }
    .atlas-skel {
      background: linear-gradient(
        90deg,
        var(--md-sys-color-surface-container) 25%,
        var(--md-sys-color-surface-container-high) 50%,
        var(--md-sys-color-surface-container) 75%
      );
      background-size: 200% 100%;
      animation: atlasShimmer 1.35s ease-in-out infinite;
      border-radius: 10px;
    }
    .atlas-skel-card {
      border-radius: 16px;
      overflow: hidden;
      border: 1px solid var(--md-sys-color-outline-variant);
      background: var(--md-sys-color-surface-container);
    }
    .atlas-skel-poster { width: 100%; aspect-ratio: 2 / 3; border-radius: 0; }
    .atlas-skel-body { padding: 12px; display: flex; flex-direction: column; gap: 8px; }
    .atlas-skel-line { height: 12px; }
    .atlas-skel-live {
      height: 118px;
      border-radius: 16px;
      border: 1px solid var(--md-sys-color-outline-variant);
    }

    /* Refined snackbar pill */
    .m3-snackbar {
      border-radius: 14px;
      padding: 11px 18px;
      border: 1px solid var(--atlas-glass-border);
      max-width: min(92vw, 480px);
      gap: 10px;
    }
    body.has-mini-player .m3-snackbar { bottom: 96px; }
    @media (max-width: 839px) {
      .m3-snackbar { bottom: 92px; }
      body.has-mini-player .m3-snackbar { bottom: 166px; }
    }
    .atlas-toast-ico {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      width: 24px;
      height: 24px;
      border-radius: 50%;
      flex-shrink: 0;
      background: rgba(52, 211, 153, 0.18);
      color: var(--atlas-success);
    }
    .atlas-toast-ico.warn { background: rgba(248, 180, 119, 0.22); color: var(--atlas-gold); }
    .atlas-toast-ico.error { background: rgba(239, 107, 107, 0.22); color: var(--md-sys-color-error); }
    .atlas-toast-ico.info { background: rgba(125, 211, 252, 0.22); color: var(--atlas-sky); }
    .atlas-toast-ico.accent { background: rgba(245, 152, 121, 0.22); color: var(--md-sys-color-primary); }

    /* Server Overview quick-launch cards */
    .atlas-overview-grid {
      display: grid;
      grid-template-columns: repeat(5, minmax(0, 1fr));
      gap: 12px;
      margin: 0 0 24px;
    }
    @media (max-width: 1024px) {
      .atlas-overview-grid { grid-template-columns: repeat(3, minmax(0, 1fr)); }
    }
    @media (max-width: 580px) {
      .atlas-overview-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 9px; }
    }
    .atlas-stat-card {
      appearance: none;
      text-align: left;
      width: 100%;
      padding: 14px 16px;
      border-radius: 16px;
      background: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      color: var(--md-sys-color-on-surface);
      display: flex;
      align-items: center;
      gap: 12px;
      cursor: pointer;
      transition: transform 160ms var(--md-sys-motion-easing-emphasized), border-color 160ms, box-shadow 160ms, background 160ms;
    }
    .atlas-stat-card:hover {
      transform: translateY(-2px);
      border-color: var(--md-sys-color-primary);
      box-shadow: var(--md-sys-elevation-2);
    }
    .atlas-stat-icon {
      width: 38px;
      height: 38px;
      border-radius: 11px;
      display: flex;
      align-items: center;
      justify-content: center;
      flex-shrink: 0;
      background: var(--md-sys-color-primary-container);
      color: var(--md-sys-color-primary);
    }
    .atlas-stat-icon.live { background: rgba(52, 211, 153, 0.14); color: var(--atlas-success); }
    .atlas-stat-icon.radio { background: rgba(125, 211, 252, 0.15); color: var(--atlas-sky); }
    .atlas-stat-icon.media { background: rgba(248, 180, 119, 0.16); color: var(--atlas-gold); }
    .atlas-stat-icon.prov { background: rgba(194, 160, 255, 0.16); color: #C2A0FF; }
    html[data-theme="light"] .atlas-stat-icon.prov { color: #7043B5; }
    .atlas-stat-val {
      font-size: 20px;
      font-weight: 800;
      letter-spacing: -0.03em;
      font-variant-numeric: tabular-nums;
      line-height: 1.1;
    }
    .atlas-stat-lbl {
      font-size: 11.5px;
      font-weight: 500;
      color: var(--md-sys-color-on-surface-variant);
      margin-top: 2px;
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }

    /* Discover Hero banner & curated feed */
    .atlas-hero {
      position: relative;
      border-radius: 22px;
      overflow: hidden;
      min-height: 240px;
      margin-bottom: 24px;
      border: 1px solid var(--md-sys-color-outline-variant);
      background: var(--md-sys-color-surface-container);
      display: flex;
      align-items: flex-end;
      box-shadow: var(--md-sys-elevation-2);
    }
    .atlas-hero-bg {
      position: absolute;
      inset: 0;
      width: 100%;
      height: 100%;
      object-fit: cover;
      object-position: center 25%;
      filter: brightness(0.72) saturate(1.08);
      transition: transform 600ms ease;
    }
    .atlas-hero:hover .atlas-hero-bg { transform: scale(1.02); }
    .atlas-hero-scrim {
      position: absolute;
      inset: 0;
      background: linear-gradient(95deg, rgba(7, 12, 22, 0.94) 0%, rgba(7, 12, 22, 0.72) 52%, rgba(7, 12, 22, 0.18) 100%),
                  linear-gradient(to top, rgba(7, 12, 22, 0.92) 0%, transparent 55%);
    }
    .atlas-hero-body {
      position: relative;
      z-index: 2;
      padding: 28px 30px;
      max-width: 640px;
      color: #F8FAFC;
    }
    .atlas-hero-kicker {
      display: inline-flex;
      align-items: center;
      gap: 6px;
      font-size: 11px;
      font-weight: 700;
      text-transform: uppercase;
      letter-spacing: 0.08em;
      color: #F59879;
      margin-bottom: 8px;
    }
    .atlas-hero-title {
      font-size: clamp(22px, 3vw, 32px);
      font-weight: 800;
      letter-spacing: -0.03em;
      line-height: 1.12;
      margin-bottom: 8px;
    }
    .atlas-hero-meta {
      display: flex;
      align-items: center;
      gap: 10px;
      flex-wrap: wrap;
      font-size: 12.5px;
      color: #CBD5E1;
      margin-bottom: 10px;
      font-variant-numeric: tabular-nums;
    }
    .atlas-hero-overview {
      font-size: 13px;
      line-height: 1.55;
      color: rgba(248, 250, 252, 0.82);
      display: -webkit-box;
      -webkit-line-clamp: 2;
      -webkit-box-orient: vertical;
      overflow: hidden;
      margin-bottom: 16px;
    }
    .atlas-quick-pills {
      display: flex;
      gap: 8px;
      flex-wrap: wrap;
      justify-content: center;
      margin-top: 14px;
    }

    /* Card hover polish */
    .m3-media-card, .m3-live-card, .m3-provider-card {
      transition: transform 180ms var(--md-sys-motion-easing-emphasized), border-color 180ms, box-shadow 180ms;
    }
    .m3-media-card:hover { transform: translateY(-3px); box-shadow: var(--md-sys-elevation-3); }
    .m3-live-card:hover { transform: translateY(-2px); border-color: var(--md-sys-color-primary); box-shadow: var(--md-sys-elevation-2); }
    .m3-provider-card:hover { transform: translateY(-2px); border-color: var(--md-sys-color-primary); }

    /* Live TV monogram fallback & EPG Now/Next strip */
    .atlas-ch-avatar-wrap {
      position: relative;
      width: 52px;
      height: 52px;
      flex-shrink: 0;
    }
    .atlas-ch-avatar-wrap .m3-live-logo {
      width: 52px;
      height: 52px;
      display: block;
    }
    .atlas-ch-monogram {
      width: 52px;
      height: 52px;
      border-radius: 14px;
      background: var(--md-sys-color-primary-container);
      color: var(--md-sys-color-primary);
      border: 1px solid var(--md-sys-color-outline-variant);
      display: flex;
      align-items: center;
      justify-content: center;
      font-size: 15px;
      font-weight: 800;
      letter-spacing: -0.02em;
    }
    .atlas-epg-strip {
      margin: 2px 0 6px;
      padding: 7px 10px;
      border-radius: 10px;
      background: var(--md-sys-color-surface-container-high);
      border: 1px solid var(--md-sys-color-outline-variant);
      display: flex;
      flex-direction: column;
      gap: 5px;
    }
    .atlas-epg-row {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      font-size: 11.5px;
    }
    .atlas-epg-now {
      color: var(--md-sys-color-on-surface);
      font-weight: 600;
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
      min-width: 0;
      flex: 1;
    }
    .atlas-epg-time {
      color: var(--md-sys-color-on-surface-variant);
      font-size: 10.5px;
      font-variant-numeric: tabular-nums;
      flex-shrink: 0;
    }
    .atlas-epg-bar,
    .atlas-epg-track {
      width: 100%;
      height: 3.5px;
      border-radius: 999px;
      background: var(--md-sys-color-outline-variant);
      overflow: hidden;
    }
    .atlas-epg-fill {
      height: 100%;
      border-radius: 999px;
      background: var(--md-sys-color-primary);
      transition: width 0.3s ease;
    }
    .atlas-epg-next {
      font-size: 10.5px;
      color: var(--md-sys-color-on-surface-variant);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
      opacity: 0.85;
    }
    .atlas-live-pill {
      display: inline-flex;
      align-items: center;
      gap: 5px;
      padding: 2px 8px;
      border-radius: 999px;
      font-size: 10px;
      font-weight: 700;
      letter-spacing: 0.06em;
      text-transform: uppercase;
      background: rgba(239, 107, 107, 0.16);
      color: var(--md-sys-color-error);
      border: 1px solid rgba(239, 107, 107, 0.35);
    }
    .atlas-live-pill::before {
      content: "";
      width: 6px;
      height: 6px;
      border-radius: 50%;
      background: currentColor;
    }

    /* Full-page Media & Radio Tab */
    .atlas-seg-bar {
      display: inline-flex;
      padding: 4px;
      border-radius: 14px;
      background: var(--md-sys-color-surface-container-high);
      border: 1px solid var(--md-sys-color-outline-variant);
      gap: 4px;
    }
    .atlas-seg-btn {
      display: inline-flex;
      align-items: center;
      gap: 7px;
      height: 38px;
      padding: 0 16px;
      border-radius: 10px;
      border: none;
      background: transparent;
      color: var(--md-sys-color-on-surface-variant);
      font-family: var(--font-family);
      font-size: 13px;
      font-weight: 600;
      cursor: pointer;
      transition: background 160ms, color 160ms, box-shadow 160ms;
    }
    .atlas-seg-btn.active {
      background: var(--md-sys-color-primary);
      color: var(--md-sys-color-on-primary);
      box-shadow: var(--md-sys-elevation-1);
    }
    .atlas-seg-count {
      font-size: 11px;
      font-weight: 700;
      font-variant-numeric: tabular-nums;
      opacity: 0.85;
      padding: 1px 6px;
      border-radius: 999px;
      background: rgba(0, 0, 0, 0.15);
    }
    .atlas-seg-btn:not(.active) .atlas-seg-count {
      background: var(--md-sys-color-surface-container);
    }

    .atlas-radio-grid {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(290px, 1fr));
      gap: 12px;
    }
    .atlas-radio-card {
      display: flex;
      align-items: center;
      gap: 12px;
      padding: 14px;
      border-radius: 16px;
      background: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      transition: transform 150ms, border-color 150ms, box-shadow 150ms;
    }
    .atlas-radio-card:hover {
      transform: translateY(-2px);
      border-color: var(--md-sys-color-primary);
      box-shadow: var(--md-sys-elevation-2);
    }
    .atlas-radio-card.playing {
      border-color: var(--md-sys-color-primary);
      background: linear-gradient(135deg, var(--md-sys-color-surface-container) 0%, var(--md-sys-color-surface-container-high) 100%);
      box-shadow: 0 0 0 1px var(--md-sys-color-primary);
    }
    .atlas-radio-card.disabled {
      opacity: 0.56;
    }
    .atlas-play-circle {
      width: 42px;
      height: 42px;
      border-radius: 50%;
      border: 1px solid var(--md-sys-color-outline-variant);
      background: var(--md-sys-color-surface-container-high);
      color: var(--md-sys-color-on-surface);
      display: inline-flex;
      align-items: center;
      justify-content: center;
      flex-shrink: 0;
      cursor: pointer;
      transition: transform 140ms, background 150ms, color 150ms, border-color 150ms;
    }
    .atlas-play-circle:hover, .atlas-play-circle.active {
      background: var(--md-sys-color-primary);
      color: var(--md-sys-color-on-primary);
      border-color: var(--md-sys-color-primary);
      transform: scale(1.05);
    }
    .atlas-form-card {
      padding: 16px;
      border-radius: 16px;
      background: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      margin-bottom: 16px;
    }
    .atlas-dropzone {
      border: 1.5px dashed var(--md-sys-color-outline);
      border-radius: 18px;
      padding: 22px 20px;
      background: var(--md-sys-color-surface-container);
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
      flex-wrap: wrap;
      margin-bottom: 16px;
      transition: border-color 160ms, background 160ms, transform 160ms;
    }
    .atlas-dropzone.dragover {
      border-color: var(--md-sys-color-primary);
      background: var(--md-sys-color-primary-container);
      transform: scale(1.005);
    }
    .atlas-progress-wrap {
      width: 100%;
      display: none;
      flex-direction: column;
      gap: 6px;
      margin-top: 8px;
    }
    .atlas-progress-wrap.show,
    .atlas-progress-wrap.open { display: flex; }
    .atlas-progress-track {
      width: 100%;
      height: 6px;
      border-radius: 999px;
      background: var(--md-sys-color-surface-container-highest);
      overflow: hidden;
    }
    .atlas-progress-fill {
      height: 100%;
      width: 0%;
      border-radius: 999px;
      background: var(--md-sys-color-primary);
      transition: width 120ms linear;
    }
    .atlas-media-list {
      display: flex;
      flex-direction: column;
      gap: 8px;
    }
    .atlas-media-row {
      display: flex;
      align-items: center;
      gap: 12px;
      padding: 11px 14px;
      border-radius: 14px;
      background: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      transition: border-color 150ms, background 150ms;
    }
    .atlas-media-row:hover {
      border-color: var(--md-sys-color-outline);
      background: var(--md-sys-color-surface-container-high);
    }
    .atlas-media-row.playing {
      border-color: var(--md-sys-color-primary);
      box-shadow: 0 0 0 1px var(--md-sys-color-primary);
    }
    .atlas-media-badge {
      display: inline-flex;
      align-items: center;
      gap: 4px;
      padding: 2px 7px;
      border-radius: 6px;
      font-size: 10px;
      font-weight: 700;
      text-transform: uppercase;
      letter-spacing: 0.04em;
      background: var(--md-sys-color-surface-container-highest);
      color: var(--md-sys-color-on-surface-variant);
    }
    .atlas-media-badge.video { color: var(--atlas-sky); background: rgba(125, 211, 252, 0.14); }
    .atlas-media-badge.audio { color: var(--atlas-gold); background: rgba(248, 180, 119, 0.16); }
    .atlas-video-stage {
      display: none;
      margin-bottom: 18px;
      padding: 14px;
      border-radius: 18px;
      background: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      box-shadow: var(--md-sys-elevation-2);
    }
    .atlas-video-stage.open {
      display: block;
    }
    .atlas-video-stage video {
      width: 100%;
      max-height: 460px;
      border-radius: 12px;
      background: #000;
      display: block;
    }

    /* Persistent Floating Audio / Radio Mini-Player */
    .atlas-mini-player {
      position: fixed;
      left: 104px;
      right: 16px;
      bottom: 14px;
      z-index: 110;
      display: none;
      align-items: center;
      gap: 14px;
      padding: 10px 16px;
      border-radius: 18px;
      background: var(--atlas-topbar-bg);
      backdrop-filter: blur(22px) saturate(160%);
      -webkit-backdrop-filter: blur(22px) saturate(160%);
      border: 1px solid var(--md-sys-color-outline-variant);
      box-shadow: var(--md-sys-elevation-4);
      color: var(--md-sys-color-on-surface);
    }
    .atlas-mini-player.open { display: flex; animation: atlasTabIn 200ms ease-out; }
    @media (max-width: 839px) {
      .atlas-mini-player {
        left: 10px;
        right: 10px;
        bottom: calc(82px + env(safe-area-inset-bottom, 0px));
        padding: 9px 12px;
        gap: 10px;
      }
      .atlas-mp-vol { display: none !important; }
      .m3-bottom-label { font-size: 10.5px; }
    }
    .atlas-mp-art {
      width: 42px;
      height: 42px;
      border-radius: 12px;
      background: var(--md-sys-color-primary-container);
      color: var(--md-sys-color-primary);
      display: flex;
      align-items: center;
      justify-content: center;
      flex-shrink: 0;
    }
    .atlas-mp-meta { min-width: 0; flex: 1; max-width: 260px; }
    .atlas-mp-title {
      font-size: 13px;
      font-weight: 700;
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
    }
    .atlas-mp-sub {
      font-size: 11px;
      color: var(--md-sys-color-on-surface-variant);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
      margin-top: 1px;
    }
    .atlas-mp-controls { display: flex; align-items: center; gap: 4px; flex-shrink: 0; }
    .atlas-mp-seek {
      flex: 2;
      display: flex;
      align-items: center;
      gap: 8px;
      min-width: 120px;
    }
    @media (max-width: 680px) {
      .atlas-mp-seek-track { display: none; }
      .atlas-mp-seek { flex: 0 0 auto; min-width: auto; }
      .atlas-mp-meta { max-width: none; }
    }
    .atlas-range {
      -webkit-appearance: none;
      appearance: none;
      width: 100%;
      height: 4px;
      border-radius: 999px;
      background: var(--md-sys-color-outline-variant);
      cursor: pointer;
      accent-color: var(--md-sys-color-primary);
    }
    .atlas-mp-time {
      font-size: 10.5px;
      color: var(--md-sys-color-on-surface-variant);
      font-variant-numeric: tabular-nums;
      min-width: 34px;
      text-align: center;
    }
    .atlas-mp-vol {
      display: flex;
      align-items: center;
      gap: 6px;
      width: 104px;
      flex-shrink: 0;
    }

    /* Connect modal clean endpoint grid */
    .atlas-ep-list { display: flex; flex-direction: column; gap: 10px; }
    .atlas-ep-item {
      padding: 11px 14px;
      border-radius: 13px;
      background: var(--md-sys-color-surface-container);
      border: 1px solid var(--md-sys-color-outline-variant);
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 10px;
      flex-wrap: wrap;
    }
    .atlas-ep-meta { min-width: 0; flex: 1; }
    .atlas-ep-name { font-size: 12.5px; font-weight: 700; color: var(--md-sys-color-on-surface); }
    .atlas-ep-url {
      font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
      font-size: 11.5px;
      color: var(--md-sys-color-on-surface-variant);
      white-space: nowrap;
      overflow: hidden;
      text-overflow: ellipsis;
      margin-top: 2px;
    }

    /* Provider category squircle fallback */
    .atlas-prov-ico-fallback {
      width: 100%;
      height: 100%;
      display: flex;
      align-items: center;
      justify-content: center;
      color: var(--md-sys-color-primary);
    }

    /* Load more button row */
    .atlas-load-more {
      grid-column: 1 / -1;
      display: flex;
      align-items: center;
      justify-content: center;
      gap: 10px;
      padding: 18px 0 8px;
    }

    /* Compact media toolbar */
    .atlas-toolbar {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 10px;
      flex-wrap: wrap;
      margin-bottom: 14px;
    }

    /* TubeHaus-inspired YouTube browsing: compact search, sticky chips, and a classic video feed. */
    .atlas-yt-topbar { position:relative; display:flex; align-items:center; justify-content:center; gap:14px; width:100%; margin:0 auto 14px; padding-right:50px; }
    .atlas-yt-search { flex:1; min-width:0; margin:0; max-width:728px; }
    .atlas-yt-profile-control { position:absolute; right:0; top:50%; flex:0 0 auto; transform:translateY(-50%); }
    .atlas-yt-avatar { display:flex; width:38px; height:38px; align-items:center; justify-content:center; border:0; border-radius:50%; background:var(--md-sys-color-primary); color:var(--md-sys-color-on-primary); font-size:14px; font-weight:700; cursor:pointer; }
    .atlas-yt-avatar:hover { filter:brightness(1.08); }
    .atlas-yt-profile-menu { position:absolute; z-index:30; top:calc(100% + 10px); right:0; width:min(280px, calc(100vw - 36px)); padding:8px; border:1px solid var(--md-sys-color-outline-variant); border-radius:8px; background:var(--md-sys-color-surface-container-high); box-shadow:0 4px 24px #0004; }
    .atlas-yt-profile-menu[hidden] { display:none !important; }
    .atlas-yt-profile-option { display:flex; width:100%; align-items:center; gap:11px; padding:10px; border:0; border-radius:6px; background:transparent; color:var(--md-sys-color-on-surface); text-align:left; cursor:pointer; }
    .atlas-yt-profile-option:hover,.atlas-yt-profile-option.active { background:var(--md-sys-color-surface-container-highest); }
    .atlas-yt-profile-option .atlas-yt-profile-initial { display:grid; width:34px; height:34px; flex:0 0 auto; place-items:center; border-radius:50%; background:var(--md-sys-color-secondary-container); color:var(--md-sys-color-on-secondary-container); font-size:12px; font-weight:700; }
    .atlas-yt-profile-option .atlas-yt-profile-name { min-width:0; flex:1; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; font-size:13px; font-weight:600; }
    .atlas-yt-profile-option .atlas-yt-profile-check { color:var(--md-sys-color-primary); font-size:16px; }
    .atlas-yt-add-profile { display:flex; width:100%; align-items:center; gap:10px; margin-top:7px; padding:12px 10px 8px; border:0; border-top:1px solid var(--md-sys-color-outline-variant); border-radius:0; background:transparent; color:var(--md-sys-color-primary); text-align:left; font-weight:650; cursor:pointer; }
    .atlas-yt-add-profile:hover { background:var(--md-sys-color-surface-container-highest); }
    .atlas-yt-toolbar { display:flex; align-items:center; gap:12px; overflow-x:auto; margin:0 -24px 20px; padding:10px 24px; background:var(--md-sys-color-surface); border-bottom:1px solid var(--md-sys-color-outline-variant); scrollbar-width:none; }
    .atlas-yt-toolbar::-webkit-scrollbar { display:none; }
    #ytViewFilters { display:flex; flex-wrap:nowrap; gap:12px; }
    #ytViewFilters .m3-filter-chip { flex:none; white-space:nowrap; min-height:32px; padding:0 12px; border:0; border-radius:8px; background:var(--md-sys-color-surface-container-high); color:var(--md-sys-color-on-surface); font-size:14px; font-weight:550; }
    #ytViewFilters .m3-filter-chip:hover { background:var(--md-sys-color-surface-container-highest); }
    #ytViewFilters .m3-filter-chip.active { color:var(--md-sys-color-surface); background:var(--md-sys-color-on-surface); }
    .atlas-yt-grid { display:grid; grid-template-columns:repeat(4,minmax(0,1fr)); gap:38px 16px; }
    .atlas-yt-card { position:relative; min-width:0; overflow:visible; border:0; border-radius:0; background:transparent; box-shadow:none; }
    .atlas-yt-card:hover { box-shadow:none; border-color:transparent; }
    .atlas-yt-thumb-wrap { position:relative; overflow:hidden; aspect-ratio:16/9; border-radius:8px; background:#111; cursor:pointer; }
    .atlas-yt-thumb-wrap:focus-visible { outline:2px solid var(--md-sys-color-primary); outline-offset:3px; }
    .atlas-yt-thumb { display:block; width:100%; height:100%; object-fit:cover; background:var(--md-sys-color-surface-container-highest); }
    .atlas-yt-duration { position:absolute; right:4px; bottom:4px; padding:3px 4px; border-radius:2px; background:#000d; color:#fff; font-size:12px; font-weight:600; line-height:1; letter-spacing:.2px; }
    .atlas-yt-watch-overlay { position:absolute; top:7px; right:7px; display:grid; width:32px; height:32px; place-items:center; border:0; border-radius:4px; background:#111d; color:#fff; opacity:0; cursor:pointer; transition:opacity 140ms ease; }
    .atlas-yt-card:hover .atlas-yt-watch-overlay,.atlas-yt-watch-overlay:focus-visible { opacity:1; }
    .atlas-yt-watch-overlay svg { width:20px; height:20px; fill:currentColor; }
    .atlas-yt-card-body { display:flex; align-items:flex-start; gap:12px; padding:12px 0 0; }
    .atlas-yt-channel-avatar { position:relative; display:grid; width:36px; height:36px; flex:0 0 36px; overflow:hidden; place-items:center; border-radius:50%; background:var(--md-sys-color-secondary-container); color:var(--md-sys-color-on-secondary-container); font-size:12px; font-weight:700; }
    .atlas-yt-channel-image { position:absolute; inset:0; z-index:1; width:100%; height:100%; border-radius:inherit; object-fit:cover; }
    .atlas-yt-avatar-letter { position:relative; z-index:0; }
    button.atlas-yt-channel-avatar { padding:0; border:0; cursor:pointer; }
    .atlas-yt-channel-link { display:inline; padding:0; border:0; background:transparent; color:var(--md-sys-color-on-surface-variant); font:inherit; text-align:left; cursor:pointer; }
    .atlas-yt-channel-link:hover { color:var(--md-sys-color-primary); text-decoration:underline; }
    .atlas-yt-card-copy { min-width:0; flex:1; }
    .atlas-yt-card-title { display:-webkit-box; overflow:hidden; -webkit-box-orient:vertical; -webkit-line-clamp:2; font-size:14px; font-weight:550; line-height:20px; color:var(--md-sys-color-on-surface); margin:0 0 5px; cursor:pointer; }
    .atlas-yt-card-title:hover { color:var(--md-sys-color-on-surface); }
    .atlas-yt-card-meta { font-size:12px; line-height:18px; color:var(--md-sys-color-on-surface-variant); overflow-wrap:anywhere; }
    .atlas-yt-actions { display:flex; gap:6px; flex-wrap:wrap; margin-top:7px; }
    .atlas-yt-actions .m3-pill-btn { min-height:29px; height:29px; padding:0 10px; font-size:11px; }
    .atlas-yt-actions .m3-pill-btn.is-followed { border-color:var(--md-sys-color-outline-variant); color:var(--md-sys-color-on-surface-variant); opacity:1; cursor:default; }
    .atlas-yt-channel-card { display:flex; align-items:center; justify-content:space-between; gap:14px; min-height:74px; padding:14px 18px; border:0; border-bottom:1px solid var(--md-sys-color-outline-variant); border-radius:0; background:transparent; }
    .atlas-yt-channel-info { display:flex; min-width:0; align-items:center; gap:14px; }
    .atlas-yt-channel-card .atlas-yt-channel-avatar { width:48px; height:48px; flex-basis:48px; font-size:15px; }
    .atlas-yt-unfollow { border:0; border-radius:18px; background:var(--md-sys-color-surface-container-high); color:var(--md-sys-color-on-surface); font-weight:650; }
    .atlas-yt-unfollow:hover { background:var(--md-sys-color-surface-container-highest); }
    .atlas-yt-watch-page { width:100%; }
    .atlas-yt-watch-page[hidden],.atlas-yt-channel-page[hidden] { display:none !important; }
    .atlas-yt-channel-page { width:100%; }
    .atlas-yt-channel-header { display:flex; align-items:center; gap:18px; margin:8px 0 20px; padding-bottom:18px; border-bottom:1px solid var(--md-sys-color-outline-variant); }
    .atlas-yt-channel-identity { display:flex; min-width:0; flex:1; align-items:center; gap:18px; }
    .atlas-yt-channel-identity .atlas-yt-channel-avatar { width:96px; height:96px; flex-basis:96px; font-size:26px; }
    .atlas-yt-channel-identity h2 { margin:0 0 6px; overflow:hidden; font-size:24px; font-weight:650; text-overflow:ellipsis; white-space:nowrap; }
    .atlas-yt-channel-header > .m3-pill-btn.primary { min-height:38px; border-radius:20px; padding:0 18px; }
    .atlas-yt-channel-filters { display:flex; flex-wrap:wrap; align-items:center; gap:12px; margin:0 0 20px; }
    .atlas-yt-channel-search { flex:1 1 250px; min-width:200px; margin:0; }
    .atlas-yt-channel-search .m3-search-input { min-width:0; }
    .atlas-yt-channel-filters select { min-height:40px; }
    .atlas-yt-channel-date-filters { margin:0; }
    .atlas-yt-watch-header { display:flex; align-items:center; gap:16px; margin:8px 0 18px; }
    .atlas-yt-watch-header h2 { min-width:0; margin:0; overflow:hidden; color:var(--md-sys-color-on-surface); font-size:20px; font-weight:600; text-overflow:ellipsis; white-space:nowrap; }
    .atlas-yt-back-button { flex:0 0 auto; border:0; border-radius:20px; background:var(--md-sys-color-surface-container-high); }
    .atlas-yt-back-button:hover { background:var(--md-sys-color-surface-container-highest); }
    .atlas-yt-watch-layout { display:grid; grid-template-columns:minmax(0,1fr) minmax(280px,360px); align-items:start; gap:24px; padding:0 0 24px; }
    .atlas-yt-watch-main { min-width:0; }
    .atlas-yt-player-frame { overflow:hidden; border-radius:8px; background:#000; }
    .atlas-yt-player-video { display:block; width:100%; aspect-ratio:16/9; max-height:calc(100vh - 220px); background:#000; object-fit:contain; }
    .atlas-yt-player-status { padding:10px 14px; color:var(--md-sys-color-on-surface-variant); background:var(--md-sys-color-surface-container); font-size:13px; }
    .atlas-yt-watch-channel { display:flex; align-items:center; gap:12px; padding:16px 0 4px; }
    .atlas-yt-watch-channel .atlas-yt-channel-avatar { width:42px; height:42px; flex-basis:42px; }
    .atlas-yt-watch-channel-copy { display:flex; min-width:0; flex:1; flex-direction:column; gap:4px; }
    .atlas-yt-watch-channel-copy strong { overflow:hidden; text-overflow:ellipsis; white-space:nowrap; font-size:15px; }
    .atlas-yt-watch-channel-copy span { color:var(--md-sys-color-on-surface-variant); font-size:12px; }
    .atlas-yt-watch-actions { display:flex; flex-wrap:wrap; gap:8px; }
    .atlas-yt-watch-actions .m3-pill-btn { min-height:36px; padding:0 14px; border-radius:20px; background:var(--md-sys-color-surface-container-high); }
    .atlas-yt-watch-actions .m3-pill-btn.primary { background:var(--md-sys-color-on-surface); color:var(--md-sys-color-surface); }
    .atlas-yt-upnext { min-width:0; }
    .atlas-yt-upnext h3 { margin:0 0 12px; font-size:16px; font-weight:600; }
    .atlas-yt-next-card { display:grid; grid-template-columns:minmax(110px,42%) minmax(0,1fr); gap:10px; margin-bottom:12px; cursor:pointer; }
    .atlas-yt-next-thumb { position:relative; overflow:hidden; aspect-ratio:16/9; border-radius:6px; background:#111; }
    .atlas-yt-next-thumb img { width:100%; height:100%; object-fit:cover; }
    .atlas-yt-next-copy { min-width:0; padding-top:2px; }
    .atlas-yt-next-title { display:-webkit-box; overflow:hidden; -webkit-box-orient:vertical; -webkit-line-clamp:2; font-size:13px; font-weight:600; line-height:1.4; }
    .atlas-yt-next-meta { overflow:hidden; margin-top:5px; color:var(--md-sys-color-on-surface-variant); font-size:11px; line-height:1.4; text-overflow:ellipsis; }
    .atlas-yt-next-card:hover .atlas-yt-next-title { color:var(--md-sys-color-primary); }
    #ytEmpty[hidden] { display:none !important; }
    @media(max-width:1100px) { .atlas-yt-grid { grid-template-columns:repeat(3,minmax(0,1fr)); } }
    @media(max-width:840px) { .atlas-yt-grid { grid-template-columns:repeat(2,minmax(0,1fr)); gap:30px 14px; } .atlas-yt-watch-layout { grid-template-columns:minmax(0,1fr) 280px; gap:16px; padding-right:16px; padding-left:16px; } .atlas-yt-watch-actions { gap:6px; } }
    @media(max-width:650px) { .atlas-yt-topbar { gap:10px; } .atlas-yt-avatar { width:36px; height:36px; } .atlas-yt-toolbar { margin-right:-16px; margin-left:-16px; padding-right:16px; padding-left:16px; } .atlas-yt-grid { grid-template-columns:1fr; gap:22px; } .atlas-yt-thumb-wrap { border-radius:6px; } .atlas-yt-card-body { gap:10px; padding-top:9px; } .atlas-yt-card-title { font-size:14px; } .atlas-yt-watch-layout { grid-template-columns:minmax(0,1fr); gap:18px; padding:0 0 16px; } .atlas-yt-player-video { max-height:calc(100vh - 240px); } .atlas-yt-watch-channel { align-items:flex-start; flex-wrap:wrap; } .atlas-yt-watch-channel-copy { padding-top:4px; } .atlas-yt-watch-actions { width:100%; padding-left:52px; } .atlas-yt-next-card { grid-template-columns:minmax(100px,38%) minmax(0,1fr); } }
    @media(max-width:650px) { .atlas-yt-channel-header { gap:10px; flex-wrap:wrap; } .atlas-yt-channel-identity { order:-1; flex-basis:100%; gap:12px; } .atlas-yt-channel-identity .atlas-yt-channel-avatar { width:72px; height:72px; flex-basis:72px; } .atlas-yt-channel-identity h2 { font-size:20px; } .atlas-yt-channel-search { flex-basis:100%; } .atlas-yt-channel-date-filters { max-width:100%; overflow-x:auto; flex-wrap:nowrap; } }
    @media(max-width:380px) { .atlas-yt-profile-menu { right:-4px; } }
    .atlas-custom-video-stage { position:relative; width:100%; overflow:hidden; background:#000; }
    .atlas-custom-video-stage:focus-visible { outline:2px solid var(--md-sys-color-primary); outline-offset:2px; }
    .atlas-custom-video-stage > video { display:block; width:100%; max-width:100%; background:#000; }
    .atlas-custom-video-stage:fullscreen,.atlas-custom-video-stage:-webkit-full-screen { display:flex; width:100vw !important; height:100vh !important; max-width:none !important; max-height:none !important; aspect-ratio:auto !important; align-items:center; justify-content:center; border-radius:0; }
    .atlas-custom-video-stage:fullscreen > video,.atlas-custom-video-stage:-webkit-full-screen > video { width:100% !important; height:100% !important; max-width:100% !important; max-height:100% !important; aspect-ratio:auto !important; object-fit:contain !important; }
    .atlas-video-controls { position:absolute; z-index:4; right:0; bottom:0; left:0; display:flex; align-items:center; gap:10px; min-height:54px; padding:10px 14px; color:#fff; background:linear-gradient(transparent,rgba(0,0,0,.86)); opacity:1; transition:opacity .18s ease; }
    .atlas-custom-video-stage.atlas-controls-idle .atlas-video-controls { opacity:.18; }
    .atlas-custom-video-stage.atlas-controls-idle:hover .atlas-video-controls,.atlas-custom-video-stage.atlas-controls-idle:focus-within .atlas-video-controls { opacity:1; }
    .atlas-video-control-btn { display:grid; width:34px; height:34px; flex:0 0 auto; place-items:center; border:0; border-radius:50%; background:transparent; color:#fff; cursor:pointer; }
    .atlas-video-control-btn:hover { background:#ffffff26; }
    .atlas-video-control-btn svg { width:20px; height:20px; fill:currentColor; }
    .atlas-video-time { flex:0 0 auto; font:12px ui-monospace,SFMono-Regular,Menlo,monospace; font-variant-numeric:tabular-nums; white-space:nowrap; }
    .atlas-video-seek { flex:1 1 auto; min-width:35px; accent-color:var(--md-sys-color-primary); }
    .atlas-video-volume { width:76px; flex:0 1 76px; accent-color:var(--md-sys-color-primary); }
    .atlas-video-settings { width:68px; height:30px; border:1px solid #ffffff44; border-radius:8px; background:#111c; color:#fff; }
    .atlas-frame-preview { position:absolute; z-index:6; display:none; width:176px; padding:5px; overflow:hidden; border:1px solid #ffffff55; border-radius:8px; background:#080a0fee; box-shadow:0 6px 22px #0009; pointer-events:none; transform:translateX(-50%); }
    .atlas-frame-preview.visible { display:block; }
    .atlas-frame-preview canvas { display:block; width:166px; height:94px; border-radius:4px; background:#111; object-fit:cover; }
    .atlas-frame-preview span { display:block; padding-top:4px; color:#fff; text-align:center; font:11px ui-monospace,SFMono-Regular,Menlo,monospace; }
    .atlas-frame-preview-source { position:fixed !important; z-index:-1 !important; top:0 !important; left:-2000px !important; width:160px !important; height:90px !important; opacity:.001 !important; pointer-events:none !important; }
    .m3-poster-scrim { pointer-events:none; }
    .m3-poster-box > :not(.m3-poster-img) { pointer-events:none; }
    .m3-poster-img { cursor:pointer; }
    .atlas-title-page { position:fixed; z-index:10040; inset:0; overflow:auto; background:var(--md-sys-color-surface); color:var(--md-sys-color-on-surface); }
    .atlas-title-page[hidden] { display:none !important; }
    .atlas-title-hero { position:relative; min-height:min(560px,72vh); display:flex; align-items:flex-end; padding:clamp(22px,5vw,68px); overflow:hidden; background:var(--md-sys-color-surface-container); }
    .atlas-title-backdrop { position:absolute; inset:0; width:100%; height:100%; object-fit:cover; object-position:center 30%; opacity:.7; }
    .atlas-title-shade { position:absolute; inset:0; background:linear-gradient(90deg,rgba(5,7,10,.96),rgba(5,7,10,.72) 45%,rgba(5,7,10,.18)),linear-gradient(0deg,rgba(5,7,10,.96),transparent 74%); }
    .atlas-title-hero-content { position:relative; z-index:1; width:min(800px,100%); padding-top:68px; }
    .atlas-title-toolbar { position:absolute; z-index:3; top:16px; left:18px; right:18px; display:flex; justify-content:space-between; align-items:center; }
    .atlas-title-heading { margin:10px 0 12px; color:#fff; font-size:clamp(32px,6vw,66px); line-height:1.02; letter-spacing:-.04em; }
    .atlas-title-meta { display:flex; flex-wrap:wrap; align-items:center; gap:10px; color:#e4e8ee; font-size:14px; }
    .atlas-title-overview { max-width:700px; margin:18px 0 22px; color:#e0e3e9; font-size:15px; line-height:1.65; }
    .atlas-title-content { max-width:1450px; margin:0 auto; padding:30px clamp(18px,4vw,56px) 90px; }
    .atlas-title-content h3 { margin:24px 0 12px; font-size:20px; }
    .atlas-cast-row { display:flex; gap:12px; overflow-x:auto; padding:4px 1px 14px; }
    .atlas-cast-card { width:125px; flex:0 0 125px; overflow:hidden; border:1px solid var(--md-sys-color-outline-variant); border-radius:14px; background:var(--md-sys-color-surface-container); }
    .atlas-cast-card img { width:100%; height:150px; object-fit:cover; background:var(--md-sys-color-surface-container-high); }
    .atlas-cast-card strong,.atlas-cast-card span { display:block; padding:0 9px; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
    .atlas-cast-card strong { padding-top:8px; font-size:12px; }
    .atlas-cast-card span { padding-top:3px; padding-bottom:9px; color:var(--md-sys-color-on-surface-variant); font-size:11px; }
    .atlas-title-actions { display:flex; flex-wrap:wrap; gap:10px; }
    .atlas-episode-list { display:grid; gap:8px; margin-top:12px; }
    .atlas-episode-row { display:flex; align-items:center; gap:12px; min-width:0; padding:12px 14px; border:1px solid var(--md-sys-color-outline-variant); border-radius:12px; background:var(--md-sys-color-surface-container); }
    .atlas-episode-still { display:block; width:144px; aspect-ratio:16/9; flex:0 0 144px; object-fit:cover; border-radius:9px; background:var(--md-sys-color-surface-container-highest); }
    .atlas-episode-row strong { flex:1; min-width:0; }
    @media(max-width:600px) { .atlas-episode-row { gap:9px; padding:9px; } .atlas-episode-still { width:104px; flex-basis:104px; } }
    .atlas-settings-grid { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:16px; }
    .atlas-admin-dashboard { display:grid; gap:16px; }
    .atlas-admin-kpis { display:grid; grid-template-columns:repeat(auto-fit,minmax(145px,1fr)); gap:12px; }
    .atlas-admin-kpi { min-width:0; padding:16px; border:1px solid var(--md-sys-color-outline-variant); border-radius:16px; background:var(--md-sys-color-surface-container); }
    .atlas-admin-kpi strong,.atlas-admin-kpi span { display:block; overflow:hidden; text-overflow:ellipsis; }
    .atlas-admin-kpi strong { font-size:22px; line-height:1.2; }
    .atlas-admin-kpi span { margin-top:5px; color:var(--md-sys-color-on-surface-variant); font-size:12px; }
    .atlas-admin-cards { display:grid; grid-template-columns:repeat(auto-fit,minmax(min(100%,290px),1fr)); gap:14px; }
    .atlas-admin-card { min-width:0; padding:18px; border:1px solid var(--md-sys-color-outline-variant); border-radius:17px; background:var(--md-sys-color-surface-container); }
    .atlas-admin-card h3 { margin:0 0 7px; font-size:16px; }
    .atlas-admin-card p { margin:0 0 14px; color:var(--md-sys-color-on-surface-variant); font-size:12.5px; line-height:1.5; }
    .atlas-admin-actions { display:flex; flex-wrap:wrap; gap:8px; }
    .atlas-admin-status { min-height:20px; color:var(--md-sys-color-on-surface-variant); font-size:12px; }
    #tab-admin[hidden], #railTabAdmin[hidden], #bottomTabAdmin[hidden] { display:none !important; }
    @media(max-width:600px) { .atlas-admin-kpi { padding:13px; } .atlas-admin-kpi strong { font-size:19px; } .atlas-admin-card { padding:15px; } }
    .atlas-settings-card { padding:20px; border:1px solid var(--md-sys-color-outline-variant); border-radius:18px; background:var(--md-sys-color-surface-container); }
    .atlas-settings-card h3 { margin:0 0 8px; font-size:17px; }
    .atlas-settings-card p { margin:0 0 14px; color:var(--md-sys-color-on-surface-variant); font-size:13px; line-height:1.5; }
    .atlas-setting-row { display:flex; align-items:center; justify-content:space-between; gap:14px; padding:12px 0; border-top:1px solid var(--md-sys-color-outline-variant); }
    .atlas-setting-row:first-of-type { border-top:0; }
    .atlas-setting-switch { width:42px; height:24px; accent-color:var(--md-sys-color-primary); cursor:pointer; }
    .atlas-history-strip { margin:18px 0 24px; }
    .atlas-history-grid { display:grid; grid-template-columns:repeat(auto-fill,minmax(150px,1fr)); gap:12px; }
    .atlas-history-card { min-width:0; cursor:pointer; }
    .atlas-history-poster { position:relative; overflow:hidden; aspect-ratio:2/3; border-radius:12px; background:var(--md-sys-color-surface-container-high); }
    .atlas-history-poster img { width:100%;height:100%;object-fit:cover; }
    .atlas-history-progress { position:absolute; left:0; right:0; bottom:0; height:4px; background:#ffffff55; }
    .atlas-history-progress i { display:block; height:100%; background:var(--md-sys-color-primary); }
    .atlas-history-name { margin-top:7px; font-size:13px; font-weight:650; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
    .atlas-history-sub { margin-top:3px; color:var(--md-sys-color-on-surface-variant); font-size:11px; }
    html.atlas-compact-cards .m3-media-grid { grid-template-columns:repeat(auto-fill,minmax(145px,1fr)); gap:12px; }
    html.atlas-reduced-motion *,html.atlas-reduced-motion *::before,html.atlas-reduced-motion *::after { scroll-behavior:auto !important; animation-duration:.01ms !important; animation-iteration-count:1 !important; transition-duration:.01ms !important; }
    @media(max-width:700px) { .atlas-settings-grid { grid-template-columns:1fr; } .atlas-title-hero { min-height:68vh; } .atlas-title-shade { background:linear-gradient(0deg,rgba(5,7,10,.98),rgba(5,7,10,.42) 70%,rgba(5,7,10,.18)); } .atlas-title-overview { font-size:14px; } }
    #atlasCatalogPlayerPage { position:fixed; z-index:10050; inset:0; display:flex; flex-direction:column; background:#050607; color:#fff; }
    #atlasCatalogPlayerPage[hidden] { display:none !important; }
    .atlas-catalog-player-header { display:flex; align-items:center; gap:14px; min-height:70px; padding:12px 22px; border-bottom:1px solid #ffffff1c; }
    .atlas-catalog-player-title { min-width:0; flex:1; }
    .atlas-catalog-player-title strong,.atlas-catalog-player-title span { display:block; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
    .atlas-catalog-player-title strong { font-size:16px; }
    .atlas-catalog-player-title span { margin-top:4px; color:#b7bdc6; font-size:12px; }
    .atlas-catalog-player-video-wrap { display:flex; min-height:0; flex:1; align-items:center; justify-content:center; }
    .atlas-catalog-player-video-wrap .atlas-custom-video-stage { width:min(100%, calc((100vh - 150px) * 16 / 9)); max-height:calc(100vh - 120px); aspect-ratio:16/9; }
    .atlas-catalog-player-video-wrap video { width:100%; height:100%; object-fit:contain; }
    .atlas-catalog-player-status { min-height:34px; padding:8px 18px; color:#c9cdd4; text-align:center; font-size:12px; }
    .atlas-catalog-player-status.error { color:#ffb4ab; }
    @media(max-width:650px) { .atlas-video-controls { gap:5px; min-height:48px; padding:7px 8px; } .atlas-video-time { font-size:10px; } .atlas-video-volume { width:48px; flex-basis:48px; } .atlas-video-settings { width:58px; } .atlas-catalog-player-header { min-height:58px; padding:8px 12px; } .atlas-catalog-player-video-wrap .atlas-custom-video-stage { width:100%; max-height:calc(100vh - 112px); } }
    .m3-search-anchor[data-atlas-search-docked="true"] { display: none !important; }
    .atlas-context-search-dock {
      display: none;
      flex: 1 1 280px;
      min-width: 180px;
      max-width: 520px;
      margin: 0 auto;
    }
    .atlas-context-search-dock.active { display: block; }
    .atlas-context-search-dock > * { width: 100%; max-width: none; margin: 0 !important; }
    .atlas-context-search-dock .m3-search-bar {
      width: 100%;
      min-width: 0 !important;
      height: 40px !important;
      margin: 0 !important;
      border-radius: 14px;
    }
    .atlas-context-search-dock .m3-search-input { min-width: 0; }
    @media (max-width: 839px) {
      .m3-top-app-bar {
        display: grid;
        grid-template-columns: minmax(0, 1fr) auto;
        grid-template-areas: "brand actions" "search search";
        height: auto;
        min-height: 64px;
        padding: 8px 14px;
        gap: 8px 10px;
      }
      .m3-top-brand { grid-area: brand; min-width: 0; gap: 7px; }
      .m3-top-actions { grid-area: actions; min-width: 0; }
      .atlas-context-search-dock {
        grid-area: search;
        width: 100%;
        max-width: none;
        min-width: 0;
        margin: 0;
      }
    }

    /* Give poster cards more breathing room while keeping their portrait proportions. */
    @media (min-width: 840px) {
      .m3-media-grid { grid-template-columns: repeat(auto-fill, minmax(240px, 1fr)); }
      .m3-poster-box { height: auto; aspect-ratio: .71; }
      html.atlas-compact-cards .m3-media-grid { grid-template-columns: repeat(auto-fill, minmax(165px, 1fr)); }
    }
    @media (max-width: 839px) {
      .m3-media-grid { grid-template-columns: repeat(auto-fill, minmax(175px, 1fr)); }
      .m3-poster-box { height: auto; aspect-ratio: .71; }
      html.atlas-compact-cards .m3-media-grid { grid-template-columns: repeat(auto-fill, minmax(155px, 1fr)); }
    }

    /* Refined navigation surfaces: a floating desktop rail and a compact mobile dock. */
    @media (min-width: 840px) {
      .m3-nav-rail {
        top: 14px;
        left: 14px;
        bottom: 14px;
        width: 76px;
        height: auto;
        padding: 16px 8px;
        gap: 14px;
        border: 1px solid var(--md-sys-color-outline-variant);
        border-radius: 26px;
        background: color-mix(in srgb, var(--md-sys-color-surface-container-low) 88%, transparent);
        box-shadow: 0 18px 48px rgba(0, 0, 0, .22);
        backdrop-filter: blur(22px) saturate(1.25);
        -webkit-backdrop-filter: blur(22px) saturate(1.25);
      }
      .m3-main-shell { margin-left: 104px; }
      .m3-rail-brand {
        width: 48px;
        height: 48px;
        flex: 0 0 48px;
        margin-bottom: 2px;
        border-radius: 17px;
        background: var(--md-sys-color-surface-container-high);
        border-color: color-mix(in srgb, var(--md-sys-color-primary) 38%, transparent);
        box-shadow: 0 5px 18px rgba(0, 0, 0, .2);
      }
      .m3-brand-logo { width: 40px; height: 40px; border-radius: 13px; }
      .m3-rail-nav { gap: 8px; }
      .m3-rail-item {
        min-height: 58px;
        justify-content: center;
        gap: 4px;
        border-radius: 16px;
      }
      .m3-rail-indicator {
        width: 52px;
        height: 34px;
        border-radius: 13px;
      }
      .m3-rail-item:hover .m3-rail-indicator {
        background: color-mix(in srgb, var(--md-sys-color-on-surface) 8%, transparent);
      }
      .m3-rail-item.active .m3-rail-indicator {
        background: color-mix(in srgb, var(--md-sys-color-primary) 20%, var(--md-sys-color-surface-container-high));
        color: var(--md-sys-color-primary);
        box-shadow: inset 0 0 0 1px color-mix(in srgb, var(--md-sys-color-primary) 20%, transparent);
      }
      .m3-rail-label { font-size: 10px; letter-spacing: .05px; }
      .m3-rail-item:focus-visible,
      .m3-rail-brand:focus-visible { outline: 2px solid var(--md-sys-color-primary); outline-offset: 2px; }
    }

    @media (max-width: 839px) {
      .m3-bottom-nav {
        left: 12px;
        right: 12px;
        bottom: calc(9px + env(safe-area-inset-bottom, 0px));
        width: auto;
        height: 68px;
        padding: 5px 6px;
        border: 1px solid color-mix(in srgb, var(--md-sys-color-outline-variant) 82%, transparent);
        border-radius: 24px;
        background: color-mix(in srgb, var(--md-sys-color-surface-container) 86%, transparent);
        box-shadow: 0 12px 36px rgba(0, 0, 0, .28), inset 0 1px 0 rgba(255, 255, 255, .06);
        backdrop-filter: blur(22px) saturate(1.3);
        -webkit-backdrop-filter: blur(22px) saturate(1.3);
        justify-content: space-between;
        gap: 2px;
        scrollbar-width: none;
      }
      .m3-bottom-nav::-webkit-scrollbar { display: none; }
      .m3-bottom-item {
        min-width: 48px;
        flex: 1 0 48px;
        gap: 3px;
        padding: 4px 2px;
        border-radius: 17px;
      }
      .m3-bottom-indicator {
        width: 44px;
        height: 30px;
        border-radius: 12px;
      }
      .m3-bottom-item.active .m3-bottom-indicator {
        background: color-mix(in srgb, var(--md-sys-color-primary) 21%, var(--md-sys-color-surface-container-high));
        color: var(--md-sys-color-primary);
        box-shadow: inset 0 0 0 1px color-mix(in srgb, var(--md-sys-color-primary) 19%, transparent);
      }
      .m3-bottom-label {
        max-width: 64px;
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
        font-size: 9.5px;
        line-height: 1.1;
      }
      .m3-bottom-item:focus-visible { outline: 2px solid var(--md-sys-color-primary); outline-offset: -2px; }
    }

    /* Phone layout: denser browsing, easier taps, and less work for mobile GPUs. */
    @media (max-width: 839px) {
      .m3-media-grid { grid-template-columns: repeat(auto-fill, minmax(145px, 1fr)); gap: 12px; }
      .m3-poster-box { height: auto; aspect-ratio: .71; }
      .m3-card-body { padding: 12px; gap: 8px; }
      .m3-card-title { font-size: 13.5px; }
    }
    @media (max-width: 600px) {
      body { background-attachment: scroll; }
      .m3-top-app-bar { padding: 8px 12px; gap: 7px 8px; }
      .m3-content-area { padding: 14px 12px calc(100px + env(safe-area-inset-bottom, 0px)); }
      .m3-search-anchor { margin: 8px auto 20px; }
      .m3-search-bar { height: 48px; padding: 0 12px; gap: 9px; }
      .atlas-context-search-dock .m3-search-bar { height: 46px !important; }
      .m3-search-input { min-width: 0; font-size: 16px; }
      .m3-section-header { align-items: flex-start; flex-wrap: wrap; gap: 8px; margin-top: 20px; margin-bottom: 14px; }
      .m3-section-title { font-size: 19px; line-height: 1.25; }
      .m3-chips-row { justify-content: flex-start; gap: 7px; }
      #tab-search .m3-search-anchor > .m3-chips-row {
        flex-wrap: nowrap;
        overflow-x: auto;
        overflow-y: hidden;
        margin-right: -12px;
        margin-left: -12px;
        padding: 2px 12px 7px;
        scrollbar-width: none;
        -webkit-overflow-scrolling: touch;
      }
      #tab-search .m3-search-anchor > .m3-chips-row::-webkit-scrollbar { display: none; }
      .m3-filter-chip { flex: 0 0 auto; min-height: 40px; }
      #liveGroupChips .m3-filter-chip,
      #mrRadioGenreChips .m3-filter-chip { height: 36px; min-height: 36px; padding: 0 11px; }
      .atlas-overview-grid { gap: 8px; margin-bottom: 18px; }
      .atlas-stat-card { min-height: 62px; padding: 10px 11px; gap: 9px; border-radius: 14px; }
      .atlas-stat-icon { width: 34px; height: 34px; border-radius: 10px; }
      .atlas-stat-val { font-size: 18px; }
      .atlas-stat-lbl { font-size: 10.5px; }
      .atlas-streaming-cta { margin: 14px 0 20px; }
      .m3-icon-btn, .m3-search-clear { min-width: 40px; min-height: 40px; }
      .m3-dialog {
        max-height: calc(100vh - 8px);
        max-height: calc(100dvh - env(safe-area-inset-top, 0px) - 8px);
        overscroll-behavior: contain;
        padding-bottom: env(safe-area-inset-bottom, 0px);
      }
      .m3-dialog-header { padding: 20px 16px 12px; }
      .m3-top-app-bar, .m3-bottom-nav, .atlas-mini-player {
        -webkit-backdrop-filter: blur(12px) saturate(1.12);
        backdrop-filter: blur(12px) saturate(1.12);
      }
    }
    @media (max-width: 380px) {
      .m3-content-area { padding-right: 10px; padding-left: 10px; }
      .m3-media-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 9px; }
      .m3-bottom-nav { left: 8px; right: 8px; gap: 0; padding-right: 4px; padding-left: 4px; }
      .m3-bottom-item { min-width: 0; flex: 1 1 0; gap: 2px; padding-right: 0; padding-left: 0; }
      .m3-bottom-indicator { width: 40px; height: 28px; }
      .m3-bottom-label { font-size: 9px; }
    }
    @media (hover: none) {
      .m3-media-card:hover, .m3-live-card:hover, .m3-provider-card:hover { transform: none; }
      .m3-media-card:hover .m3-poster-img { transform: none; }
    }

  </style>
  <script>
    (function() {
      try {
        var raw = localStorage.getItem('atlas_ui_prefs_v1');
        if (raw) {
          var p = JSON.parse(raw);
          if (p.theme === 'light' || p.theme === 'dark') document.documentElement.setAttribute('data-theme', p.theme);
          if (p.palette) document.documentElement.setAttribute('data-accent', p.palette);
          if (p.lang === 'en' || p.lang === 'tr') document.documentElement.lang = p.lang;
        }
      } catch (e) {}
    })();
  </script>
  <script src="https://cdn.jsdelivr.net/npm/hls.js@1/dist/hls.min.js"></script>
</head>
<body>
  <div class="m3-app-root">
    <!-- Desktop Navigation Rail (>= 840px) -->
    <aside class="m3-nav-rail">
      <nav class="m3-rail-nav" aria-label="Main navigation">
        <button class="m3-rail-item active" onclick="switchTab('search')" id="railTabSearch" title="Keşfet & Ara (Ctrl+K)">
          <div class="m3-rail-indicator m3-ripple-container">
            <svg class="m3-icon" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>
          </div>
          <span class="m3-rail-label" data-tr="Keşfet" data-en="Discover">Keşfet</span>
        </button>

        <button class="m3-rail-item" onclick="switchTab('youtube')" id="railTabYouTube" title="YouTube">
          <div class="m3-rail-indicator m3-ripple-container"><svg class="m3-icon" viewBox="0 0 24 24"><path d="M23.5 6.2a3 3 0 0 0-2.1-2.1C19.5 3.6 12 3.6 12 3.6s-7.5 0-9.4.5A3 3 0 0 0 .5 6.2 31 31 0 0 0 0 12a31 31 0 0 0 .5 5.8 3 3 0 0 0 2.1 2.1c1.9.5 9.4.5 9.4.5s7.5 0 9.4-.5a3 3 0 0 0 2.1-2.1A31 31 0 0 0 24 12a31 31 0 0 0-.5-5.8zM9.6 15.6V8.4l6.2 3.6-6.2 3.6z"/></svg></div>
          <span class="m3-rail-label">YouTube</span>
        </button>

        <button class="m3-rail-item" onclick="switchTab('library')" id="railTabLibrary" title="Kütüphanem">
          <div class="m3-rail-indicator m3-ripple-container">
            <svg class="m3-icon" viewBox="0 0 24 24"><path d="M4 6H2v14c0 1.1.9 2 2 2h14v-2H4V6zm16-4H8c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2zm-8 12.5v-9l6 4.5-6 4.5z"/></svg>
            <span class="m3-rail-badge" id="railLibCountBadge">0</span>
          </div>
          <span class="m3-rail-label" data-tr="Kütüphane" data-en="Library">Kütüphane</span>
        </button>

        <button class="m3-rail-item" onclick="switchTab('live')" id="railTabLive" title="Canlı TV">
          <div class="m3-rail-indicator m3-ripple-container">
            <svg class="m3-icon" viewBox="0 0 24 24"><path d="M21 6h-7.59l3.29-3.29L16 2l-4 4-4-4-.71.71L10.59 6H3a2 2 0 0 0-2 2v12c0 1.1.9 2 2 2h18c1.1 0 2-.9 2-2V8a2 2 0 0 0-2-2zm0 14H3V8h18v12zM9 10v8l7-4z"/></svg>
          </div>
          <span class="m3-rail-label" data-tr="Canlı TV" data-en="Live TV">Canlı TV</span>
        </button>

        <button class="m3-rail-item" onclick="switchTab('media')" id="railTabMedia" title="Medya & Radyo">
          <div class="m3-rail-indicator m3-ripple-container">
            <svg class="m3-icon" viewBox="0 0 24 24"><path d="M12 3v10.55c-.59-.34-1.27-.55-2-.55-2.21 0-4 1.79-4 4s1.79 4 4 4 4-1.79 4-4V7h4V3h-6z"/></svg>
          </div>
          <span class="m3-rail-label" data-tr="Medya" data-en="Media">Medya</span>
        </button>

        <button class="m3-rail-item" onclick="switchTab('settings')" id="railTabSettings" title="Settings">
          <div class="m3-rail-indicator m3-ripple-container"><svg class="m3-icon" viewBox="0 0 24 24"><path d="M19.14 12.94c.04-.3.06-.61.06-.94s-.02-.64-.07-.94l2.03-1.58a.5.5 0 0 0 .12-.64l-1.92-3.32a.5.5 0 0 0-.6-.22l-2.39.96a7.2 7.2 0 0 0-1.62-.94l-.36-2.54A.49.49 0 0 0 13.9 2h-3.8a.49.49 0 0 0-.49.42L9.25 4.96c-.59.24-1.13.56-1.62.94l-2.39-.96a.5.5 0 0 0-.6.22L2.72 8.48a.5.5 0 0 0 .12.64l2.03 1.58a6.4 6.4 0 0 0 0 1.88l-2.03 1.58a.5.5 0 0 0-.12.64l1.92 3.32c.12.22.38.3.6.22l2.39-.96c.49.38 1.03.7 1.62.94l.36 2.54c.04.24.25.42.49.42h3.8c.24 0 .45-.18.49-.42l.36-2.54c.59-.24 1.13-.56 1.62-.94l2.39.96c.22.08.48 0 .6-.22l1.92-3.32a.5.5 0 0 0-.12-.64zM12 15.5a3.5 3.5 0 1 1 0-7 3.5 3.5 0 0 1 0 7z"/></svg></div>
          <span class="m3-rail-label" data-tr="Ayarlar" data-en="Settings">Ayarlar</span>
        </button>
        <button class="m3-rail-item" onclick="switchTab('admin')" id="railTabAdmin" title="Admin dashboard" hidden>
          <div class="m3-rail-indicator m3-ripple-container"><svg class="m3-icon" viewBox="0 0 24 24"><path d="M12 2 3 6v5c0 5.25 3.84 10.17 9 11 5.16-.83 9-5.75 9-11V6l-9-4zm0 3.18 6 2.67V11c0 3.9-2.64 7.8-6 8.87C8.64 18.8 6 14.9 6 11V7.85l6-2.67zm-1 3.32v5h2v-5h-2zm0 7v2h2v-2h-2z"/></svg></div>
          <span class="m3-rail-label" data-tr="Yönetim" data-en="Admin">Yönetim</span>
        </button>
      </nav>

      <div class="m3-rail-footer">
        <div id="railUserHeaderBox"></div>
      </div>
    </aside>

    <!-- Main Shell -->
    <div class="m3-main-shell">
      <!-- Top App Bar -->
      <header class="m3-top-app-bar">
        <div class="m3-top-brand">
          <button class="atlas-top-logo-button" type="button" onclick="switchTab('search')" aria-label="Atlas home" title="Atlas home"><img src="/logo.png?v=atlas" class="m3-mobile-logo" alt=""></button>
          <span class="m3-top-title">Atlas</span>
          <button class="atlas-ver-pill" id="atlasVersionBadge" type="button" style="display:none;" onclick="openVersionInfo()" aria-haspopup="dialog" aria-controls="atlasVersionModal" title="About this build">v0.1.30</button>
          <span class="atlas-sec-pill ok atlas-hide-xs" id="atlasTlsBadge" style="display:none; cursor:default;" title="HTTPS / TLS Active">
            <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M18 8h-1V6c0-2.76-2.24-5-5-5S7 3.24 7 6v2H6c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V10c0-1.1-.9-2-2-2zm-6 9c-1.1 0-2-.9-2-2s.9-2 2-2 2 .9 2 2-.9 2-2 2zm3.1-9H8.9V6c0-1.71 1.39-3.1 3.1-3.1 1.71 0 3.1 1.39 3.1 3.1v2z"/></svg>
            <span>HTTPS</span>
          </span>
        </div>

        <div class="atlas-context-search-dock" id="atlasContextSearchDock" role="search" aria-label="Page search"></div>

        <div class="m3-top-actions">
          <button class="atlas-sec-pill atlas-hide-xs" id="atlasAdminBadge" style="display:none;" onclick="openAdminTokenSettings(event)" title="Admin API Token">
            <span id="atlasAdminBadgeIcon"></span>
            <span id="atlasAdminBadgeText"></span>
          </button>


          <button class="m3-pill-btn m3-ripple-container" onclick="openConnectModal()" title="VLC, TV ve Ağ Bağlantısı">
            <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M4 6h18V4H4c-1.1 0-2 .9-2 2v11H0v3h14v-3H4V6zm19 2h-6c-.55 0-1 .45-1 1v10c0 .55.45 1 1 1h6c.55 0 1-.45 1-1V9c0-.55-.45-1-1-1zm-1 9h-4v-7h4v7z"/></svg>
            <span id="headerLanBadge" data-tr="Bağlan" data-en="Connect">Bağlan</span>
          </button>
          <div id="topUserHeaderBox"></div>
        </div>
      </header>

      <!-- Content Area -->
      <main class="m3-content-area">
        <!-- TAB 1: SEARCH & DISCOVER -->
        <section id="tab-search" class="m3-tab-pane active">
          <div id="discoverHomeView">
          <!-- Server Overview Quick-Launch Strip -->
          <div class="atlas-overview-grid" id="atlasOverviewGrid">
            <button class="atlas-stat-card m3-ripple-container" onclick="switchTab('live')">
              <div class="atlas-stat-icon live">
                <svg class="atlas-ico atlas-ico-md" viewBox="0 0 24 24"><path d="M21 6h-7.59l3.29-3.29L16 2l-4 4-4-4-.71.71L10.59 6H3a2 2 0 0 0-2 2v12c0 1.1.9 2 2 2h18c1.1 0 2-.9 2-2V8a2 2 0 0 0-2-2zm0 14H3V8h18v12zM9 10v8l7-4z"/></svg>
              </div>
              <div style="min-width:0;">
                <div class="atlas-stat-val" id="ovLiveCount">—</div>
                <div class="atlas-stat-lbl" data-tr="Canlı Kanal" data-en="Live Channels">Canlı Kanal</div>
              </div>
            </button>
            <button class="atlas-stat-card m3-ripple-container" onclick="openMediaRadioModal('radio')">
              <div class="atlas-stat-icon radio">
                <svg class="atlas-ico atlas-ico-md" viewBox="0 0 24 24"><path d="M3.24 6.15C2.51 6.43 2 7.17 2 8v12a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2V8c0-1.11-.89-2-2-2H8.3l8.26-3.34L15.88 1 3.24 6.15zM7 20c-1.66 0-3-1.34-3-3s1.34-3 3-3 3 1.34 3 3-1.34 3-3 3zm13-8h-2v-2h-2v2H4V8h16v4z"/></svg>
              </div>
              <div style="min-width:0;">
                <div class="atlas-stat-val" id="ovRadioCount">—</div>
                <div class="atlas-stat-lbl" data-tr="Radyo" data-en="Radio Stations">Radyo</div>
              </div>
            </button>
            <button class="atlas-stat-card m3-ripple-container" onclick="openMediaRadioModal('media')">
              <div class="atlas-stat-icon media">
                <svg class="atlas-ico atlas-ico-md" viewBox="0 0 24 24"><path d="M12 3v10.55c-.59-.34-1.27-.55-2-.55-2.21 0-4 1.79-4 4s1.79 4 4 4 4-1.79 4-4V7h4V3h-6z"/></svg>
              </div>
              <div style="min-width:0;">
                <div class="atlas-stat-val" id="ovMediaCount">—</div>
                <div class="atlas-stat-lbl" data-tr="Yerel Medya" data-en="Local Media">Yerel Medya</div>
              </div>
            </button>
            <button class="atlas-stat-card m3-ripple-container" onclick="switchTab('library')">
              <div class="atlas-stat-icon">
                <svg class="atlas-ico atlas-ico-md" viewBox="0 0 24 24"><path d="M4 6H2v14c0 1.1.9 2 2 2h14v-2H4V6zm16-4H8c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2zm-8 12.5v-9l6 4.5-6 4.5z"/></svg>
              </div>
              <div style="min-width:0;">
                <div class="atlas-stat-val" id="ovLibCount">—</div>
                <div class="atlas-stat-lbl" data-tr="Kütüphane" data-en="Library">Kütüphane</div>
              </div>
            </button>
            <button class="atlas-stat-card m3-ripple-container" onclick="switchTab('settings')">
              <div class="atlas-stat-icon prov">
                <svg class="atlas-ico atlas-ico-md" viewBox="0 0 24 24"><path d="M20.5 11H19V7c0-1.1-.9-2-2-2h-4V3.5C13 2.12 11.88 1 10.5 1S8 2.12 8 3.5V5H4c-1.1 0-1.99.9-1.99 2v3.8H3.5c1.49 0 2.7 1.21 2.7 2.7s-1.21 2.7-2.7 2.7H2V20c0 1.1.9 2 2 2h3.8v-1.5c0-1.49 1.21-2.7 2.7-2.7 1.49 0 2.7 1.21 2.7 2.7V22H17c1.1 0 2-.9 2-2v-4h1.5c1.38 0 2.5-1.12 2.5-2.5s-1.12-2.5-2.5-2.5z"/></svg>
              </div>
              <div style="min-width:0;">
                <div class="atlas-stat-val" id="ovProvCount">—</div>
                <div class="atlas-stat-lbl" data-tr="Sağlayıcı" data-en="Providers">Sağlayıcı</div>
              </div>
            </button>
          </div>

          <!-- Floating M3 Search Bar -->
          <div class="m3-search-anchor">
            <div class="m3-search-bar">
              <svg class="m3-icon" style="color:var(--md-sys-color-on-surface-variant);" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>
              <input type="text" id="searchInput" class="m3-search-input" placeholder="Film, dizi veya anime ara (örn: Solo Leveling, Inception, Breaking Bad)..." autocomplete="off">
              <button class="m3-search-clear" id="searchClearBtn" onclick="clearSearch()" title="Temizle" aria-label="Clear search">
                <svg class="m3-icon" style="width:18px;height:18px;" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
              </button>
              <span class="atlas-kbd-group" aria-hidden="true">
                <kbd class="atlas-kbd" id="kbdModKey">Ctrl</kbd>
                <kbd class="atlas-kbd">K</kbd>
              </span>
            </div>

            <!-- Category Filter Chips -->
            <div class="m3-chips-row">
              <button class="m3-filter-chip active m3-ripple-container" onclick="filterSearchResults('all', this)">
                <svg class="m3-icon m3-chip-check" viewBox="0 0 24 24"><path d="M9 16.17L4.83 12l-1.42 1.41L9 19 21 7l-1.41-1.41z"/></svg>
                <span data-tr="Tümü" data-en="All">Tümü</span>
              </button>
              <button class="m3-filter-chip m3-ripple-container" onclick="filterSearchResults('movie', this)">
                <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M18 4l2 4h-3l-2-4h-2l2 4h-3l-2-4H8l2 4H7L5 4H4c-1.1 0-1.99.9-1.99 2L2 18c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V4h-4z"/></svg>
                <span data-tr="Filmler" data-en="Movies">Filmler</span>
              </button>
              <button class="m3-filter-chip m3-ripple-container" onclick="filterSearchResults('series', this)">
                <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M21 3H3c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h5v2h8v-2h5c1.1 0 1.99-.9 1.99-2L23 5c0-1.1-.9-2-2-2zm0 14H3V5h18v12z"/></svg>
                <span data-tr="Diziler" data-en="Series">Diziler</span>
              </button>
              <button class="m3-filter-chip m3-ripple-container" onclick="filterSearchResults('anime', this)">
                <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M12 2l2.4 7.4H22l-6.2 4.5 2.4 7.4L12 16.8l-6.2 4.5 2.4-7.4L2 9.4h7.6L12 2z"/></svg>
                <span data-tr="Animeler" data-en="Anime">Animeler</span>
              </button>
            </div>
          </div>

          <div class="atlas-streaming-cta" role="group" aria-labelledby="streamingServicesCtaTitle">
            <span class="atlas-streaming-cta-icon" aria-hidden="true">
              <svg viewBox="0 0 24 24"><path d="M4 5.5A2.5 2.5 0 0 1 6.5 3h11A2.5 2.5 0 0 1 20 5.5v7a2.5 2.5 0 0 1-2.5 2.5H13v2h3v2H8v-2h3v-2H6.5A2.5 2.5 0 0 1 4 12.5v-7ZM6.5 5a.5.5 0 0 0-.5.5v7a.5.5 0 0 0 .5.5h11a.5.5 0 0 0 .5-.5v-7a.5.5 0 0 0-.5-.5h-11ZM10 7l5 2.5-5 2.5V7Z"/></svg>
            </span>
            <div class="atlas-streaming-cta-copy">
              <h2 class="atlas-streaming-cta-title" id="streamingServicesCtaTitle"><span data-tr="Yayın Servisleri" data-en="Streaming Services">Yayın Servisleri</span></h2>
              <p class="atlas-streaming-cta-desc" data-tr="Movie of the Night kataloğundaki servis ve filmleri keşfedin." data-en="Browse services and movies from the Movie of the Night catalogue.">Movie of the Night kataloğundaki servis ve filmleri keşfedin.</p>
            </div>
            <button type="button" class="m3-pill-btn primary m3-ripple-container atlas-streaming-cta-button" onclick="openStreamingServicesPage()">
              <span data-tr="Servisleri Keşfet" data-en="Browse Services">Servisleri Keşfet</span>
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12.29 8.71 15.58 12l-3.29 3.29 1.42 1.42 4.71-4.71-4.71-4.71-1.42 1.42ZM5 11h12v2H5z"/></svg>
            </button>
          </div>

          <!-- Discover Featured Hero (visible when search input is empty) -->
          <div id="discoverHeroContainer"></div>
          <div id="watchProgressSection" class="atlas-history-strip" hidden><div class="m3-section-header"><h2 class="m3-section-title" data-tr="İzlemeye Devam Et" data-en="Continue Watching">İzlemeye Devam Et</h2><button type="button" class="m3-pill-btn" onclick="switchTab('settings')" data-tr="Geçmiş" data-en="History">Geçmiş</button></div><div id="watchProgressGrid" class="atlas-history-grid"></div></div>

          <div class="m3-section-header">
            <h2 class="m3-section-title" id="searchHeader" data-tr="Öne Çıkanlar" data-en="Trending Now">Öne Çıkanlar</h2>
            <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">
              <div class="m3-chips-row" id="discoverFeedTabs" style="margin-top:0;">
                <button class="m3-filter-chip active" data-feed="trending" onclick="selectDiscoverFeed('trending', this)">
                  <span data-tr="Trend" data-en="Trending">Trend</span>
                </button>
                <button class="m3-filter-chip" data-feed="popular_movies" onclick="selectDiscoverFeed('popular_movies', this)">
                  <span data-tr="Popüler Filmler" data-en="Top Movies">Popüler Filmler</span>
                </button>
                <button class="m3-filter-chip" data-feed="popular_series" onclick="selectDiscoverFeed('popular_series', this)">
                  <span data-tr="Popüler Diziler" data-en="Top Series">Popüler Diziler</span>
                </button>
                <button class="m3-filter-chip" data-feed="popular_anime" onclick="selectDiscoverFeed('popular_anime', this)">
                  <span data-tr="Anime" data-en="Anime">Anime</span>
                </button>
              </div>
              <span class="m3-section-subtitle" id="searchResultCount"></span>
            </div>
          </div>

          <div id="searchResults" class="m3-media-grid"></div>
          </div>

          <section id="streamingServicesPage" class="atlas-streaming-page" hidden>
            <div class="m3-section-header">
              <button type="button" class="m3-pill-btn" onclick="backToDiscoverHome()"><span aria-hidden="true">←</span><span data-tr="Keşfet'e dön" data-en="Back to Discover">Keşfet'e dön</span></button>
              <div>
                <h2 class="m3-section-title" data-tr="Yayın Servisi Seç" data-en="Choose a Streaming Service">Yayın Servisi Seç</h2>
                <div class="m3-section-subtitle" data-tr="Movie of the Night servis ve film kataloğu" data-en="Movie of the Night services and movie catalogue">Movie of the Night servis ve film kataloğu</div>
              </div>
            </div>
            <div class="m3-search-anchor" style="margin:0 0 18px;">
              <div class="m3-search-bar">
                <svg class="m3-icon" style="color:var(--md-sys-color-on-surface-variant);" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>
                <input type="search" id="streamingProviderSearch" class="m3-search-input" placeholder="Yayın servisi ara..." data-placeholder-tr="Yayın servisi ara..." data-placeholder-en="Search streaming services..." oninput="renderStreamingServiceList()">
              </div>
            </div>
            <div id="streamingServiceList" class="m3-providers-grid"></div>
          </section>

          <section id="streamingMoviesPage" class="atlas-streaming-page" hidden>
            <div class="m3-section-header">
              <button type="button" class="m3-pill-btn" onclick="backToStreamingServices()"><span aria-hidden="true">←</span><span data-tr="Servislere dön" data-en="Back to services">Servislere dön</span></button>
              <div style="display:flex;align-items:center;gap:12px;">
                <img id="streamingSelectedLogo" alt="" style="width:44px;height:44px;object-fit:contain;border-radius:10px;">
                <div>
                  <h2 class="m3-section-title" id="streamingSelectedName"></h2>
                  <div class="m3-section-subtitle" id="streamingSelectedSubtitle" data-tr="TMDB'nin bu servisle eşleştirdiği filmler" data-en="Movies TMDB associates with this service">TMDB'nin bu servisle eşleştirdiği filmler</div>
                </div>
              </div>
            </div>
            <div class="m3-search-anchor" style="margin:0 0 16px;">
              <div class="m3-search-bar">
                <svg class="m3-icon" style="color:var(--md-sys-color-on-surface-variant);" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>
                <input type="search" id="streamingMoviesSearch" class="m3-search-input" placeholder="Bu serviste ara..." data-placeholder-tr="Bu serviste ara..." data-placeholder-en="Search this service..." oninput="renderStreamingProviderMovies()">
              </div>
            </div>
            <div id="streamingMovieResults" class="m3-media-grid"></div>
            <div id="streamingMoviesMoreWrap" style="display:none;justify-content:center;margin:18px 0;">
              <button type="button" id="streamingMoviesMore" class="m3-pill-btn" onclick="loadMoreStreamingProviderMovies()"><span data-tr="Daha fazla film yükle" data-en="Load more movies">Daha fazla film yükle</span></button>
            </div>
          </section>
        </section>

        <!-- TAB 2: MY LIBRARY -->
        <section id="tab-library" class="m3-tab-pane">
          <!-- VLC & LAN Quick Connect Card -->
          <div class="m3-banner-card">
            <div class="m3-banner-header">
              <div>
                <div class="m3-banner-title">
                  <svg class="atlas-ico atlas-ico-md" style="color:var(--atlas-gold);" viewBox="0 0 24 24"><path d="M12 2L4.5 20.29l.71.71L12 18l6.79 3 .71-.71z"/></svg>
                  <span data-tr="VLC, Tablet, Telefon ve TV Erişimi" data-en="VLC, Phone, Tablet & TV Access">VLC, Tablet, Telefon ve TV Erişimi</span>
                </div>
                <div class="m3-banner-desc" data-tr="İçerikleri doğrudan VLC ile açabilir veya VLC Akışlar (Streams) sekmesine /playlist.m3u adresini ekleyebilirsiniz." data-en="Launch titles directly in VLC or paste /playlist.m3u into VLC Streams, Kodi, Infuse, or TiviMate.">
                  İçerikleri doğrudan VLC ile açabilir veya VLC Akışlar (Streams) sekmesine /playlist.m3u adresini ekleyebilirsiniz.
                </div>
              </div>
              <div class="m3-banner-actions">
                <button class="m3-pill-btn vlc m3-ripple-container" onclick="openFullPlaylistInVLC()">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M8 5v14l11-7z"/></svg>
                  <span data-tr="Tümünü VLC'de Aç" data-en="Open All in VLC">Tümünü VLC'de Aç</span>
                </button>
                <button class="m3-pill-btn primary m3-ripple-container" onclick="copyEndpointPath('/playlist.m3u', t('VLC M3U adresi kopyalandı!', 'Playlist M3U URL copied!'))">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M16 1H4c-1.1 0-2 .9-2 2v14h2V3h12V1zm3 4H8c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h11c1.1 0 2-.9 2-2V7c0-1.1-.9-2-2-2zm0 16H8V7h11v14z"/></svg>
                  <span data-tr="M3U Kopyala" data-en="Copy M3U">M3U Kopyala</span>
                </button>
                <button class="m3-pill-btn m3-ripple-container" onclick="openConnectModal()">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2zm1 15h-2v-6h2v6zm0-8h-2V7h2v2z"/></svg>
                  <span data-tr="Rehber" data-en="Guide">Rehber</span>
                </button>
              </div>
            </div>
          </div>

          <div class="m3-section-header">
            <h2 class="m3-section-title" data-tr="Kütüphanemdeki İçerikler" data-en="My Library Items">Kütüphanemdeki İçerikler</h2>
            <div class="m3-chips-row" style="margin-top:0;">
              <button class="m3-filter-chip active m3-ripple-container" onclick="filterLibrary('all', this)">
                <svg class="m3-icon m3-chip-check" viewBox="0 0 24 24"><path d="M9 16.17L4.83 12l-1.42 1.41L9 19 21 7l-1.41-1.41z"/></svg>
                <span data-tr="Tümü" data-en="All">Tümü</span>
              </button>
              <button class="m3-filter-chip m3-ripple-container" onclick="filterLibrary('movie', this)">
                <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M18 4l2 4h-3l-2-4h-2l2 4h-3l-2-4H8l2 4H7L5 4H4c-1.1 0-1.99.9-1.99 2L2 18c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V4h-4z"/></svg>
                <span data-tr="Filmler" data-en="Movies">Filmler</span>
              </button>
              <button class="m3-filter-chip m3-ripple-container" onclick="filterLibrary('series', this)">
                <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M21 3H3c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h5v2h8v-2h5c1.1 0 1.99-.9 1.99-2L23 5c0-1.1-.9-2-2-2zm0 14H3V5h18v12z"/></svg>
                <span data-tr="Diziler" data-en="Series">Diziler</span>
              </button>
              <button class="m3-filter-chip m3-ripple-container" onclick="filterLibrary('anime', this)">
                <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M12 2l2.4 7.4H22l-6.2 4.5 2.4 7.4L12 16.8l-6.2 4.5 2.4-7.4L2 9.4h7.6L12 2z"/></svg>
                <span data-tr="Animeler" data-en="Anime">Animeler</span>
              </button>
            </div>
          </div>

          <div class="m3-search-anchor atlas-library-search" style="margin:0 0 16px;">
            <div class="m3-search-bar">
              <svg class="m3-icon" style="color:var(--md-sys-color-on-surface-variant);" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 14 9.5 14 14 11.99 14 9.5 11.99 5 9.5 5z"/></svg>
              <input type="search" id="librarySearchInput" class="m3-search-input" placeholder="Kütüphanede ara..." data-placeholder-tr="Kütüphanede ara..." data-placeholder-en="Search your library..." oninput="renderLibrary()">
            </div>
          </div>
          <div id="libraryGrid" class="m3-media-grid"></div>
        </section>

        <!-- TAB 3: LIVE TV -->
        <section id="tab-live" class="m3-tab-pane">
          <div class="m3-banner-card">
            <div class="m3-banner-header">
              <div>
                <div class="m3-banner-title">
                  <svg class="atlas-ico atlas-ico-md" style="color:var(--atlas-success);" viewBox="0 0 24 24"><path d="M12 11c-1.1 0-2 .9-2 2s.9 2 2 2 2-.9 2-2-.9-2-2-2zm6 2c0-3.31-2.69-6-6-6s-6 2.69-6 6c0 2.22 1.21 4.15 3 5.19l1-1.74c-1.19-.7-2-1.97-2-3.45 0-2.21 1.79-4 4-4s4 1.79 4 4c0 1.48-.81 2.75-2 3.45l1 1.74c1.79-1.04 3-2.97 3-5.19zM12 3C6.48 3 2 7.48 2 13c0 3.7 2.01 6.92 4.99 8.65l1-1.73C5.61 18.53 4 15.96 4 13c0-4.42 3.58-8 8-8s8 3.58 8 8c0 2.96-1.61 5.53-4 6.92l1 1.73c2.99-1.73 5-4.95 5-8.65 0-5.52-4.48-10-10-10z"/></svg>
                  <span data-tr="Atlas Canlı TV ve EPG" data-en="Atlas Live TV & EPG">Atlas Canlı TV ve EPG</span>
                </div>
                <div class="m3-banner-desc" data-tr="/live.m3u ve /guide.xml.gz adreslerini VLC, Kodi, TiviMate veya IPTV oynatıcınıza ekleyebilir ya da /dav/Canli_TV/ klasöründen erişebilirsiniz." data-en="Add /live.m3u and /guide.xml.gz to VLC, Kodi, TiviMate, or any IPTV player, or browse via /dav/Canli_TV/.">
                  /live.m3u ve /guide.xml.gz adreslerini VLC, Kodi, TiviMate veya IPTV oynatıcınıza ekleyebilir ya da /dav/Canli_TV/ klasöründen erişebilirsiniz.
                </div>
              </div>
              <div class="m3-banner-actions">
                <button class="m3-pill-btn vlc m3-ripple-container" onclick="openLivePlaylistInVLC()">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M8 5v14l11-7z"/></svg>
                  <span data-tr="VLC'de Aç" data-en="Open in VLC">VLC'de Aç</span>
                </button>
                <button class="m3-pill-btn primary m3-ripple-container" onclick="copyEndpointPath('/live.m3u', t('Canlı TV M3U adresi kopyalandı!', 'Live TV M3U URL copied!'))">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M16 1H4c-1.1 0-2 .9-2 2v14h2V3h12V1zm3 4H8c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h11c1.1 0 2-.9 2-2V7c0-1.1-.9-2-2-2zm0 16H8V7h11v14z"/></svg>
                  <span>/live.m3u</span>
                </button>
                <button class="m3-pill-btn m3-ripple-container" onclick="copyEndpointPath('/guide.xml.gz', t('EPG XMLTV adresi kopyalandı!', 'EPG XMLTV URL copied!'))">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M19 3h-1V1h-2v2H8V1H6v2H5c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h14c1.1 0 2-.9 2-2V5c0-1.1-.9-2-2-2zm0 16H5V8h14v11z"/></svg>
                  <span>/guide.xml.gz</span>
                </button>
                <a class="m3-pill-btn m3-ripple-container" href="/live.m3u?download=1" style="text-decoration:none;">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M19 9h-4V3H9v6H5l7 7 7-7zM5 18v2h14v-2H5z"/></svg>
                  <span data-tr="M3U İndir" data-en="Download M3U">M3U İndir</span>
                </a>
                <button class="m3-pill-btn m3-ripple-container" onclick="openExtraSourcesModal()">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M19.14 12.94c.04-.3.06-.61.06-.94 0-.32-.02-.64-.07-.94l2.03-1.58a.49.49 0 0 0 .12-.61l-1.92-3.32a.49.49 0 0 0-.59-.22l-2.39.96c-.5-.38-1.03-.7-1.62-.94l-.36-2.54a.484.484 0 0 0-.48-.41h-3.84c-.24 0-.43.17-.47.41l-.36 2.54c-.59.24-1.13.57-1.62.94l-2.39-.96a.49.49 0 0 0-.59.22L2.74 8.87c-.12.21-.08.47.12.61l2.03 1.58c-.05.3-.09.63-.09.94s.02.64.07.94l-2.03 1.58a.49.49 0 0 0-.12.61l1.92 3.32c.12.22.37.29.59.22l2.39-.96c.5.38 1.03.7 1.62.94l.36 2.54c.05.24.24.41.48.41h3.84c.24 0 .44-.17.47-.41l.36-2.54c.59-.24 1.13-.56 1.62-.94l2.39.96c.22.08.47 0 .59-.22l1.92-3.32c.12-.22.07-.47-.12-.61l-2.01-1.58zM12 15.6c-1.98 0-3.6-1.62-3.6-3.6s1.62-3.6 3.6-3.6 3.6 1.62 3.6 3.6-1.62 3.6-3.6 3.6z"/></svg>
                  <span data-tr="Akış Listeleri" data-en="Playlists & EPG">Akış Listeleri</span>
                </button>
                <button class="m3-pill-btn m3-ripple-container" id="liveHealthCheckBtn" onclick="triggerLiveHealthCheck()">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M19 3H5c-1.1 0-1.99.9-1.99 2L3 19c0 1.1.9 2 2 2h14c1.1 0 2-.9 2-2V5c0-1.1-.9-2-2-2zm-1 11h-4v4h-4v-4H6v-4h4V6h4v4h4v4z"/></svg>
                  <span data-tr="Sağlık Kontrolü" data-en="Health Check">Sağlık Kontrolü</span>
                </button>
              </div>
            </div>
            <div class="atlas-summary-bar" id="liveSummaryBar" style="display:none;"></div>
          </div>

          <div class="m3-search-anchor" style="margin-top:0;">
            <div class="m3-search-bar">
              <svg class="m3-icon" style="color:var(--md-sys-color-on-surface-variant);" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>
              <input type="text" id="liveSearchInput" class="m3-search-input" placeholder="Kanal ara (örn: TRT 1, BNT 1, NTV, Spor)..." oninput="onLiveSearchInput()">
              <button class="m3-search-clear" id="liveSearchClearBtn" onclick="clearLiveSearch()" title="Temizle" aria-label="Clear channel search">
                <svg class="m3-icon" style="width:18px;height:18px;" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
              </button>
            </div>
            <div class="m3-chips-row" id="liveGroupChips"></div>
          </div>

          <div class="m3-section-header">
            <h2 class="m3-section-title" data-tr="Canlı TV Kanalları" data-en="Live TV Channels">Canlı TV Kanalları</h2>
            <span class="m3-section-subtitle" id="liveChannelCount" data-tr="Yükleniyor..." data-en="Loading...">Yükleniyor...</span>
          </div>

          <div id="liveChannelsGrid" class="m3-live-grid"></div>
        </section>

        <!-- TAB 4: LOCAL MEDIA & INTERNET RADIO -->
        <section id="tab-media" class="m3-tab-pane">
          <div class="m3-banner-card" style="margin-bottom:16px;">
            <div class="m3-banner-header">
              <div>
                <div class="m3-banner-title">
                  <svg class="atlas-ico atlas-ico-md" style="color:var(--atlas-accent,#f59879);" viewBox="0 0 24 24"><path d="M12 3v10.55c-.59-.34-1.27-.55-2-.55-2.21 0-4 1.79-4 4s1.79 4 4 4 4-1.79 4-4V7h4V3h-6z"/></svg>
                  <span data-tr="Müzik (reklamsız)" data-en="Music (ad-free)">Müzik (reklamsız)</span>
                </div>
                <div class="m3-banner-desc" data-tr="YouTube'dan şarkı arayın ve bu sunucu üzerinden ses olarak dinleyin." data-en="Search YouTube and play it as audio through this server.">
                  YouTube'dan şarkı arayın ve bu sunucu üzerinden ses olarak dinleyin.
                </div>
              </div>
            </div>
            <div style="display:flex;gap:8px;flex-wrap:wrap;margin-top:14px;">
              <input id="musicQuery" type="search" class="m3-text-field-input" style="flex:1;min-width:200px;height:40px;padding:0 12px;"
                     placeholder="Şarkı veya sanatçı ara…"
                     onkeydown="if(event.key==='Enter'){event.preventDefault();musicSearch();}">
              <button class="m3-pill-btn primary m3-ripple-container" onclick="musicSearch()" id="musicSearchBtn">
                <span data-tr="Ara" data-en="Search">Ara</span>
              </button>
            </div>
            <div id="musicStatus" style="margin-top:10px;font-size:12px;opacity:0.75;display:none;"></div>
            <div id="musicResults" style="margin-top:12px;display:flex;flex-direction:column;gap:8px;"></div>
            <div id="musicPlayerBar" style="display:none;margin-top:14px;padding:12px;border-radius:12px;background:var(--md-sys-color-surface-container-high);align-items:center;gap:12px;">
              <img id="musicArt" alt="" style="width:48px;height:48px;border-radius:8px;object-fit:cover;background:#222;">
              <div style="min-width:0;flex:1;">
                <div id="musicTitle" style="font-size:13px;font-weight:600;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;"></div>
                <div id="musicAuthor" style="font-size:11px;opacity:0.7;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;"></div>
              </div>
              <audio id="musicAudio" controls preload="none" style="max-width:320px;height:36px;"></audio>
            </div>
          </div>
          <div class="m3-banner-card">
            <div class="m3-banner-header">
              <div>
                <div class="m3-banner-title">
                  <svg class="atlas-ico atlas-ico-md" style="color:var(--atlas-sky);" viewBox="0 0 24 24"><path d="M12 3v10.55c-.59-.34-1.27-.55-2-.55-2.21 0-4 1.79-4 4s1.79 4 4 4 4-1.79 4-4V7h4V3h-6z"/></svg>
                  <span data-tr="Yerel Medya ve İnternet Radyosu" data-en="Local Media & Internet Radio">Yerel Medya ve İnternet Radyosu</span>
                </div>
                <div class="m3-banner-desc" data-tr="Ses ve video dosyalarınızı HTTP Range desteğiyle yayınlayın veya resmi HTTPS radyo istasyonlarını sekmeler arası kesintisiz dinleyin." data-en="Stream local audio and video with full HTTP Range seeking, or listen to public HTTPS radio stations continuously across tabs.">
                  Ses ve video dosyalarınızı HTTP Range desteğiyle yayınlayın veya resmi HTTPS radyo istasyonlarını sekmeler arası kesintisiz dinleyin.
                </div>
              </div>
              <div class="m3-banner-actions">
                <button class="m3-pill-btn primary m3-ripple-container" onclick="copyEndpointPath('/radio.m3u', t('Radyo M3U adresi kopyalandı!', 'Radio M3U URL copied!'))">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M16 1H4c-1.1 0-2 .9-2 2v14h2V3h12V1zm3 4H8c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h11c1.1 0 2-.9 2-2V7c0-1.1-.9-2-2-2zm0 16H8V7h11v14z"/></svg>
                  <span>/radio.m3u</span>
                </button>
                <button class="m3-pill-btn m3-ripple-container" onclick="copyEndpointPath('/media.m3u', t('Medya M3U adresi kopyalandı!', 'Media M3U URL copied!'))">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M16 1H4c-1.1 0-2 .9-2 2v14h2V3h12V1zm3 4H8c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h11c1.1 0 2-.9 2-2V7c0-1.1-.9-2-2-2zm0 16H8V7h11v14z"/></svg>
                  <span>/media.m3u</span>
                </button>
                <a class="m3-pill-btn m3-ripple-container" href="/radio.m3u?download=1" style="text-decoration:none;">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M19 9h-4V3H9v6H5l7 7 7-7zM5 18v2h14v-2H5z"/></svg>
                  <span data-tr="Radyo M3U" data-en="Radio M3U">Radyo M3U</span>
                </a>
                <a class="m3-pill-btn m3-ripple-container" href="/media.m3u?download=1" style="text-decoration:none;">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M19 9h-4V3H9v6H5l7 7 7-7zM5 18v2h14v-2H5z"/></svg>
                  <span data-tr="Medya M3U" data-en="Media M3U">Medya M3U</span>
                </a>
              </div>
            </div>
          </div>

          <div class="atlas-toolbar">
            <div class="atlas-seg-bar" role="tablist">
              <button class="atlas-seg-btn active" id="mrTabRadio" role="tab" onclick="switchMediaRadioTab('radio')">
                <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M3.24 6.15C2.51 6.43 2 7.17 2 8v12a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2V8c0-1.11-.89-2-2-2H8.3l8.26-3.34L15.88 1 3.24 6.15zM7 20c-1.66 0-3-1.34-3-3s1.34-3 3-3 3 1.34 3 3-1.34 3-3 3zm13-8h-2v-2h-2v2H4V8h16v4z"/></svg>
                <span data-tr="İnternet Radyosu" data-en="Internet Radio">İnternet Radyosu</span>
                <span class="atlas-seg-count" id="mrRadioCountBadge">0</span>
              </button>
              <button class="atlas-seg-btn" id="mrTabMedia" role="tab" onclick="switchMediaRadioTab('media')">
                <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M12 1c-4.97 0-9 4.03-9 9v7c0 1.66 1.34 3 3 3h3v-8H5v-2c0-3.87 3.13-7 7-7s7 3.13 7 7v2h-4v8h3c1.66 0 3-1.34 3-3v-7c0-4.97-4.03-9-9-9z"/></svg>
                <span data-tr="Yerel Medya" data-en="Local Media">Yerel Medya</span>
                <span class="atlas-seg-count" id="mrMediaCountBadge">0</span>
              </button>
            </div>
            <span id="mrMediaStats" style="font-size:12px;color:var(--md-sys-color-on-surface-variant);font-variant-numeric:tabular-nums;"></span>
          </div>

          <!-- Inline Video Stage (only shown when playing a local video file) -->
          <div class="atlas-video-stage" id="mrVideoStage">
            <div style="display:flex;align-items:center;justify-content:space-between;gap:10px;margin-bottom:10px;">
              <div style="display:flex;align-items:center;gap:8px;min-width:0;">
                <svg class="atlas-ico atlas-ico-sm" style="color:var(--md-sys-color-primary);" viewBox="0 0 24 24"><path d="M18 4l2 4h-3l-2-4h-2l2 4h-3l-2-4H8l2 4H7L5 4H4c-1.1 0-1.99.9-1.99 2L2 18c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V4h-4z"/></svg>
                <span id="mrVideoTitle" style="font-size:13.5px;font-weight:700;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;"></span>
              </div>
              <button class="m3-pill-btn" style="height:32px;padding:0 12px;font-size:12px;" onclick="closeLocalVideoStage()">
                <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
                <span data-tr="Kapat" data-en="Close">Kapat</span>
              </button>
            </div>
            <video id="mrVideoEl" controls playsinline></video>
          </div>

          <!-- Internet Radio Sub-Pane -->
          <div id="mrPaneRadio">
            <div class="atlas-form-card">
              <div style="font-size:12.5px;font-weight:700;color:var(--md-sys-color-on-surface);margin-bottom:10px;" data-tr="Özel Radyo İstasyonu Ekle" data-en="Add Custom Radio Station">Özel Radyo İstasyonu Ekle</div>
              <div style="display:flex;gap:8px;flex-wrap:wrap;">
                <input type="text" id="mrRadioName" class="m3-text-field-input" placeholder="İstasyon adı" style="flex:1;min-width:140px;height:40px;padding:0 12px;">
                <input type="url" id="mrRadioUrl" class="m3-text-field-input" placeholder="https://.../stream.mp3 veya .m3u8" style="flex:2;min-width:210px;height:40px;padding:0 12px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:12.5px;">
                <input type="text" id="mrRadioGenre" class="m3-text-field-input" placeholder="Tür (örn: Jazz)" style="width:130px;height:40px;padding:0 12px;">
                <button class="m3-pill-btn primary m3-ripple-container" onclick="addWebRadioStation()" style="height:40px;padding:0 16px;">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M19 13h-6v6h-2v-6H5v-2h6V5h2v6h6v2z"/></svg>
                  <span data-tr="Ekle" data-en="Add">Ekle</span>
                </button>
              </div>
            </div>

            <div class="m3-search-anchor" style="margin-top:0;margin-bottom:16px;">
              <div class="m3-search-bar">
                <svg class="m3-icon" style="color:var(--md-sys-color-on-surface-variant);" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>
                <input type="text" id="mrRadioSearch" class="m3-search-input" placeholder="Radyo istasyonu veya tür ara..." oninput="renderWebRadioList()">
              </div>
              <div class="m3-chips-row" id="mrRadioGenreChips"></div>
            </div>

            <div id="mrRadioCatalogBar" style="display:flex;flex-wrap:wrap;gap:8px;align-items:center;margin-bottom:14px;">
              <input type="text" id="mrRadioCatalogCountry" class="m3-text-field-input" placeholder="TR / DE / US / ALL" maxlength="5" style="width:120px;height:38px;padding:0 12px;text-transform:uppercase;">
              <button class="m3-pill-btn m3-ripple-container" onclick="applyWebRadioCountry()" style="height:38px;padding:0 14px;">
                <span data-tr="Ülke Uygula" data-en="Apply Country">Ülke Uygula</span>
              </button>
              <button class="m3-pill-btn m3-ripple-container" onclick="refreshWebRadioCatalog()" style="height:38px;padding:0 14px;">
                <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M17.65 6.35A7.958 7.958 0 0 0 12 4c-4.42 0-7.99 3.58-7.99 8s3.57 8 7.99 8c3.73 0 6.84-2.55 7.73-6h-2.08A5.99 5.99 0 0 1 12 18c-3.31 0-6-2.69-6-6s2.69-6 6-6c1.66 0 3.14.69 4.22 1.78L13 11h7V4l-2.35 2.35z"/></svg>
                <span data-tr="Kataloğu Yenile" data-en="Refresh Catalog">Kataloğu Yenile</span>
              </button>
              <span id="mrRadioCatalogMeta" style="font-size:11.5px;color:var(--md-sys-color-on-surface-variant);"></span>
            </div>

            <div id="mrRadioList" class="atlas-radio-grid"></div>

            <div style="margin-top:18px;">
              <div style="font-size:12.5px;font-weight:700;color:var(--md-sys-color-on-surface);margin-bottom:8px;" data-tr="Dizinden İstasyon Keşfet" data-en="Discover Stations from the Directory">Dizinden İstasyon Keşfet</div>
              <div style="display:flex;gap:8px;flex-wrap:wrap;margin-bottom:10px;">
                <input type="text" id="mrRadioDiscoverQuery" class="m3-text-field-input" placeholder="jazz, haber, rock…" style="flex:1;min-width:180px;height:38px;padding:0 12px;">
                <input type="text" id="mrRadioDiscoverCountry" class="m3-text-field-input" placeholder="ALL" maxlength="5" style="width:100px;height:38px;padding:0 12px;text-transform:uppercase;">
                <button class="m3-pill-btn primary m3-ripple-container" onclick="searchWebRadioDirectory()" style="height:38px;padding:0 16px;">
                  <span data-tr="Ara" data-en="Search">Ara</span>
                </button>
              </div>
              <div id="mrRadioDiscoverList" class="atlas-radio-grid"></div>
            </div>
          </div>

          <!-- Local Media Sub-Pane -->
          <div id="mrPaneMedia" style="display:none;">
            <div class="atlas-dropzone" id="mrDropzone">
              <div style="display:flex;align-items:center;gap:14px;min-width:0;flex:1;">
                <div class="atlas-stat-icon media" style="width:44px;height:44px;">
                  <svg class="atlas-ico atlas-ico-lg" viewBox="0 0 24 24"><path d="M9 16h6v-6h4l-7-7-7 7h4zm-4 2h14v2H5z"/></svg>
                </div>
                <div style="min-width:0;">
                  <div style="font-size:14px;font-weight:700;color:var(--md-sys-color-on-surface);" data-tr="Dosyaları buraya sürükleyin veya seçin" data-en="Drag and drop media files here, or browse">Dosyaları buraya sürükleyin veya seçin</div>
                  <div style="font-size:12px;color:var(--md-sys-color-on-surface-variant);margin-top:2px;" data-tr="MP3, FLAC, M4A, AAC, OGG, OPUS, WAV, MP4, MKV, WEBM, MOV, AVI, TS (en fazla 512 MB)" data-en="MP3, FLAC, M4A, AAC, OGG, OPUS, WAV, MP4, MKV, WEBM, MOV, AVI, TS (up to 512 MB)">MP3, FLAC, M4A, AAC, OGG, OPUS, WAV, MP4, MKV, WEBM, MOV, AVI, TS (en fazla 512 MB)</div>
                </div>
              </div>
              <div style="display:flex;gap:8px;flex-wrap:wrap;">
                <label class="m3-pill-btn primary m3-ripple-container" style="cursor:pointer;">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M9 16h6v-6h4l-7-7-7 7h4zm-4 2h14v2H5z"/></svg>
                  <span data-tr="Dosya Yükle" data-en="Upload Files">Dosya Yükle</span>
                  <input type="file" id="mrUploadInput" multiple accept=".mp3,.flac,.m4a,.aac,.ogg,.opus,.wav,.weba,.mp4,.m4v,.mkv,.webm,.mov,.avi,.ts" onchange="uploadWebMediaFiles(this.files); this.value='';" style="display:none;">
                </label>
                <button class="m3-pill-btn m3-ripple-container" onclick="loadWebLocalMedia()">
                  <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M17.65 6.35A7.958 7.958 0 0 0 12 4c-4.42 0-7.99 3.58-7.99 8s3.57 8 7.99 8c3.73 0 6.84-2.55 7.73-6h-2.08A5.99 5.99 0 0 1 12 18c-3.31 0-6-2.69-6-6s2.69-6 6-6c1.66 0 3.14.69 4.22 1.78L13 11h7V4l-2.35 2.35z"/></svg>
                  <span data-tr="Yenile" data-en="Refresh">Yenile</span>
                </button>
              </div>
              <div class="atlas-progress-wrap" id="mrUploadProgress">
                <div style="display:flex;justify-content:space-between;font-size:11.5px;color:var(--md-sys-color-on-surface-variant);">
                  <span id="mrUploadLabel"></span>
                  <span id="mrUploadPct" style="font-variant-numeric:tabular-nums;font-weight:700;">0%</span>
                </div>
                <div class="atlas-progress-track"><div class="atlas-progress-fill" id="mrUploadBar"></div></div>
              </div>
            </div>

            <div class="atlas-toolbar" style="margin-bottom:12px;">
              <div class="m3-search-bar" style="flex:1;min-width:220px;margin-bottom:0;height:44px;">
                <svg class="m3-icon" style="color:var(--md-sys-color-on-surface-variant);" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>
                <input type="text" id="mrMediaSearch" class="m3-search-input" placeholder="Dosya veya klasör ara..." oninput="renderWebLocalMediaList()">
              </div>
              <div class="m3-chips-row" style="margin-top:0;">
                <button class="m3-filter-chip active" data-mkind="all" onclick="setMediaKindFilter('all', this)"><span data-tr="Tümü" data-en="All">Tümü</span></button>
                <button class="m3-filter-chip" data-mkind="audio" onclick="setMediaKindFilter('audio', this)"><span data-tr="Ses" data-en="Audio">Ses</span></button>
                <button class="m3-filter-chip" data-mkind="video" onclick="setMediaKindFilter('video', this)"><span data-tr="Video" data-en="Video">Video</span></button>
              </div>
              <select id="mrMediaSort" class="m3-card-select" style="width:auto;min-width:132px;height:38px;padding:0 10px;" onchange="renderWebLocalMediaList()">
                <option value="name" data-tr="Ada göre (A-Z)" data-en="Name (A-Z)">Ada göre (A-Z)</option>
                <option value="size" data-tr="En büyük" data-en="Largest">En büyük</option>
                <option value="date" data-tr="En yeni" data-en="Newest">En yeni</option>
              </select>
            </div>

            <div id="mrMediaList" class="atlas-media-list"></div>
          </div>
        </section>

        <!-- SETTINGS -->
        <section id="tab-settings" class="m3-tab-pane">
          <div class="m3-section-header"><div><h2 class="m3-section-title" data-tr="Ayarlar" data-en="Settings">Ayarlar</h2><div class="m3-section-subtitle" data-tr="Hesap, görünüm, sağlayıcılar, akış ve yönetim ayarlarınızı yönetin." data-en="Manage your account, appearance, providers, streams, and admin settings.">Hesap, görünüm, sağlayıcılar, akış ve yönetim ayarlarınızı yönetin.</div></div></div>
          <div class="atlas-settings-grid">
            <section class="atlas-settings-card"><h3 data-tr="Hesap ve güvenlik" data-en="Account & security">Hesap ve güvenlik</h3><p id="settingsAccountSummary">—</p><div id="settingsAccountActions" style="display:flex;gap:8px;flex-wrap:wrap;margin-bottom:14px;"></div><div class="atlas-setting-row" style="display:block;"><div style="font-size:13px;font-weight:600;margin-bottom:8px;" data-tr="Yönetici API anahtarı" data-en="Admin API token">Yönetici API anahtarı</div><div style="font-size:11px;color:var(--md-sys-color-on-surface-variant);margin:-2px 0 8px;" data-tr="PC başlatıcısındaki Güvenlik ayarlarından oluşturduğunuz jetonu buraya yapıştırın." data-en="Paste the token generated in the PC Launcher's Security settings here.">PC başlatıcısındaki Güvenlik ayarlarından oluşturduğunuz jetonu buraya yapıştırın.</div><div style="display:flex;gap:8px;flex-wrap:wrap;"><input type="password" id="settingsAdminTokenInput" placeholder="X-Atlas-Token" autocomplete="off" onkeydown="if(event.key==='Enter'){event.preventDefault();saveAtlasAdminToken('settingsAdminTokenInput');}" style="flex:1;min-width:180px;padding:9px 11px;border-radius:9px;border:1px solid var(--md-sys-color-outline-variant);background:var(--md-sys-color-surface-container-high);color:var(--md-sys-color-on-surface);font:12px ui-monospace,SFMono-Regular,Menlo,monospace;"><button class="m3-pill-btn" type="button" onclick="saveAtlasAdminToken('settingsAdminTokenInput')" data-tr="Kaydet" data-en="Save">Kaydet</button></div><div id="settingsAdminTokenState" style="margin-top:5px;font-size:11px;color:var(--md-sys-color-on-surface-variant);"></div></div><div class="atlas-setting-row" style="display:block;"><div style="font-size:13px;font-weight:600;margin-bottom:8px;" data-tr="Movie of the Night API anahtarı" data-en="Movie of the Night API key">Movie of the Night API anahtarı</div><div style="display:flex;gap:8px;flex-wrap:wrap;"><input type="password" id="settingsMovieOfTheNightApiKeyInput" placeholder="API key" autocomplete="new-password" onkeydown="if(event.key==='Enter'){event.preventDefault();saveMovieOfTheNightApiKey('settingsMovieOfTheNightApiKeyInput');}" style="flex:1;min-width:180px;padding:9px 11px;border-radius:9px;border:1px solid var(--md-sys-color-outline-variant);background:var(--md-sys-color-surface-container-high);color:var(--md-sys-color-on-surface);font:12px ui-monospace,SFMono-Regular,Menlo,monospace;"><button class="m3-pill-btn" type="button" onclick="saveMovieOfTheNightApiKey('settingsMovieOfTheNightApiKeyInput')" data-tr="Kaydet" data-en="Save">Kaydet</button><button class="m3-pill-btn" type="button" onclick="clearMovieOfTheNightApiKey()" data-tr="Sil" data-en="Clear">Sil</button></div><div style="font-size:11px;color:var(--md-sys-color-on-surface-variant);margin-top:6px;" data-tr="Movie of the Night Developers veya RapidAPI anahtarı kabul edilir." data-en="Movie of the Night Developers or RapidAPI keys are supported.">Movie of the Night Developers veya RapidAPI anahtarı kabul edilir.</div><div id="settingsMovieOfTheNightApiKeyState" style="margin-top:5px;font-size:11px;color:var(--md-sys-color-on-surface-variant);"></div></div></section>
            <section class="atlas-settings-card"><h3 data-tr="Görünüm" data-en="Appearance">Görünüm</h3><p data-tr="Tema, vurgu rengi ve dil tercihleri." data-en="Theme, accent color, and language.">Tema, vurgu rengi ve dil tercihleri.</p><div class="atlas-setting-row"><span data-tr="Tema" data-en="Theme">Tema</span><div class="atlas-ap-row"><button class="atlas-ap-chip" id="settingsThemeDark" onclick="setWebUIPref('theme','dark')" data-tr="Koyu" data-en="Dark">Koyu</button><button class="atlas-ap-chip" id="settingsThemeLight" onclick="setWebUIPref('theme','light')" data-tr="Açık" data-en="Light">Açık</button></div></div><div class="atlas-setting-row"><span data-tr="Vurgu" data-en="Accent">Vurgu</span><div class="atlas-ap-row"><button class="atlas-swatch-btn" id="settingsAccentCoral" style="background:#F59879" title="Coral" aria-label="Coral" onclick="setWebUIPref('palette','coral')"></button><button class="atlas-swatch-btn" id="settingsAccentOcean" style="background:#73B7FF" title="Ocean" aria-label="Ocean" onclick="setWebUIPref('palette','ocean')"></button><button class="atlas-swatch-btn" id="settingsAccentForest" style="background:#72D6A0" title="Forest" aria-label="Forest" onclick="setWebUIPref('palette','forest')"></button><button class="atlas-swatch-btn" id="settingsAccentViolet" style="background:#C2A0FF" title="Violet" aria-label="Violet" onclick="setWebUIPref('palette','violet')"></button></div></div><div class="atlas-setting-row"><span data-tr="Dil" data-en="Language">Dil</span><div class="atlas-ap-row"><button class="atlas-ap-chip" id="settingsLangTr" onclick="setWebUIPref('lang','tr')">Türkçe</button><button class="atlas-ap-chip" id="settingsLangEn" onclick="setWebUIPref('lang','en')">English</button></div></div><div style="margin-top:12px;"><button class="atlas-ap-sync" id="settingsSyncAppearanceBtn" type="button" onclick="syncWebUIPrefsFromServer()"><span data-tr="Uygulama temasıyla eşitle" data-en="Sync with Android app">Uygulama temasıyla eşitle</span></button></div></section>
            <section class="atlas-settings-card"><h3 data-tr="Kişiselleştirme" data-en="Personalization">Kişiselleştirme</h3><p data-tr="Bu tercihler yalnızca bu tarayıcıda saklanır." data-en="These preferences are stored in this browser only.">Bu tercihler yalnızca bu tarayıcıda saklanır.</p><div class="atlas-setting-row"><span data-tr="Daha kompakt içerik kartları" data-en="Compact content cards">Daha kompakt içerik kartları</span><input class="atlas-setting-switch" type="checkbox" id="prefCompactCards" onchange="setLocalCustomization('compact',this.checked)"></div><div class="atlas-setting-row"><span data-tr="Hareket azaltma" data-en="Reduce motion">Hareket azaltma</span><input class="atlas-setting-switch" type="checkbox" id="prefReduceMotion" onchange="setLocalCustomization('reduce_motion',this.checked)"></div><div class="atlas-setting-row"><span data-tr="Oynatıcıyı otomatik başlat" data-en="Autoplay when ready">Oynatıcıyı otomatik başlat</span><input class="atlas-setting-switch" type="checkbox" id="prefAutoplay" onchange="setLocalCustomization('autoplay',this.checked)"></div><div class="atlas-setting-row"><span data-tr="İzleme geçmişini temizle" data-en="Clear watch history">İzleme geçmişini temizle</span><button class="m3-pill-btn" type="button" onclick="clearWatchHistory()" data-tr="Temizle" data-en="Clear">Temizle</button></div></section>
            <section class="atlas-settings-card"><h3 data-tr="İzlemeye devam et" data-en="Continue watching">İzlemeye devam et</h3><p data-tr="Son izledikleriniz ve kaldığınız yerler." data-en="Recently watched titles and your saved progress.">Son izledikleriniz ve kaldığınız yerler.</p><div id="settingsWatchHistory" class="atlas-history-grid"></div></section>
          </div>
          <section class="atlas-settings-card" style="margin-top:18px;">
            <h3 data-tr="Akış ve yönetici ayarları" data-en="Streams & admin settings">Akış ve yönetici ayarları</h3>
            <p data-tr="Özel M3U kaynaklarını ve dosyalarını, yerleşik listeleri, otomatik yenilemeyi, EPG kaynaklarını, kanal temizliğini ve yedekleme işlemlerini yönetin." data-en="Manage custom M3U sources and uploads, built-in playlists, auto-refresh, EPG sources, channel cleanup, and backups.">Özel M3U kaynaklarını ve dosyalarını, yerleşik listeleri, otomatik yenilemeyi, EPG kaynaklarını, kanal temizliğini ve yedekleme işlemlerini yönetin.</p>
            <div style="display:flex;gap:8px;flex-wrap:wrap;">
              <button class="m3-pill-btn primary" type="button" onclick="openExtraSourcesModal()" data-tr="M3U, EPG ve yedekleme ayarları" data-en="M3U, EPG & backup settings">M3U, EPG ve yedekleme ayarları</button>
              <button class="m3-pill-btn" type="button" onclick="triggerLiveHealthCheck()" data-tr="Kanal sağlık kontrolünü başlat" data-en="Run channel health check">Kanal sağlık kontrolünü başlat</button>
            </div>
          </section>
          <section class="atlas-settings-provider-section" style="margin-top:30px;">
            <div class="m3-section-header">
              <div>
                <h2 class="m3-section-title" id="providersHeading" data-tr="Sağlayıcılar" data-en="Providers">Sağlayıcılar</h2>
                <div class="m3-section-subtitle" data-tr="Atlas akıllı sağlayıcı motorları" data-en="Atlas smart provider engines">Atlas akıllı sağlayıcı motorları</div>
              </div>
            </div>
            <div class="m3-search-anchor" style="margin-top:0;margin-bottom:18px;">
              <div class="m3-search-bar">
                <svg class="m3-icon" style="color:var(--md-sys-color-on-surface-variant);" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>
                <input type="text" id="providerSearchInput" class="m3-search-input" placeholder="Sağlayıcı veya alan adı ara..." oninput="renderProvidersGrid()">
              </div>
              <div class="m3-chips-row" id="providerCatChips"></div>
            </div>
            <div id="providersGrid" class="m3-providers-grid"></div>
          </section>
        </section>

        <!-- ADMIN DASHBOARD (visible after a token is saved in Settings) -->
        <section id="tab-admin" class="m3-tab-pane">
          <div class="m3-section-header">
            <div>
              <h2 class="m3-section-title" data-tr="Yönetici Paneli" data-en="Admin Dashboard">Yönetici Paneli</h2>
              <div class="m3-section-subtitle" data-tr="Sunucu durumunu görüntüleyin ve yayın, EPG, radyo ve yedekleme ayarlarını yönetin." data-en="Review server health and manage streams, EPG, radio, and backups.">Sunucu durumunu görüntüleyin ve yayın, EPG, radyo ve yedekleme ayarlarını yönetin.</div>
            </div>
            <button class="m3-pill-btn" type="button" onclick="loadAdminDashboard()" data-tr="Durumu yenile" data-en="Refresh status">Durumu yenile</button>
          </div>
          <div class="atlas-admin-dashboard">
            <div id="adminDashboardStatus" class="atlas-admin-status" role="status" aria-live="polite" data-tr="Sunucu bilgileri yükleniyor…" data-en="Loading server status…">Sunucu bilgileri yükleniyor…</div>
            <div class="atlas-admin-kpis" aria-label="Server overview">
              <div class="atlas-admin-kpi"><strong id="adminKpiVersion">—</strong><span data-tr="Sunucu sürümü" data-en="Server version">Sunucu sürümü</span></div>
              <div class="atlas-admin-kpi"><strong id="adminKpiChannels">—</strong><span data-tr="Canlı TV kanalı" data-en="Live TV channels">Canlı TV kanalı</span></div>
              <div class="atlas-admin-kpi"><strong id="adminKpiRadio">—</strong><span data-tr="Etkin radyo istasyonu" data-en="Enabled radio stations">Etkin radyo istasyonu</span></div>
              <div class="atlas-admin-kpi"><strong id="adminKpiMedia">—</strong><span data-tr="Yerel medya öğesi" data-en="Local media items">Yerel medya öğesi</span></div>
              <div class="atlas-admin-kpi"><strong id="adminKpiProviders">—</strong><span data-tr="Sağlayıcı" data-en="Providers">Sağlayıcı</span></div>
              <div class="atlas-admin-kpi"><strong id="adminKpiEpg">—</strong><span data-tr="EPG program eşleşmesi" data-en="EPG programme matches">EPG program eşleşmesi</span></div>
            </div>
            <div class="atlas-admin-cards">
              <section class="atlas-admin-card">
                <h3 data-tr="Canlı TV ve EPG" data-en="Live TV & EPG">Canlı TV ve EPG</h3>
                <p data-tr="Kanal listelerini, M3U kaynaklarını ve rehber verilerini yönetin." data-en="Manage channel lists, M3U sources, and guide data.">Kanal listelerini, M3U kaynaklarını ve rehber verilerini yönetin.</p>
                <div class="atlas-admin-actions">
                  <button class="m3-pill-btn primary" type="button" onclick="openAdminSources()" data-tr="Kaynakları yönet" data-en="Manage sources">Kaynakları yönet</button>
                  <button class="m3-pill-btn" type="button" onclick="adminRefreshEpg()" data-tr="EPG'yi yenile" data-en="Refresh EPG">EPG'yi yenile</button>
                  <button class="m3-pill-btn" type="button" onclick="adminReloadChannels()" data-tr="Kanalları yenile" data-en="Reload channels">Kanalları yenile</button>
                </div>
              </section>
              <section class="atlas-admin-card">
                <h3 data-tr="Akış sağlığı" data-en="Stream health">Akış sağlığı</h3>
                <p data-tr="Erişilebilir canlı yayınları kontrol edin; sonuçlar mevcut Canlı TV sağlık görünümünde de gösterilir." data-en="Check live stream availability; results also appear in the Live TV health view.">Erişilebilir canlı yayınları kontrol edin; sonuçlar mevcut Canlı TV sağlık görünümünde de gösterilir.</p>
                <div class="atlas-admin-actions"><button class="m3-pill-btn primary" type="button" onclick="adminRunHealthCheck()" data-tr="Sağlık kontrolü başlat" data-en="Run health check">Sağlık kontrolü başlat</button><button class="m3-pill-btn" type="button" onclick="switchTab('live')" data-tr="Canlı TV'yi aç" data-en="Open Live TV">Canlı TV'yi aç</button></div>
              </section>
              <section class="atlas-admin-card">
                <h3 data-tr="Radyo ve medya" data-en="Radio & media">Radyo ve medya</h3>
                <p data-tr="İstasyonları düzenleyin veya yerel medya dosyalarını yönetin." data-en="Edit radio stations or manage local media files.">İstasyonları düzenleyin veya yerel medya dosyalarını yönetin.</p>
                <div class="atlas-admin-actions"><button class="m3-pill-btn primary" type="button" onclick="openMediaAdmin('radio')" data-tr="Radyoyu yönet" data-en="Manage radio">Radyoyu yönet</button><button class="m3-pill-btn" type="button" onclick="openMediaAdmin('media')" data-tr="Medya dosyaları" data-en="Media files">Medya dosyaları</button></div>
              </section>
              <section class="atlas-admin-card">
                <h3 data-tr="Filmler ve sağlayıcılar" data-en="Movies & providers">Filmler ve sağlayıcılar</h3>
                <p data-tr="Sağlayıcı kataloğunu gözden geçirin ve uygulama ayarlarına geçin." data-en="Review provider catalogs and open application settings.">Sağlayıcı kataloğunu gözden geçirin ve uygulama ayarlarına geçin.</p>
                <div class="atlas-admin-actions"><button class="m3-pill-btn primary" type="button" onclick="openProviderAdmin()" data-tr="Sağlayıcıları yönet" data-en="Manage providers">Sağlayıcıları yönet</button><button class="m3-pill-btn" type="button" onclick="switchTab('settings')" data-tr="Uygulama ayarları" data-en="App settings">Uygulama ayarları</button></div>
              </section>
              <section class="atlas-admin-card">
                <h3 data-tr="Yedekleme" data-en="Backups">Yedekleme</h3>
                <p data-tr="Kanal tercihlerini, kaynakları, radyo istasyonlarını ve kitaplık verilerini dışa aktarın veya mevcut yedekleme araçlarını açın." data-en="Export channel preferences, sources, radio stations, and library data, or open the existing backup tools.">Kanal tercihlerini, kaynakları, radyo istasyonlarını ve kitaplık verilerini dışa aktarın veya mevcut yedekleme araçlarını açın.</p>
                <div class="atlas-admin-actions"><button class="m3-pill-btn primary" type="button" onclick="adminDownloadBackup()" data-tr="Yedek indir" data-en="Download backup">Yedek indir</button><button class="m3-pill-btn" type="button" onclick="openAdminSources()" data-tr="Yedeği geri yükle" data-en="Restore a backup">Yedeği geri yükle</button></div>
              </section>
            </div>
          </div>
        </section>

        <!-- TAB 6: YOUTUBE -->
        <section id="tab-youtube" class="m3-tab-pane">
          <div class="atlas-yt-topbar">
            <form id="ytSearchForm" class="m3-search-anchor atlas-yt-search" onsubmit="ytSearch(event)">
            <div class="m3-search-bar">
              <svg class="m3-icon" style="color:var(--md-sys-color-on-surface-variant);" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>
              <input type="search" id="ytSearchInput" class="m3-search-input" placeholder="Search YouTube videos…" data-placeholder-tr="YouTube'da video ara…" data-placeholder-en="Search YouTube videos…" aria-label="Search YouTube">
              <button type="submit" class="m3-icon-btn" aria-label="Search"><svg class="m3-icon" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg></button>
            </div>
            </form>
            <div class="atlas-yt-profile-control">
              <button id="ytProfileAvatar" class="atlas-yt-avatar" type="button" aria-label="YouTube profiles" aria-haspopup="menu" aria-expanded="false" onclick="ytToggleProfileMenu()">D</button>
              <div id="ytProfileMenu" class="atlas-yt-profile-menu" role="menu" hidden>
                <div id="ytProfileOptions"></div>
                <button class="atlas-yt-add-profile" type="button" onclick="ytAddProfile()"><span aria-hidden="true">＋</span><span data-tr="Profil ekle" data-en="Add profile">Profil ekle</span></button>
              </div>
            </div>
          </div>

          <div class="atlas-yt-toolbar">
            <div class="m3-chips-row" id="ytViewFilters" style="margin:0;">
              <button class="m3-filter-chip active m3-ripple-container" data-yt-view="home" onclick="ytSetView('home',this)" data-tr="Ana sayfa" data-en="Home">Ana sayfa</button>
              <button class="m3-filter-chip m3-ripple-container" data-yt-view="subscriptions" onclick="ytSetView('subscriptions',this)" data-tr="Abonelikler" data-en="Subscriptions">Abonelikler</button>
              <button class="m3-filter-chip m3-ripple-container" data-yt-view="recommendations" onclick="ytSetView('recommendations',this)" data-tr="Sana özel" data-en="For you">Sana özel</button>
              <button class="m3-filter-chip m3-ripple-container" data-yt-view="watch-later" onclick="ytSetView('watch-later',this)" data-tr="Daha sonra izle" data-en="Watch later">Daha sonra izle</button>
              <button class="m3-filter-chip m3-ripple-container" data-yt-view="history" onclick="ytSetView('history',this)" data-tr="Geçmiş" data-en="History">Geçmiş</button>
            </div>
          </div>

          <div id="ytWatchPage" class="atlas-yt-watch-page" hidden>
            <div class="atlas-yt-watch-header">
              <button class="m3-pill-btn atlas-yt-back-button" type="button" onclick="ytClosePlayer()"><svg class="m3-icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M20 11H7.83l5.59-5.59L12 4l-8 8 8 8 1.41-1.41L7.83 13H20v-2z"/></svg><span data-tr="Sonuçlara dön" data-en="Back to results">Sonuçlara dön</span></button>
              <h2 id="ytPlayingTitle">YouTube</h2>
            </div>
            <div class="atlas-yt-watch-layout">
              <section class="atlas-yt-watch-main">
                <div class="atlas-yt-player-frame"><video id="ytPlayerVideo" class="atlas-yt-player-video" controls playsinline preload="metadata"></video><div id="ytPlayerStatus" role="status" class="atlas-yt-player-status" hidden></div></div>
                <div class="atlas-yt-watch-channel">
                  <span id="ytPlayingChannelAvatar" class="atlas-yt-channel-avatar" aria-hidden="true">Y</span>
                  <div class="atlas-yt-watch-channel-copy"><button id="ytPlayingChannel" class="atlas-yt-channel-link" type="button" onclick="ytOpenChannelFromVideo(ytPlayingIndex)">YouTube</button><span data-tr="Video kanalı" data-en="Video channel">Video kanalı</span></div>
                  <div class="atlas-yt-watch-actions">
                    <button class="m3-pill-btn" type="button" onclick="ytAddCurrentWatchLater()" data-tr="Daha sonra izle" data-en="Watch later">Daha sonra izle</button>
                    <button id="ytSubscribeCurrent" class="m3-pill-btn primary" type="button" onclick="ytFollowCurrentChannel()" data-tr="Abone ol" data-en="Subscribe">Abone ol</button>
                  </div>
                </div>
              </section>
              <aside class="atlas-yt-upnext"><h3 data-tr="Sıradaki videolar" data-en="Up next">Sıradaki videolar</h3><div id="ytUpNext"></div></aside>
            </div>
          </div>
          <div id="ytChannelPage" class="atlas-yt-channel-page" hidden>
            <div class="atlas-yt-channel-header">
              <button class="m3-pill-btn atlas-yt-back-button" type="button" onclick="ytCloseChannelPage()"><svg class="m3-icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M20 11H7.83l5.59-5.59L12 4l-8 8 8 8 1.41-1.41L7.83 13H20v-2z"/></svg><span data-tr="Sonuçlara dön" data-en="Back to results">Sonuçlara dön</span></button>
              <div class="atlas-yt-channel-identity"><span id="ytChannelPageAvatar" class="atlas-yt-channel-avatar">Y</span><div><h2 id="ytChannelPageName">YouTube channel</h2><div id="ytChannelPageId" class="atlas-yt-card-meta"></div></div></div>
              <button id="ytChannelSubscribe" class="m3-pill-btn primary" type="button" onclick="ytToggleChannelSubscription()" data-tr="Abone ol" data-en="Subscribe">Abone ol</button>
            </div>
            <div class="atlas-yt-channel-filters">
              <label class="m3-search-bar atlas-yt-channel-search"><svg class="m3-icon" viewBox="0 0 24 24" aria-hidden="true"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 14 9.5 14 14 11.99 14 9.5 11.99 5 9.5 5z"/></svg><input id="ytChannelSearch" class="m3-search-input" type="search" placeholder="Search this channel" data-placeholder-tr="Bu kanalda ara" data-placeholder-en="Search this channel" oninput="ytRenderChannelPage()"></label>
              <select id="ytChannelSort" class="m3-card-select" aria-label="Sort videos" onchange="ytRenderChannelPage()"><option value="newest" data-tr="En yeni" data-en="Newest">En yeni</option><option value="oldest" data-tr="En eski" data-en="Oldest">En eski</option><option value="title" data-tr="Başlık" data-en="Title">Başlık</option></select>
              <div class="m3-chips-row atlas-yt-channel-date-filters" id="ytChannelDateFilters">
                <button class="m3-filter-chip active" data-range="all" onclick="ytSetChannelRange('all',this)" data-tr="Tümü" data-en="All">Tümü</button>
                <button class="m3-filter-chip" data-range="month" onclick="ytSetChannelRange('month',this)" data-tr="Son 30 gün" data-en="Last 30 days">Son 30 gün</button>
                <button class="m3-filter-chip" data-range="year" onclick="ytSetChannelRange('year',this)" data-tr="Son yıl" data-en="Past year">Son yıl</button>
              </div>
            </div>
            <div id="ytChannelResults" class="atlas-yt-grid"></div>
            <div id="ytChannelEmpty" class="m3-empty-state" role="status" hidden><p></p></div>
          </div>
          <div id="ytResults" class="atlas-yt-grid"></div>
          <div id="ytEmpty" class="m3-empty-state" role="status"><svg class="m3-empty-icon" viewBox="0 0 24 24"><path d="M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2zm-1 15h2v-2h-2v2zm0-4h2V7h-2v6z"/></svg><p data-tr="Bir profil seçin veya YouTube'da arama yapın." data-en="Choose a profile or search YouTube.">Bir profil seçin veya YouTube'da arama yapın.</p></div>
        </section>
      </main>
    </div>

    <!-- Mobile Bottom Navigation Bar (< 840px) -->
    <nav class="m3-bottom-nav" aria-label="Mobile navigation">
      <button class="m3-bottom-item active" onclick="switchTab('search')" id="bottomTabSearch">
        <div class="m3-bottom-indicator m3-ripple-container">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>
        </div>
        <span class="m3-bottom-label" data-tr="Keşfet" data-en="Discover">Keşfet</span>
      </button>

      <button class="m3-bottom-item" onclick="switchTab('youtube')" id="bottomTabYouTube" title="YouTube" aria-label="YouTube">
        <div class="m3-bottom-indicator m3-ripple-container"><svg class="m3-icon" viewBox="0 0 24 24"><path d="M23.5 6.2a3 3 0 0 0-2.1-2.1C19.5 3.6 12 3.6 12 3.6s-7.5 0-9.4.5A3 3 0 0 0 .5 6.2 31 31 0 0 0 0 12a31 31 0 0 0 .5 5.8 3 3 0 0 0 2.1 2.1c1.9.5 9.4.5 9.4.5s7.5 0 9.4-.5a3 3 0 0 0 2.1-2.1A31 31 0 0 0 24 12a31 31 0 0 0-.5-5.8zM9.6 15.6V8.4l6.2 3.6-6.2 3.6z"/></svg></div>
        <span class="m3-bottom-label" data-tr="YT" data-en="YT">YT</span>
      </button>

      <button class="m3-bottom-item" onclick="switchTab('library')" id="bottomTabLibrary">
        <div class="m3-bottom-indicator m3-ripple-container">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M4 6H2v14c0 1.1.9 2 2 2h14v-2H4V6zm16-4H8c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2zm-8 12.5v-9l6 4.5-6 4.5z"/></svg>
          <span class="m3-bottom-badge" id="bottomLibCountBadge">0</span>
        </div>
        <span class="m3-bottom-label" data-tr="Kütüphane" data-en="Library">Kütüphane</span>
      </button>

      <button class="m3-bottom-item" onclick="switchTab('live')" id="bottomTabLive">
        <div class="m3-bottom-indicator m3-ripple-container">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M21 6h-7.59l3.29-3.29L16 2l-4 4-4-4-.71.71L10.59 6H3a2 2 0 0 0-2 2v12c0 1.1.9 2 2 2h18c1.1 0 2-.9 2-2V8a2 2 0 0 0-2-2zm0 14H3V8h18v12zM9 10v8l7-4z"/></svg>
        </div>
        <span class="m3-bottom-label" data-tr="Canlı TV" data-en="Live TV">Canlı TV</span>
      </button>

      <button class="m3-bottom-item" onclick="switchTab('media')" id="bottomTabMedia">
        <div class="m3-bottom-indicator m3-ripple-container">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M12 3v10.55c-.59-.34-1.27-.55-2-.55-2.21 0-4 1.79-4 4s1.79 4 4 4 4-1.79 4-4V7h4V3h-6z"/></svg>
        </div>
        <span class="m3-bottom-label" data-tr="Medya" data-en="Media">Medya</span>
      </button>


      <button class="m3-bottom-item" onclick="switchTab('settings')" id="bottomTabSettings" title="Settings">
        <div class="m3-bottom-indicator m3-ripple-container"><svg class="m3-icon" viewBox="0 0 24 24"><path d="M19.14 12.94c.04-.3.06-.61.06-.94s-.02-.64-.07-.94l2.03-1.58a.5.5 0 0 0 .12-.64l-1.92-3.32a.5.5 0 0 0-.6-.22l-2.39.96a7.2 7.2 0 0 0-1.62-.94l-.36-2.54A.49.49 0 0 0 13.9 2h-3.8a.49.49 0 0 0-.49.42L9.25 4.96c-.59.24-1.13.56-1.62.94l-2.39-.96a.5.5 0 0 0-.6.22L2.72 8.48a.5.5 0 0 0 .12.64l2.03 1.58a6.4 6.4 0 0 0 0 1.88l-2.03 1.58a.5.5 0 0 0-.12.64l1.92 3.32c.12.22.38.3.6.22l2.39-.96c.49.38 1.03.7 1.62.94l.36 2.54c.04.24.25.42.49.42h3.8c.24 0 .45-.18.49-.42l.36-2.54c.59-.24 1.13-.56 1.62-.94l2.39.96c.22.08.48 0 .6-.22l1.92-3.32a.5.5 0 0 0-.12-.64zM12 15.5a3.5 3.5 0 1 1 0-7 3.5 3.5 0 0 1 0 7z"/></svg></div>
        <span class="m3-bottom-label" data-tr="Ayarlar" data-en="Settings">Ayarlar</span>
      </button>
      <button class="m3-bottom-item" onclick="switchTab('admin')" id="bottomTabAdmin" title="Admin dashboard" hidden>
        <div class="m3-bottom-indicator m3-ripple-container"><svg class="m3-icon" viewBox="0 0 24 24"><path d="M12 2 3 6v5c0 5.25 3.84 10.17 9 11 5.16-.83 9-5.75 9-11V6l-9-4zm0 3.18 6 2.67V11c0 3.9-2.64 7.8-6 8.87C8.64 18.8 6 14.9 6 11V7.85l6-2.67zm-1 3.32v5h2v-5h-2zm0 7v2h2v-2h-2z"/></svg></div>
        <span class="m3-bottom-label" data-tr="Yönetim" data-en="Admin">Yönetim</span>
      </button>
    </nav>
  </div>

  <!-- PERSISTENT FLOATING AUDIO / RADIO MINI-PLAYER -->
  <div class="atlas-mini-player" id="atlasMiniPlayer" role="region" aria-label="Audio Player">
    <div class="atlas-mp-art" id="mpArtIcon" onclick="switchTab('media')" style="cursor:pointer;" title="Medya & Radyo">
      <span class="atlas-eq" id="mpEq"><i></i><i></i><i></i></span>
    </div>
    <div class="atlas-mp-meta" onclick="switchTab('media')" style="cursor:pointer;">
      <div class="atlas-mp-title" id="mpTitle">—</div>
      <div class="atlas-mp-sub" id="mpSub">Atlas Audio</div>
    </div>
    <div class="atlas-mp-controls">
      <button class="m3-icon-btn" id="mpPrevBtn" onclick="stepAudioQueue(-1)" title="Önceki" style="width:34px;height:34px;">
        <svg class="atlas-ico atlas-ico-md" viewBox="0 0 24 24"><path d="M6 6h2v12H6zm3.5 6l8.5 6V6z"/></svg>
      </button>
      <button class="atlas-play-circle active" id="mpToggleBtn" onclick="toggleAudioPlayPause()" title="Oynat / Duraklat" style="width:38px;height:38px;">
        <svg class="atlas-ico atlas-ico-md" viewBox="0 0 24 24"><path d="M8 5v14l11-7z"/></svg>
      </button>
      <button class="m3-icon-btn" id="mpNextBtn" onclick="stepAudioQueue(1)" title="Sonraki" style="width:34px;height:34px;">
        <svg class="atlas-ico atlas-ico-md" viewBox="0 0 24 24"><path d="M6 18l8.5-6L6 6v12zM16 6v12h2V6h-2z"/></svg>
      </button>
    </div>
    <div class="atlas-mp-seek">
      <span class="atlas-live-pill" id="mpLiveBadge" style="display:none;" data-tr="CANLI" data-en="LIVE">CANLI</span>
      <span class="atlas-mp-time atlas-mp-seek-track" id="mpCurTime">0:00</span>
      <input type="range" class="atlas-range atlas-mp-seek-track" id="mpSeekBar" min="0" max="1000" value="0" oninput="seekAudioBar(this.value)">
      <span class="atlas-mp-time atlas-mp-seek-track" id="mpDurTime">0:00</span>
    </div>
    <div class="atlas-mp-vol">
      <button class="m3-icon-btn" id="mpMuteBtn" onclick="toggleAudioMute()" title="Sessiz" style="width:30px;height:30px;">
        <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M3 9v6h4l5 5V4L7 9H3zm13.5 3c0-1.77-1.02-3.29-2.5-4.03v8.05c1.48-.73 2.5-2.25 2.5-4.02zM14 3.23v2.06c2.89.86 5 3.54 5 6.71s-2.11 5.85-5 6.71v2.06c4.01-.91 7-4.49 7-8.77s-2.99-7.86-7-8.77z"/></svg>
      </button>
      <input type="range" class="atlas-range" id="mpVolBar" min="0" max="100" value="100" oninput="setAudioVolume(this.value)">
    </div>
    <button class="m3-icon-btn" onclick="stopMediaRadioPlayer()" title="Durdur ve Kapat" style="width:32px;height:32px;">
      <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
    </button>
    <audio id="mrAudioEl" preload="none" style="display:none;"></audio>
  </div>

  <!-- MODAL 1: AUTH DIALOG / BOTTOM SHEET -->
  <div class="m3-scrim" id="authModal" onclick="if(event.target===this && !authRequired) closeAuthModal()">
    <div class="m3-dialog" style="max-width: 440px;">
      <div class="m3-sheet-handle"></div>
      <div class="m3-dialog-header">
        <div class="m3-dialog-title">
          <svg class="atlas-ico atlas-ico-md" style="color:var(--md-sys-color-primary);" viewBox="0 0 24 24"><path d="M12 12c2.21 0 4-1.79 4-4s-1.79-4-4-4-4 1.79-4 4 1.79 4 4 4zm0 2c-2.67 0-8 1.34-8 4v2h16v-2c0-2.66-5.33-4-8-4z"/></svg>
          <span id="authModalTitle" data-tr="Atlas Hesabı" data-en="Atlas Account">Atlas Hesabı</span>
        </div>
        <button class="m3-icon-btn" id="authModalClose" onclick="closeAuthModal()" title="Kapat">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
        </button>
      </div>
      <div class="m3-dialog-body">
        <div class="m3-chips-row" style="margin-top:0; justify-content:stretch;">
          <button class="m3-filter-chip active m3-ripple-container" id="authTabLogin" style="flex:1; justify-content:center;" onclick="switchAuthMode('login')" data-tr="Giriş Yap" data-en="Sign In">Giriş Yap</button>
          <button class="m3-filter-chip m3-ripple-container" id="authTabRegister" style="flex:1; justify-content:center;" onclick="switchAuthMode('register')" data-tr="Yeni Kayıt" data-en="Register">Yeni Kayıt</button>
        </div>
        <form onsubmit="handleAuthSubmit(event)" style="display:flex; flex-direction:column; gap:16px;">
          <div class="m3-text-field">
            <label class="m3-text-field-label" for="authUsername" data-tr="Kullanıcı Adı" data-en="Username">Kullanıcı Adı</label>
            <input type="text" id="authUsername" class="m3-text-field-input" required autocomplete="username">
          </div>
          <div class="m3-text-field">
            <label class="m3-text-field-label" for="authPassword" data-tr="Şifre" data-en="Password">Şifre</label>
            <input type="password" id="authPassword" class="m3-text-field-input" required autocomplete="current-password">
          </div>
          <div id="authErrorMsg" style="display:none; color:var(--md-sys-color-error); font-size:12.5px; background:rgba(239,107,107,0.12); padding:10px 14px; border-radius:8px;"></div>
          <button type="submit" class="m3-pill-btn primary m3-ripple-container" style="height:46px; justify-content:center; margin-top:8px;">
            <span id="authSubmitText" data-tr="Giriş Yap" data-en="Sign In">Giriş Yap</span>
          </button>
        </form>
      </div>
    </div>
  </div>

  <!-- MODAL 2: CONNECT / DEVICES / VLC GUIDE -->
  <div class="m3-scrim" id="connectModal" onclick="if(event.target===this) closeConnectModal()">
    <div class="m3-dialog" style="max-width: 620px;">
      <div class="m3-sheet-handle"></div>
      <div class="m3-dialog-header">
        <div class="m3-dialog-title">
          <svg class="atlas-ico atlas-ico-md" style="color:var(--md-sys-color-primary);" viewBox="0 0 24 24"><path d="M4 6h18V4H4c-1.1 0-2 .9-2 2v11H0v3h14v-3H4V6zm19 2h-6c-.55 0-1 .45-1 1v10c0 .55.45 1 1 1h6c.55 0 1-.45 1-1V9c0-.55-.45-1-1-1zm-1 9h-4v-7h4v7z"/></svg>
          <span data-tr="Cihazlar ve Uç Noktalar" data-en="Devices & Endpoints">Cihazlar ve Uç Noktalar</span>
        </div>
        <button class="m3-icon-btn" onclick="closeConnectModal()" title="Kapat">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
        </button>
      </div>
      <div class="m3-dialog-body">
        <div style="font-size:12.5px; color:var(--md-sys-color-on-surface-variant); margin-bottom:10px;" data-tr="Bu adresleri VLC, Kodi, TiviMate, Infuse, VidHub veya Nova Player içinde kullanabilirsiniz." data-en="Use these URLs directly inside VLC, Kodi, TiviMate, Infuse, VidHub, or Nova Player.">
          Bu adresleri VLC, Kodi, TiviMate, Infuse, VidHub veya Nova Player içinde kullanabilirsiniz.
        </div>

        <div class="atlas-ep-list">
          <div class="atlas-ep-item">
            <div class="atlas-ep-meta">
              <div class="atlas-ep-name" data-tr="Kütüphane M3U (VLC Streams)" data-en="Library M3U (VLC Streams)">Kütüphane M3U (VLC Streams)</div>
              <div class="atlas-ep-url" id="connectVlcCode">http://.../playlist.m3u</div>
            </div>
            <button class="m3-pill-btn primary m3-ripple-container" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="copyEndpointPath('/playlist.m3u', t('VLC M3U adresi kopyalandı!', 'Library M3U copied!'))" data-tr="Kopyala" data-en="Copy">Kopyala</button>
          </div>

          <div id="btnCopyVlcToken" style="display:none;">
            <button class="m3-pill-btn vlc m3-ripple-container" style="height:34px; font-size:12px;" onclick="copyVlcTokenPlaylist()">
              <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M12.65 10A5.99 5.99 0 0 0 7 6c-3.31 0-6 2.69-6 6s2.69 6 6 6a5.99 5.99 0 0 0 5.65-4H17v4h4v-4h2v-4H12.65zM7 14c-1.1 0-2-.9-2-2s.9-2 2-2 2 .9 2 2-.9 2-2 2z"/></svg>
              <span data-tr="Tokenli VLC Linkini Kopyala" data-en="Copy Tokenized VLC Link">Tokenli VLC Linkini Kopyala</span>
            </button>
          </div>

          <div class="atlas-ep-item">
            <div class="atlas-ep-meta">
              <div class="atlas-ep-name" data-tr="Canlı TV M3U" data-en="Live TV M3U">Canlı TV M3U</div>
              <div class="atlas-ep-url" id="connectLiveCode">http://.../live.m3u</div>
            </div>
            <button class="m3-pill-btn m3-ripple-container" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="copyEndpointPath('/live.m3u', t('Canlı TV M3U kopyalandı!', 'Live TV M3U copied!'))" data-tr="Kopyala" data-en="Copy">Kopyala</button>
          </div>

          <div class="atlas-ep-item">
            <div class="atlas-ep-meta">
              <div class="atlas-ep-name" data-tr="EPG TV Rehberi (XMLTV)" data-en="EPG Guide (XMLTV)">EPG TV Rehberi (XMLTV)</div>
              <div class="atlas-ep-url" id="connectEpgCode">http://.../guide.xml.gz</div>
            </div>
            <button class="m3-pill-btn m3-ripple-container" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="copyEndpointPath('/guide.xml.gz', t('EPG XMLTV adresi kopyalandı!', 'EPG XMLTV copied!'))" data-tr="Kopyala" data-en="Copy">Kopyala</button>
          </div>

          <div class="atlas-ep-item">
            <div class="atlas-ep-meta">
              <div class="atlas-ep-name" data-tr="İnternet Radyosu M3U" data-en="Internet Radio M3U">İnternet Radyosu M3U</div>
              <div class="atlas-ep-url" id="connectRadioCode">http://.../radio.m3u</div>
            </div>
            <button class="m3-pill-btn m3-ripple-container" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="copyEndpointPath('/radio.m3u', t('Radyo M3U kopyalandı!', 'Radio M3U copied!'))" data-tr="Kopyala" data-en="Copy">Kopyala</button>
          </div>

          <div class="atlas-ep-item">
            <div class="atlas-ep-meta">
              <div class="atlas-ep-name" data-tr="Yerel Medya M3U" data-en="Local Media M3U">Yerel Medya M3U</div>
              <div class="atlas-ep-url" id="connectMediaCode">http://.../media.m3u</div>
            </div>
            <button class="m3-pill-btn m3-ripple-container" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="copyEndpointPath('/media.m3u', t('Medya M3U kopyalandı!', 'Media M3U copied!'))" data-tr="Kopyala" data-en="Copy">Kopyala</button>
          </div>

          <div class="atlas-ep-item">
            <div class="atlas-ep-meta">
              <div class="atlas-ep-name" data-tr="WebDAV (Infuse, Kodi, VidHub, Nova)" data-en="WebDAV (Infuse, Kodi, VidHub, Nova)">WebDAV (Infuse, Kodi, VidHub, Nova)</div>
              <div class="atlas-ep-url" id="connectDavCode" style="white-space:normal;">http://.../dav/</div>
            </div>
            <button class="m3-pill-btn m3-ripple-container" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="copyEndpointPath('/dav/', t('WebDAV adresi kopyalandı!', 'WebDAV URL copied!'))" data-tr="Kopyala" data-en="Copy">Kopyala</button>
          </div>
        </div>

        <div style="margin-top:14px; background:var(--md-sys-color-surface-container); border-radius:12px; padding:14px; border:1px solid var(--md-sys-color-outline-variant); display:flex; gap:11px; align-items:flex-start;">
          <svg class="atlas-ico atlas-ico-md" style="color:var(--md-sys-color-primary); margin-top:1px;" viewBox="0 0 24 24"><path d="M9 21c0 .55.45 1 1 1h4c.55 0 1-.45 1-1v-1H9v1zm3-19C8.14 2 5 5.14 5 9c0 2.38 1.19 4.47 3 5.74V17c0 .55.45 1 1 1h6c.55 0 1-.45 1-1v-2.26c1.81-1.27 3-3.36 3-5.74 0-3.86-3.14-7-7-7z"/></svg>
          <div>
            <div style="font-size:13px; font-weight:700; color:var(--md-sys-color-primary); margin-bottom:3px;" data-tr="İpucu: Tek Tıkla VLC" data-en="Tip: One-Tap VLC Launch">İpucu: Tek Tıkla VLC</div>
            <div style="font-size:12px; color:var(--md-sys-color-on-surface-variant); line-height:1.5;" data-tr="Android, iOS veya macOS üzerinde hiçbir adres kopyalamadan doğrudan kartlardaki VLC'de Oynat butonuna dokunabilirsiniz." data-en="On Android, iOS, or macOS you can tap Open in VLC on any card to launch playback directly without copying URLs.">
              Android, iOS veya macOS üzerinde hiçbir adres kopyalamadan doğrudan kartlardaki VLC'de Oynat butonuna dokunabilirsiniz.
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>

  <!-- MODAL 3: SOURCE FINDER & PLAY MODAL -->
  <div class="m3-scrim" id="sourceModal" onclick="if(event.target===this) closeSourceModal()">
    <div class="m3-dialog">
      <div class="m3-sheet-handle"></div>
      <div class="m3-dialog-header">
        <div class="m3-dialog-title" id="modalItemTitle" data-tr="Bölüm Seç ve Oynat" data-en="Select Episode & Play">Bölüm Seç ve Oynat</div>
        <button class="m3-icon-btn" onclick="closeSourceModal()" title="Kapat">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
        </button>
      </div>

      <!-- Episode bar for series & anime -->
      <div id="modalEpisodeBar" style="padding: 12px 24px; display:flex; align-items:center; gap:10px; background-color:var(--md-sys-color-surface-container); border-bottom:1px solid var(--md-sys-color-outline-variant); flex-wrap:wrap;">
        <span id="lblSeason" style="font-size:12.5px; font-weight:600; color:var(--md-sys-color-on-surface-variant);" data-tr="Sezon:" data-en="Season:">Sezon:</span>
        <input type="number" id="modalSeason" class="m3-text-field-input" style="width:68px; height:36px; padding:0 8px; text-align:center;" value="1" min="1">
        <span id="lblEpisode" style="font-size:12.5px; font-weight:600; color:var(--md-sys-color-on-surface-variant);" data-tr="Bölüm:" data-en="Episode:">Bölüm:</span>
        <input type="number" id="modalEpisode" class="m3-text-field-input" style="width:68px; height:36px; padding:0 8px; text-align:center;" value="1" min="1">
        <button class="m3-pill-btn primary m3-ripple-container" style="height:36px; padding:0 14px; font-size:12px;" onclick="scanSourcesForModal()">
          <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M17.65 6.35A7.958 7.958 0 0 0 12 4c-4.42 0-7.99 3.58-7.99 8s3.57 8 7.99 8c3.73 0 6.84-2.55 7.73-6h-2.08A5.99 5.99 0 0 1 12 18c-3.31 0-6-2.69-6-6s2.69-6 6-6c1.66 0 3.14.69 4.22 1.78L13 11h7V4l-2.35 2.35z"/></svg>
          <span data-tr="Taramayı Yenile" data-en="Rescan">Taramayı Yenile</span>
        </button>
        <button class="m3-pill-btn primary m3-ripple-container" style="height:36px; padding:0 14px; font-size:12px;" onclick="playModalCurrentInBrowser()">
          <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M8 5v14l11-7z"/></svg>
          <span data-tr="Tarayıcıda Oynat" data-en="Play in Browser">Tarayıcıda Oynat</span>
        </button>
        <button class="m3-pill-btn vlc m3-ripple-container" style="height:36px; padding:0 14px; font-size:12px;" onclick="playModalCurrentInVLC()">
          <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M8 5v14l11-7z"/></svg>
          <span data-tr="VLC'de Aç" data-en="Open in VLC">VLC'de Aç</span>
        </button>
        <button class="m3-pill-btn m3-ripple-container" style="height:36px; padding:0 12px; font-size:12px;" onclick="copyItemM3UPlaylist()" title="Tüm sezon ve bölümlerin M3U listesini kopyala">
          <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M16 1H4c-1.1 0-2 .9-2 2v14h2V3h12V1zm3 4H8c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h11c1.1 0 2-.9 2-2V7c0-1.1-.9-2-2-2zm0 16H8V7h11v14z"/></svg>
          <span data-tr="M3U Listesi" data-en="M3U Playlist">M3U Listesi</span>
        </button>
      </div>

      <div class="m3-dialog-body" id="modalSourceList"></div>
    </div>
  </div>

  <section id="atlasTitlePage" class="atlas-title-page" aria-label="Title details" hidden>
    <div id="atlasTitlePageContent"></div>
  </section>
  <section id="atlasCatalogPlayerPage" aria-label="Video player" hidden>
    <header class="atlas-catalog-player-header">
      <button class="m3-icon-btn" type="button" onclick="closeAtlasCatalogPlayer()" title="Close player" aria-label="Close player"><svg class="m3-icon" viewBox="0 0 24 24"><path d="M19 6.41 17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg></button>
      <div class="atlas-catalog-player-title"><strong id="atlasCatalogPlayerTitle">Atlas Player</strong><span id="atlasCatalogPlayerSubtitle">Browser playback</span></div>
      <button class="m3-pill-btn vlc" type="button" onclick="atlasCatalogPlayerOpenVLC()"><span>VLC</span></button>
      <button class="m3-pill-btn" type="button" onclick="atlasCatalogPlayerFullscreen()"><span data-tr="Tam ekran" data-en="Fullscreen">Tam ekran</span></button>
    </header>
    <div class="atlas-catalog-player-video-wrap"><video id="atlasCatalogPlayerVideo" playsinline preload="metadata"></video></div>
    <div id="atlasCatalogPlayerStatus" class="atlas-catalog-player-status" role="status" aria-live="polite"></div>
  </section>

  <!-- MODAL 4: LIVE TV PLAYER MODAL -->
  <div class="m3-scrim" id="livePlayerModal" onclick="if(event.target===this) closeLivePlayerModal()">
    <div class="m3-dialog" style="max-width: 860px;">
      <div class="m3-sheet-handle"></div>
      <div class="m3-dialog-header">
        <div class="m3-dialog-title" style="min-width:0;">
          <span class="atlas-live-pill" data-tr="CANLI" data-en="LIVE">CANLI</span>
          <span id="livePlayerTitle" style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">Canlı Yayın</span>
        </div>
        <button class="m3-icon-btn" onclick="closeLivePlayerModal()" title="Kapat">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
        </button>
      </div>
      <div class="m3-dialog-body">
        <video id="liveVideoEl" class="m3-live-player-video" controls autoplay playsinline></video>
        <div id="livePlayerEpg" style="display:none; margin-top:10px;"></div>
        <div id="livePlayerStatus" style="margin-top:8px; font-size:12.5px; color:var(--md-sys-color-on-surface-variant);"></div>
        <div style="margin-top:14px; display:flex; align-items:center; justify-content:space-between; gap:10px; flex-wrap:wrap;">
          <div style="display:flex; gap:8px; flex-wrap:wrap;">
            <button class="m3-pill-btn vlc m3-ripple-container" id="livePlayerVlcBtn">
              <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M8 5v14l11-7z"/></svg>
              <span data-tr="VLC'de Aç" data-en="Open in VLC">VLC'de Aç</span>
            </button>
            <button class="m3-pill-btn m3-ripple-container" id="livePlayerSourcesBtn">
              <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M11.99 18.54l-7.37-5.73L3 14.07l9 7 9-7-1.63-1.27-7.38 5.74zM12 16l7.36-5.73L21 9l-9-7-9 7 1.63 1.27L12 16z"/></svg>
              <span data-tr="Kaynak Değiştir" data-en="Switch Source">Kaynak Değiştir</span>
            </button>
            <button class="m3-pill-btn m3-ripple-container" id="livePlayerCopyBtn">
              <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M16 1H4c-1.1 0-2 .9-2 2v14h2V3h12V1zm3 4H8c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h11c1.1 0 2-.9 2-2V7c0-1.1-.9-2-2-2zm0 16H8V7h11v14z"/></svg>
              <span data-tr="URL Kopyala" data-en="Copy URL">URL Kopyala</span>
            </button>
          </div>
          <div style="display:flex; gap:6px;">
            <button class="m3-pill-btn m3-ripple-container" onclick="zapLiveChannel(-1)" title="Önceki Kanal (Sol Ok)">
              <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M15.41 7.41L14 6l-6 6 6 6 1.41-1.41L10.83 12z"/></svg>
              <span data-tr="Önceki" data-en="Prev">Önceki</span>
            </button>
            <button class="m3-pill-btn m3-ripple-container" onclick="zapLiveChannel(1)" title="Sonraki Kanal (Sağ Ok)">
              <span data-tr="Sonraki" data-en="Next">Sonraki</span>
              <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M10 6L8.59 7.41 13.17 12l-4.58 4.59L10 18l6-6z"/></svg>
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>

  <!-- MODAL 5: LIVE TV SOURCES MODAL -->
  <div class="m3-scrim" id="liveSourceModal" onclick="if(event.target===this) closeLiveSourceModal()">
    <div class="m3-dialog">
      <div class="m3-sheet-handle"></div>
      <div class="m3-dialog-header">
        <div class="m3-dialog-title">
          <svg class="atlas-ico atlas-ico-md" style="color:var(--md-sys-color-primary);" viewBox="0 0 24 24"><path d="M11.99 18.54l-7.37-5.73L3 14.07l9 7 9-7-1.63-1.27-7.38 5.74zM12 16l7.36-5.73L21 9l-9-7-9 7 1.63 1.27L12 16z"/></svg>
          <span id="liveSourceTitle" data-tr="Canlı Kaynaklar" data-en="Live Sources">Canlı Kaynaklar</span>
        </div>
        <button class="m3-icon-btn" onclick="closeLiveSourceModal()" title="Kapat">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
        </button>
      </div>
      <div class="m3-dialog-body" id="liveSourceList"></div>
    </div>
  </div>

  <!-- MODAL 6: EXTRA M3U PLAYLISTS MANAGER -->
  <div class="m3-scrim" id="extraSourcesModal" onclick="if(event.target===this) closeExtraSourcesModal()">
    <div class="m3-dialog" style="max-width: 640px;">
      <div class="m3-sheet-handle"></div>
      <div class="m3-dialog-header">
        <div class="m3-dialog-title">
          <svg class="atlas-ico atlas-ico-md" style="color:var(--md-sys-color-primary);" viewBox="0 0 24 24"><path d="M19.14 12.94c.04-.3.06-.61.06-.94 0-.32-.02-.64-.07-.94l2.03-1.58a.49.49 0 0 0 .12-.61l-1.92-3.32a.49.49 0 0 0-.59-.22l-2.39.96c-.5-.38-1.03-.7-1.62-.94l-.36-2.54a.484.484 0 0 0-.48-.41h-3.84c-.24 0-.43.17-.47.41l-.36 2.54c-.59.24-1.13.57-1.62.94l-2.39-.96a.49.49 0 0 0-.59.22L2.74 8.87c-.12.21-.08.47.12.61l2.03 1.58c-.05.3-.09.63-.09.94s.02.64.07.94l-2.03 1.58a.49.49 0 0 0-.12.61l1.92 3.32c.12.22.37.29.59.22l2.39-.96c.5.38 1.03.7 1.62.94l.36 2.54c.05.24.24.41.48.41h3.84c.24 0 .44-.17.47-.41l.36-2.54c.59-.24 1.13-.56 1.62-.94l2.39.96c.22.08.47 0 .59-.22l1.92-3.32c.12-.22.07-.47-.12-.61l-2.01-1.58zM12 15.6c-1.98 0-3.6-1.62-3.6-3.6s1.62-3.6 3.6-3.6 3.6 1.62 3.6 3.6-1.62 3.6-3.6 3.6z"/></svg>
          <span data-tr="Akış Listeleri ve EPG" data-en="Playlists, EPG & Backup">Akış Listeleri ve EPG</span>
        </div>
        <button class="m3-icon-btn" onclick="closeExtraSourcesModal()" title="Kapat">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
        </button>
      </div>
      <div class="m3-dialog-body">
        <div class="atlas-kpi-grid">
          <div class="atlas-kpi">
            <div class="atlas-kpi-val" id="esKpiBase">—</div>
            <div class="atlas-kpi-lbl" data-tr="Temel" data-en="Base">Temel</div>
          </div>
          <div class="atlas-kpi">
            <div class="atlas-kpi-val" style="color:var(--md-sys-color-primary);" id="esKpiMirrors">—</div>
            <div class="atlas-kpi-lbl" data-tr="+Yedek" data-en="+Mirrors">+Yedek</div>
          </div>
          <div class="atlas-kpi">
            <div class="atlas-kpi-val" style="color:var(--atlas-success);" id="esKpiExtra">—</div>
            <div class="atlas-kpi-lbl" data-tr="+Kanal" data-en="+Channels">+Kanal</div>
          </div>
        </div>

        <div class="atlas-src-row">
          <div class="atlas-src-meta">
            <div class="atlas-src-name" data-tr="Eşleşmeyen yeni kanalları ekle" data-en="Append unmatched new channels">Eşleşmeyen yeni kanalları ekle</div>
            <div class="atlas-src-sub" style="white-space:normal;" data-tr="Yalnızca mevcut kanallara yedek akış eklemek için kapatın." data-en="Turn off to merge extra playlists as backup mirrors only.">Yalnızca mevcut kanallara yedek akış eklemek için kapatın.</div>
          </div>
          <label class="atlas-switch">
            <input type="checkbox" id="esIncludeNewToggle" onchange="toggleIncludeNewExtra(this.checked)">
            <span class="atlas-slider"></span>
          </label>
        </div>

        <div style="display:flex; gap:8px; flex-wrap:wrap; margin:10px 0 4px;">
          <button class="m3-pill-btn primary m3-ripple-container" id="esReloadBtn" onclick="reloadExtraPlaylistsFromWeb()">
            <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M17.65 6.35A7.958 7.958 0 0 0 12 4c-4.42 0-7.99 3.58-7.99 8s3.57 8 7.99 8c3.73 0 6.84-2.55 7.73-6h-2.08A5.99 5.99 0 0 1 12 18c-3.31 0-6-2.69-6-6s2.69-6 6-6c1.66 0 3.14.69 4.22 1.78L13 11h7V4l-2.35 2.35z"/></svg>
            <span data-tr="Listeleri Yenile" data-en="Reload Playlists">Listeleri Yenile</span>
          </button>
        </div>

        <div class="atlas-src-section" data-tr="Açık Ücretsiz (FTA) Listeler" data-en="Curated Free-to-Air (FTA) Playlists">Açık Ücretsiz (FTA) Listeler</div>
        <div id="esBuiltinsList"></div>

        <div class="atlas-src-section" data-tr="Özel M3U Listeleri" data-en="Custom M3U Playlists">Özel M3U Listeleri</div>
        <div style="display:flex; flex-direction:column; gap:8px; margin-bottom:10px;">
          <input type="text" id="esCustomName" class="m3-text-field-input" maxlength="48" placeholder="Etiket (isteğe bağlı)">
          <input type="url" id="esCustomUrl" class="m3-text-field-input" maxlength="512" placeholder="Liste adresi (http:// veya https://...m3u8)">
          <div style="display:flex; gap:8px; flex-wrap:wrap;">
            <button class="m3-pill-btn primary m3-ripple-container" onclick="addCustomExtraUrl()">
              <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M19 13h-6v6h-2v-6H5v-2h6V5h2v6h6v2z"/></svg>
              <span data-tr="Adres Ekle" data-en="Add URL">Adres Ekle</span>
            </button>
            <label class="m3-pill-btn m3-ripple-container" style="cursor:pointer;">
              <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M9 16h6v-6h4l-7-7-7 7h4zm-4 2h14v2H5z"/></svg>
              <span data-tr=".m3u Yükle" data-en="Upload .m3u">.m3u Yükle</span>
              <input type="file" id="esFileInput" accept=".m3u,.m3u8,text/plain,*/*" style="display:none;" onchange="uploadCustomExtraFile(this)">
            </label>
          </div>
        </div>
        <div id="esCustomList"></div>

        <div class="atlas-src-section" data-tr="Otomatik Yenileme Zamanlaması" data-en="Auto-Refresh Schedule">Otomatik Yenileme Zamanlaması</div>
        <div class="atlas-src-row" style="flex-direction:column; align-items:stretch; gap:10px;">
          <div style="display:flex; gap:6px; flex-wrap:wrap;" id="esSchedChips">
            <button class="m3-filter-chip" data-hours="0" onclick="setAutoRefreshHoursFromWeb(0)"><span data-tr="Kapalı" data-en="Off">Kapalı</span></button>
            <button class="m3-filter-chip" data-hours="6" onclick="setAutoRefreshHoursFromWeb(6)"><span data-tr="6 saat" data-en="6 hours">6 saat</span></button>
            <button class="m3-filter-chip" data-hours="12" onclick="setAutoRefreshHoursFromWeb(12)"><span data-tr="12 saat" data-en="12 hours">12 saat</span></button>
            <button class="m3-filter-chip" data-hours="24" onclick="setAutoRefreshHoursFromWeb(24)"><span data-tr="24 saat" data-en="24 hours">24 saat</span></button>
          </div>
          <div style="display:flex; align-items:center; justify-content:space-between; gap:10px;">
            <div class="atlas-src-sub" style="white-space:normal;" data-tr="Otomatik yenilemeden sonra akış sağlık taraması da çalıştır" data-en="Run stream health check after auto-refresh">Otomatik yenilemeden sonra akış sağlık taraması da çalıştır</div>
            <label class="atlas-switch">
              <input type="checkbox" id="esAutoHealthToggle" onchange="setAutoHealthCheckFromWeb(this.checked)">
              <span class="atlas-slider"></span>
            </label>
          </div>
          <div class="atlas-src-sub" id="esSchedInfo"></div>
        </div>

        <div class="atlas-src-section" data-tr="EPG (TV Rehberi) Kaynakları" data-en="EPG (TV Guide) Sources">EPG (TV Rehberi) Kaynakları</div>
        <div class="atlas-src-row" style="flex-direction:column; align-items:stretch; gap:8px;">
          <div style="display:flex; align-items:center; justify-content:space-between; gap:8px; flex-wrap:wrap;">
            <span class="atlas-tag ok" id="esEpgStatusTag">EPG</span>
            <button class="m3-pill-btn m3-ripple-container" id="esEpgRefreshBtn" style="height:30px; padding:0 12px; font-size:11.5px;" onclick="refreshEpgFromWeb()">
              <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M17.65 6.35A7.958 7.958 0 0 0 12 4c-4.42 0-7.99 3.58-7.99 8s3.57 8 7.99 8c3.73 0 6.84-2.55 7.73-6h-2.08A5.99 5.99 0 0 1 12 18c-3.31 0-6-2.69-6-6s2.69-6 6-6c1.66 0 3.14.69 4.22 1.78L13 11h7V4l-2.35 2.35z"/></svg>
              <span data-tr="EPG Yenile" data-en="Refresh EPG">EPG Yenile</span>
            </button>
          </div>
          <div style="display:flex; gap:6px; flex-wrap:wrap;" id="esEpgRegionsRow"></div>
          <div style="display:flex; gap:6px; flex-wrap:wrap;">
            <input type="url" id="esCustomEpgUrl" class="m3-text-field-input" style="flex:1; min-width:180px;" maxlength="512" placeholder="Özel XMLTV adresi (https://...xml.gz)">
            <button class="m3-pill-btn primary" style="height:38px; padding:0 14px;" onclick="addCustomEpgUrlFromWeb()" data-tr="Ekle" data-en="Add">Ekle</button>
          </div>
          <div id="esCustomEpgList"></div>
        </div>

        <div class="atlas-src-section" data-tr="Kanal Filtreleme ve Temizlik" data-en="Channel Preferences & Cleanup">Kanal Filtreleme ve Temizlik</div>
        <div class="atlas-src-row" style="flex-direction:column; align-items:stretch; gap:8px;">
          <div class="atlas-src-sub" id="esPrefsSummary" style="white-space:normal;"></div>
          <div style="display:flex; gap:6px; flex-wrap:wrap;">
            <button class="m3-pill-btn" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="runBulkChannelPref('hide_geo')">
              <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2zm-1 17.93c-3.95-.49-7-3.85-7-7.93 0-.62.08-1.21.21-1.79L9 15v1c0 1.1.9 2 2 2v1.93zm6.9-2.54c-.26-.81-1-1.39-1.9-1.39h-1v-3c0-.55-.45-1-1-1H8v-2h2c.55 0 1-.45 1-1V7h2c1.1 0 2-.9 2-2v-.41c2.93 1.19 5 4.06 5 7.41 0 2.08-.8 3.97-2.1 5.39z"/></svg>
              <span data-tr="Geo-blocked Gizle" data-en="Hide Geo-blocked">Geo-blocked Gizle</span>
            </button>
            <button class="m3-pill-btn" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="runBulkChannelPref('hide_dead')">
              <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M12 7c2.76 0 5 2.24 5 5 0 .65-.13 1.26-.36 1.83l2.92 2.92c1.51-1.26 2.7-2.89 3.43-4.75-1.73-4.39-6-7.5-11-7.5-1.4 0-2.74.25-3.98.7l2.16 2.16C10.74 7.13 11.35 7 12 7zM2 4.27l2.28 2.28.46.46A11.804 11.804 0 0 0 1 12c1.73 4.39 6 7.5 11 7.5 1.55 0 3.03-.3 4.38-.84l.42.42L19.73 22 21 20.73 3.27 3 2 4.27z"/></svg>
              <span data-tr="Çevrimdışı Gizle" data-en="Hide Offline">Çevrimdışı Gizle</span>
            </button>
            <button class="m3-pill-btn" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="runBulkChannelPref('unhide_all')">
              <svg class="atlas-ico atlas-ico-xs" viewBox="0 0 24 24"><path d="M12 4.5C7 4.5 2.73 7.61 1 12c1.73 4.39 6 7.5 11 7.5s9.27-3.11 11-7.5c-1.73-4.39-6-7.5-11-7.5zM12 17c-2.76 0-5-2.24-5-5s2.24-5 5-5 5 2.24 5 5-2.24 5-5 5zm0-8c-1.66 0-3 1.34-3 3s1.34 3 3 3 3-1.34 3-3-1.34-3-3-3z"/></svg>
              <span data-tr="Tümünü Göster" data-en="Show All">Tümünü Göster</span>
            </button>
          </div>
        </div>

        <div class="atlas-src-section" data-tr="Yedekle ve Geri Yükle" data-en="Backup & Restore">Yedekle ve Geri Yükle</div>
        <div style="display:flex; gap:8px; flex-wrap:wrap;">
          <a class="m3-pill-btn m3-ripple-container" href="/api/backup?download=1" onclick="if(atlasAdminToken){this.href='/api/backup?download=1&token='+encodeURIComponent(atlasAdminToken);}" style="text-decoration:none;">
            <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M19 9h-4V3H9v6H5l7 7 7-7zM5 18v2h14v-2H5z"/></svg>
            <span data-tr="Yedek İndir (.json)" data-en="Download Backup (.json)">Yedek İndir (.json)</span>
          </a>
          <label class="m3-pill-btn m3-ripple-container" style="cursor:pointer;">
            <svg class="atlas-ico atlas-ico-sm" viewBox="0 0 24 24"><path d="M9 16h6v-6h4l-7-7-7 7h4zm-4 2h14v2H5z"/></svg>
            <span data-tr="Yedek Yükle (.json)" data-en="Restore Backup (.json)">Yedek Yükle (.json)</span>
            <input type="file" id="esBackupInput" accept=".json,application/json" style="display:none;" onchange="restoreBackupFromWeb(this)">
          </label>
        </div>
      </div>
    </div>
  </div>

  <!-- MODAL 7: EDIT CHANNEL PREFERENCES -->
  <div class="m3-scrim" id="editChannelModal" onclick="if(event.target===this) closeEditChannelModal()">
    <div class="m3-dialog" style="max-width: 440px;">
      <div class="m3-sheet-handle"></div>
      <div class="m3-dialog-header">
        <div class="m3-dialog-title">
          <svg class="atlas-ico atlas-ico-md" style="color:var(--md-sys-color-primary);" viewBox="0 0 24 24"><path d="M3 17.25V21h3.75L17.81 9.94l-3.75-3.75L3 17.25zM20.71 7.04a.996.996 0 0 0 0-1.41l-2.34-2.34a.996.996 0 0 0-1.41 0l-1.83 1.83 3.75 3.75 1.83-1.83z"/></svg>
          <span data-tr="Kanalı Düzenle" data-en="Edit Channel">Kanalı Düzenle</span>
        </div>
        <button class="m3-icon-btn" onclick="closeEditChannelModal()" title="Kapat">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
        </button>
      </div>
      <div class="m3-dialog-body" style="display:flex; flex-direction:column; gap:10px;">
        <div class="atlas-src-sub" id="ecOrigInfo" style="white-space:normal;"></div>
        <input type="text" id="ecCustomName" class="m3-text-field-input" maxlength="80" placeholder="Özel kanal adı (boş = varsayılan)">
        <input type="text" id="ecCustomGroup" class="m3-text-field-input" maxlength="60" placeholder="Özel grup (boş = varsayılan)">
        <div style="display:flex; align-items:center; justify-content:space-between; padding:4px 2px;">
          <span style="font-size:13px; display:inline-flex; align-items:center; gap:7px;">
            <svg class="atlas-ico atlas-ico-sm" style="color:var(--atlas-gold);" viewBox="0 0 24 24"><path d="M12 17.27L18.18 21l-1.64-7.03L22 9.24l-7.19-.61L12 2 9.19 8.63 2 9.24l5.46 4.73L5.82 21z"/></svg>
            <span data-tr="Favorilere ekle" data-en="Add to favorites">Favorilere ekle</span>
          </span>
          <label class="atlas-switch"><input type="checkbox" id="ecFav"><span class="atlas-slider"></span></label>
        </div>
        <div style="display:flex; align-items:center; justify-content:space-between; padding:4px 2px;">
          <span style="font-size:13px; display:inline-flex; align-items:center; gap:7px;">
            <svg class="atlas-ico atlas-ico-sm" style="color:var(--md-sys-color-on-surface-variant);" viewBox="0 0 24 24"><path d="M12 7c2.76 0 5 2.24 5 5 0 .65-.13 1.26-.36 1.83l2.92 2.92c1.51-1.26 2.7-2.89 3.43-4.75-1.73-4.39-6-7.5-11-7.5-1.4 0-2.74.25-3.98.7l2.16 2.16C10.74 7.13 11.35 7 12 7zM2 4.27l2.28 2.28.46.46A11.804 11.804 0 0 0 1 12c1.73 4.39 6 7.5 11 7.5 1.55 0 3.03-.3 4.38-.84l.42.42L19.73 22 21 20.73 3.27 3 2 4.27z"/></svg>
            <span data-tr="Listeden (/live.m3u) gizle" data-en="Hide from /live.m3u">Listeden (/live.m3u) gizle</span>
          </span>
          <label class="atlas-switch"><input type="checkbox" id="ecHidden"><span class="atlas-slider"></span></label>
        </div>
        <div style="display:flex; gap:8px; justify-content:flex-end; margin-top:6px;">
          <button class="m3-pill-btn" onclick="resetEditingChannelPref()" data-tr="Sıfırla" data-en="Reset">Sıfırla</button>
          <button class="m3-pill-btn primary" onclick="saveEditingChannelPref()" data-tr="Kaydet" data-en="Save">Kaydet</button>
        </div>
      </div>
    </div>
  </div>

  <div class="m3-scrim" id="atlasVersionModal" onclick="if(event.target===this) closeVersionInfo()">
    <section class="m3-dialog" style="max-width:440px;" role="dialog" aria-modal="true" aria-labelledby="atlasVersionTitle">
      <div class="m3-sheet-handle"></div>
      <div class="m3-dialog-header">
        <div class="m3-dialog-title" id="atlasVersionTitle">
          <svg class="atlas-ico atlas-ico-md" style="color:var(--md-sys-color-primary);" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zm1 15h-2v-2h2v2zm0-4h-2V6h2v7z"/></svg>
          <span data-tr="Atlas hakkında" data-en="About Atlas">Atlas hakkında</span>
        </div>
        <button class="m3-icon-btn" type="button" onclick="closeVersionInfo()" aria-label="Close" title="Close">
          <svg class="m3-icon" viewBox="0 0 24 24"><path d="M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z"/></svg>
        </button>
      </div>
      <div class="m3-dialog-body" style="gap:12px;">
        <div style="padding:16px;border-radius:16px;background:var(--md-sys-color-surface-container);border:1px solid var(--md-sys-color-outline-variant);">
          <div style="font-size:11px;color:var(--md-sys-color-on-surface-variant);" data-tr="Çalışan sunucu sürümü" data-en="Running server version">Çalışan sunucu sürümü</div>
          <div id="atlasVersionInfoVersion" style="margin-top:5px;font-size:24px;font-weight:750;letter-spacing:-.03em;">—</div>
        </div>
        <div class="atlas-setting-row"><span data-tr="Derleme revizyonu" data-en="Build revision">Derleme revizyonu</span><code id="atlasVersionInfoRevision">—</code></div>
        <div class="atlas-setting-row"><span data-tr="Derleme zamanı" data-en="Build time">Derleme zamanı</span><span id="atlasVersionInfoTime">—</span></div>
        <div class="atlas-setting-row"><span data-tr="Go çalışma zamanı" data-en="Go runtime">Go çalışma zamanı</span><span id="atlasVersionInfoGo">—</span></div>
        <div class="atlas-setting-row"><span data-tr="Kaynak ağacı" data-en="Source tree">Kaynak ağacı</span><span id="atlasVersionInfoModified">—</span></div>
        <div id="atlasVersionInfoStatus" role="status" aria-live="polite" style="min-height:18px;font-size:12px;color:var(--md-sys-color-on-surface-variant);"></div>
        <div style="display:flex;justify-content:flex-end;gap:8px;">
          <button class="m3-pill-btn" type="button" onclick="openVersionInfo()" data-tr="Yenile" data-en="Refresh">Yenile</button>
          <button class="m3-pill-btn primary" type="button" onclick="closeVersionInfo()" data-tr="Kapat" data-en="Close">Kapat</button>
        </div>
      </div>
    </section>
  </div>

  <!-- M3 SNACKBAR (TOAST) -->
  <div class="m3-snackbar" id="m3Snackbar" role="status" aria-live="polite">
    <span class="atlas-toast-ico" id="snackbarIcon"></span>
    <span id="snackbarMsg"></span>
  </div>

  <script>
    let currentTab = 'search';
    let libraryItems = [];
    let providerList = [];
    let searchTimeout = null;
    let activeFilter = 'all';
    let activeSearchFilter = 'all';
    let lastSearchResults = [];
    let activeModalItem = null;
    let atlasCatalogHls = null;
    let atlasCatalogRequest = 0;
    let atlasVideoControlsInitialized = false;
    let serverLanInfo = null;
    let serverStatusInfo = null;
    let ytProfileId = 'default';
    let ytProfiles = [];
    let ytView = 'home';
    let ytItems = [];
    let ytSearchMode = false;
    let ytHlsPlayer = null;
    let ytStreamRequest = 0;
    let ytItemsRequest = 0;
    let ytPlayingIndex = -1;
    let ytPlaybackFromChannel = false;
    let ytChannelItems = [];
    let ytChannelInfo = null;
    let ytChannelRange = 'all';
    let ytChannelRequest = 0;
    let ytChannelReturnItems = null;
    let ytChannelReturnSearchMode = false;
    let ytChannelReturnView = 'home';
    let ytFollowedChannelIDs = new Set();

    // Unified crisp 24x24 inline SVG icon system (zero emojis)
    var ATLAS_ICONS = {
      check: 'M9 16.17L4.83 12l-1.42 1.41L9 19 21 7l-1.41-1.41z',
      close: 'M19 6.41L17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z',
      warn: 'M1 21h22L12 2 1 21zm12-3h-2v-2h2v2zm0-4h-2v-4h2v4z',
      error: 'M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2zm1 15h-2v-2h2v2zm0-4h-2V7h2v6z',
      info: 'M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2zm1 15h-2v-6h2v6zm0-8h-2V7h2v2z',
      play: 'M8 5v14l11-7z',
      pause: 'M6 19h4V5H6v14zm8-14v14h4V5h-4z',
      stop: 'M6 6h12v12H6z',
      refresh: 'M17.65 6.35A7.958 7.958 0 0 0 12 4c-4.42 0-7.99 3.58-7.99 8s3.57 8 7.99 8c3.73 0 6.84-2.55 7.73-6h-2.08A5.99 5.99 0 0 1 12 18c-3.31 0-6-2.69-6-6s2.69-6 6-6c1.66 0 3.14.69 4.22 1.78L13 11h7V4l-2.35 2.35z',
      film: 'M18 4l2 4h-3l-2-4h-2l2 4h-3l-2-4H8l2 4H7L5 4H4c-1.1 0-1.99.9-1.99 2L2 18c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V4h-4z',
      tv: 'M21 3H3c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h5v2h8v-2h5c1.1 0 1.99-.9 1.99-2L23 5c0-1.1-.9-2-2-2zm0 14H3V5h18v12z',
      anime: 'M12 2l2.4 7.4H22l-6.2 4.5 2.4 7.4L12 16.8l-6.2 4.5 2.4-7.4L2 9.4h7.6L12 2z',
      star: 'M12 17.27L18.18 21l-1.64-7.03L22 9.24l-7.19-.61L12 2 9.19 8.63 2 9.24l5.46 4.73L5.82 21z',
      starOutline: 'M22 9.24l-7.19-.62L12 2 9.19 8.63 2 9.24l5.46 4.73L5.82 21 12 17.27 18.18 21l-1.63-7.03L22 9.24zM12 15.4l-3.76 2.27 1-4.28-3.32-2.88 4.38-.38L12 6.1l1.71 4.04 4.38.38-3.32 2.88 1 4.28L12 15.4z',
      bolt: 'M7 2v11h3v9l7-12h-4l4-8z',
      music: 'M12 3v10.55c-.59-.34-1.27-.55-2-.55-2.21 0-4 1.79-4 4s1.79 4 4 4 4-1.79 4-4V7h4V3h-6z',
      radio: 'M3.24 6.15C2.51 6.43 2 7.17 2 8v12a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2V8c0-1.11-.89-2-2-2H8.3l8.26-3.34L15.88 1 3.24 6.15zM7 20c-1.66 0-3-1.34-3-3s1.34-3 3-3 3 1.34 3 3-1.34 3-3 3zm13-8h-2v-2h-2v2H4V8h16v4z',
      copy: 'M16 1H4c-1.1 0-2 .9-2 2v14h2V3h12V1zm3 4H8c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h11c1.1 0 2-.9 2-2V7c0-1.1-.9-2-2-2zm0 16H8V7h11v14z',
      eye: 'M12 4.5C7 4.5 2.73 7.61 1 12c1.73 4.39 6 7.5 11 7.5s9.27-3.11 11-7.5c-1.73-4.39-6-7.5-11-7.5zM12 17c-2.76 0-5-2.24-5-5s2.24-5 5-5 5 2.24 5 5-2.24 5-5 5zm0-8c-1.66 0-3 1.34-3 3s1.34 3 3 3 3-1.34 3-3-1.34-3-3-3z',
      eyeOff: 'M12 7c2.76 0 5 2.24 5 5 0 .65-.13 1.26-.36 1.83l2.92 2.92c1.51-1.26 2.7-2.89 3.43-4.75-1.73-4.39-6-7.5-11-7.5-1.4 0-2.74.25-3.98.7l2.16 2.16C10.74 7.13 11.35 7 12 7zM2 4.27l2.28 2.28.46.46A11.804 11.804 0 0 0 1 12c1.73 4.39 6 7.5 11 7.5 1.55 0 3.03-.3 4.38-.84l.42.42L19.73 22 21 20.73 3.27 3 2 4.27z',
      moon: 'M12 3a9 9 0 1 0 9 9c0-.46-.04-.92-.1-1.36a5.389 5.389 0 0 1-4.4 2.26 5.403 5.403 0 0 1-3.14-9.8c-.44-.06-.9-.1-1.36-.1z',
      sun: 'M6.76 4.84l-1.8-1.79-1.41 1.41 1.79 1.79 1.42-1.41zM4 10.5H1v2h3v-2zm9-9.95h-2V3.5h2V.55zm7.45 3.91l-1.41-1.41-1.79 1.79 1.41 1.41 1.79-1.79zm-3.21 13.7l1.79 1.8 1.41-1.41-1.8-1.79-1.4 1.4zM20 10.5v2h3v-2h-3zm-8-5c-3.31 0-6 2.69-6 6s2.69 6 6 6 6-2.69 6-6-2.69-6-6-6zm-1 16.95h2V19.5h-2v2.95zm-7.45-3.91l1.41 1.41 1.79-1.8-1.41-1.41-1.79 1.8z',
      download: 'M19 9h-4V3H9v6H5l7 7 7-7zM5 18v2h14v-2H5z',
      upload: 'M9 16h6v-6h4l-7-7-7 7h4zm-4 2h14v2H5z',
      health: 'M19 3H5c-1.1 0-1.99.9-1.99 2L3 19c0 1.1.9 2 2 2h14c1.1 0 2-.9 2-2V5c0-1.1-.9-2-2-2zm-1 11h-4v4h-4v-4H6v-4h4V6h4v4h4v4z',
      edit: 'M3 17.25V21h3.75L17.81 9.94l-3.75-3.75L3 17.25zM20.71 7.04a.996.996 0 0 0 0-1.41l-2.34-2.34a.996.996 0 0 0-1.41 0l-1.83 1.83 3.75 3.75 1.83-1.83z',
      globe: 'M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10 10-4.48 10-10S17.52 2 12 2zm-1 17.93c-3.95-.49-7-3.85-7-7.93 0-.62.08-1.21.21-1.79L9 15v1c0 1.1.9 2 2 2v1.93zm6.9-2.54c-.26-.81-1-1.39-1.9-1.39h-1v-3c0-.55-.45-1-1-1H8v-2h2c.55 0 1-.45 1-1V7h2c1.1 0 2-.9 2-2v-.41c2.93 1.19 5 4.06 5 7.41 0 2.08-.8 3.97-2.1 5.39z',
      key: 'M12.65 10A5.99 5.99 0 0 0 7 6c-3.31 0-6 2.69-6 6s2.69 6 6 6a5.99 5.99 0 0 0 5.65-4H17v4h4v-4h2v-4H12.65zM7 14c-1.1 0-2-.9-2-2s.9-2 2-2 2 .9 2 2-.9 2-2 2z',
      lock: 'M18 8h-1V6c0-2.76-2.24-5-5-5S7 3.24 7 6v2H6c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V10c0-1.1-.9-2-2-2zm-6 9c-1.1 0-2-.9-2-2s.9-2 2-2 2 .9 2 2-.9 2-2 2zm3.1-9H8.9V6c0-1.71 1.39-3.1 3.1-3.1 1.71 0 3.1 1.39 3.1 3.1v2z',
      unlock: 'M12 17c1.1 0 2-.9 2-2s-.9-2-2-2-2 .9-2 2 .9 2 2 2zm6-9h-1V6c0-2.76-2.24-5-5-5S7 3.24 7 6h1.9c0-1.71 1.39-3.1 3.1-3.1 1.71 0 3.1 1.39 3.1 3.1v2H6c-1.1 0-2 .9-2 2v10c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V10c0-1.1-.9-2-2-2zm0 12H6V10h12v10z',
      user: 'M12 12c2.21 0 4-1.79 4-4s-1.79-4-4-4-4 1.79-4 4 1.79 4 4 4zm0 2c-2.67 0-8 1.34-8 4v2h16v-2c0-2.66-5.33-4-8-4z',
      mic: 'M12 14c1.66 0 2.99-1.34 2.99-3L15 5c0-1.66-1.34-3-3-3S9 3.34 9 5v6c0 1.66 1.34 3 3 3zm5.3-3c0 3-2.54 5.1-5.3 5.1S6.7 14 6.7 11H5c0 3.41 2.72 6.23 6 6.72V21h2v-3.28c3.28-.48 6-3.3 6-6.72h-1.7z',
      subtitles: 'M20 4H4c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V6c0-1.1-.9-2-2-2zM4 12h4v2H4v-2zm10 6H4v-2h10v2zm6 0h-4v-2h4v2zm0-4H10v-2h10v2z',
      file: 'M14 2H6c-1.1 0-1.99.9-1.99 2L4 20c0 1.1.89 2 1.99 2H18c1.1 0 2-.9 2-2V8l-6-6zm2 16H8v-2h8v2zm0-4H8v-2h8v2zm-3-5V3.5L18.5 9H13z',
      link: 'M3.9 12c0-1.71 1.39-3.1 3.1-3.1h4V7H7c-2.76 0-5 2.24-5 5s2.24 5 5 5h4v-1.9H7c-1.71 0-3.1-1.39-3.1-3.1zM8 13h8v-2H8v2zm9-6h-4v1.9h4c1.71 0 3.1 1.39 3.1 3.1s-1.39 3.1-3.1 3.1h-4V17h4c2.76 0 5-2.24 5-5s-2.24-5-5-5z',
      trash: 'M6 19c0 1.1.9 2 2 2h8c1.1 0 2-.9 2-2V7H6v12zM19 4h-3.5l-1-1h-5l-1 1H5v2h14V4z',
      folder: 'M10 4H4c-1.1 0-1.99.9-1.99 2L2 18c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V8c0-1.1-.9-2-2-2h-8l-2-2z',
      cloud: 'M19.35 10.04A7.49 7.49 0 0 0 12 4C9.11 4 6.6 5.64 5.35 8.04A5.994 5.994 0 0 0 0 14c0 3.31 2.69 6 6 6h13c2.76 0 5-2.24 5-5 0-2.64-2.05-4.78-4.65-4.96z',
      plus: 'M19 13h-6v6h-2v-6H5v-2h6V5h2v6h6v2z',
      vlc: 'M12 2L4.5 20.29l.71.71L12 18l6.79 3 .71-.71z',
      layers: 'M11.99 18.54l-7.37-5.73L3 14.07l9 7 9-7-1.63-1.27-7.38 5.74zM12 16l7.36-5.73L21 9l-9-7-9 7 1.63 1.27L12 16z',
      volume: 'M3 9v6h4l5 5V4L7 9H3zm13.5 3c0-1.77-1.02-3.29-2.5-4.03v8.05c1.48-.73 2.5-2.25 2.5-4.02zM14 3.23v2.06c2.89.86 5 3.54 5 6.71s-2.11 5.85-5 6.71v2.06c4.01-.91 7-4.49 7-8.77s-2.99-7.86-7-8.77z',
      volumeOff: 'M16.5 12c0-1.77-1.02-3.29-2.5-4.03v2.21l2.45 2.45c.03-.2.05-.41.05-.63zm2.5 0c0 .94-.2 1.82-.54 2.64l1.51 1.51C20.63 14.91 21 13.5 21 12c0-4.28-2.99-7.86-7-8.77v2.06c2.89.86 5 3.54 5 6.71zM4.27 3L3 4.27 7.73 9H3v6h4l5 5v-6.73l4.25 4.25c-.67.52-1.42.93-2.25 1.18v2.06c1.38-.31 2.63-.95 3.69-1.81L19.73 21 21 19.73l-9-9L4.27 3zM12 4L9.91 6.09 12 8.18V4z',
      fullscreen: 'M7 14H5v5h5v-2H7v-3zm-2-4h2V7h3V5H5v5zm12 7h-3v2h5v-5h-2v3zM14 5v2h3v3h2V5h-5z',
      fullscreenExit: 'M5 16h3v3h2v-5H5v2zm3-8H5v2h5V5H8v3zm6 11h2v-3h3v-2h-5v5zm2-11V5h-2v5h5V8h-3z',
      external: 'M19 19H5V5h7V3H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14c1.1 0 2-.9 2-2v-7h-2v7zM14 3v2h3.59l-9.83 9.83 1.41 1.41L19 6.41V10h2V3h-7z'
    };

    function atlasIcon(name, size, extraStyle) {
      var d = ATLAS_ICONS[name] || ATLAS_ICONS.info;
      var sz = size || 16;
      var st = 'width:' + sz + 'px;height:' + sz + 'px;' + (extraStyle || '');
      return '<svg class="atlas-ico" style="' + st + '" viewBox="0 0 24 24" aria-hidden="true"><path d="' + d + '"/></svg>';
    }

    function atlasSpinner(lg) {
      return '<span class="atlas-spinner' + (lg ? ' lg' : '') + '" aria-hidden="true"></span>';
    }

    var POSTER_FALLBACK = 'data:image/svg+xml;charset=UTF-8,' + encodeURIComponent(
      '<svg xmlns="http://www.w3.org/2000/svg" width="300" height="450" viewBox="0 0 300 450">' +
      '<defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0%" stop-color="#1A263B"/><stop offset="100%" stop-color="#0D1525"/></linearGradient></defs>' +
      '<rect width="300" height="450" fill="url(#g)"/>' +
      '<path fill="#4A5E7A" d="M168 186l12 24h-18l-12-24h-12l12 24h-18l-12-24h-12l12 24h-18l-12-24h-6c-6.6 0-12 5.4-12 12v72c0 6.6 5.4 12 12 12h96c6.6 0 12-5.4 12-12v-84h-24z"/>' +
      '</svg>'
    );

    function isEn() {
      return document.documentElement.lang === 'en';
    }
    function t(trText, enText) {
      return isEn() ? enText : trText;
    }

    function stripEmoji(str) {
      return String(str || '').replace(/[\u{1F000}-\u{1FAFF}\u{2600}-\u{27BF}\u{2300}-\u{23FF}\u{FE00}-\u{FE0F}\u{200D}]+/gu, '').replace(/\s{2,}/g, ' ').trim();
    }

    function atlasMonogram(name) {
      var cleaned = String(name || 'TV').replace(/[^\p{L}\p{N}\s]/gu, ' ').trim();
      var parts = cleaned.split(/\s+/).filter(Boolean);
      if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
      return (cleaned.slice(0, 3) || 'TV').toUpperCase();
    }

    function ytInitial(name) {
      var first = String(name || 'Y').trim().match(/[\p{L}\p{N}]/u);
      return first ? first[0].toLocaleUpperCase() : 'Y';
    }

    function ytChannelAvatarMarkup(name, thumbnail, id, action) {
      var tag = action ? 'button' : 'span';
      var attrs = (id ? ' id="' + ytEscape(id) + '"' : '') + (action ? ' type="button" onclick="' + action + '" title="' + ytEscape(name || 'YouTube') + '" aria-label="Open ' + ytEscape(name || 'YouTube') + ' channel"' : ' aria-hidden="true"');
      var image = thumbnail ? '<img class="atlas-yt-channel-image" loading="lazy" src="' + ytEscape(thumbnail) + '" alt="" onerror="this.style.display=\'none\'">' : '';
      return '<' + tag + attrs + ' class="atlas-yt-channel-avatar"><span class="atlas-yt-avatar-letter">' + ytEscape(ytInitial(name)) + '</span>' + image + '</' + tag + '>';
    }

    function ytPublishedTimestamp(video) {
      if (!video || !video.published_at) return 0;
      var timestamp = new Date(video.published_at).getTime();
      return Number.isFinite(timestamp) && new Date(timestamp).getUTCFullYear() >= 1970 ? timestamp : 0;
    }

    function ytPublishedLabel(video) {
      var timestamp = ytPublishedTimestamp(video);
      if (!timestamp) return video.published_text || '';
      var date = new Date(timestamp);
      var elapsed = Math.max(0, Date.now() - date.getTime());
      var minutes = Math.floor(elapsed / 60000);
      var hours = Math.floor(elapsed / 3600000);
      var days = Math.floor(elapsed / 86400000);
      var value, unit;
      if (minutes < 60) { value = Math.max(1, minutes); unit = 'minute'; }
      else if (hours < 24) { value = hours; unit = 'hour'; }
      else if (days < 30) { value = days; unit = 'day'; }
      else if (days < 365) { value = Math.floor(days / 30); unit = 'month'; }
      else { value = Math.floor(days / 365); unit = 'year'; }
      try { return new Intl.RelativeTimeFormat(isEn() ? 'en' : 'tr', { numeric: 'auto' }).format(-value, unit); }
      catch (e) { return date.toLocaleDateString(); }
    }

    function renderMediaSkeletons(count) {
      var n = count || 8;
      var out = '';
      for (var i = 0; i < n; i++) {
        out += '<div class="atlas-skel-card">' +
          '<div class="atlas-skel atlas-skel-poster"></div>' +
          '<div class="atlas-skel-body">' +
            '<div class="atlas-skel atlas-skel-line" style="width:78%;"></div>' +
            '<div class="atlas-skel atlas-skel-line" style="width:45%;height:10px;"></div>' +
          '</div></div>';
      }
      return out;
    }

    function renderLiveSkeletons(count) {
      var n = count || 9;
      var out = '';
      for (var i = 0; i < n; i++) {
        out += '<div class="atlas-skel atlas-skel-live"></div>';
      }
      return out;
    }

    function mediaTypeBadgeHtml(type) {
      if (type === 'anime') return atlasIcon('anime', 12) + '<span>Anime</span>';
      if (type === 'series') return atlasIcon('tv', 12) + '<span>' + t('Dizi', 'Series') + '</span>';
      return atlasIcon('film', 12) + '<span>' + t('Film', 'Movie') + '</span>';
    }

    function resolveProviderIconKey(raw) {
      if (!raw) return 'bolt';
      if (ATLAS_ICONS[raw]) return raw;
      return 'bolt';
    }

    // Set Cmd vs Ctrl key label
    (function() {
      var isMac = /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent || '');
      var modEl = document.getElementById('kbdModKey');
      if (modEl) modEl.textContent = isMac ? 'Cmd' : 'Ctrl';
    })();

    // Multi-User Authentication State
    let isMultiUser = false;
    let currentUser = null;
    let authRequired = false;
    let currentAuthMode = 'login';
    let authToken = localStorage.getItem('anthology_token') || '';
    const ATLAS_ADMIN_TOKEN_KEY = 'atlas_admin_token_v1';
    let atlasAdminToken = localStorage.getItem(ATLAS_ADMIN_TOKEN_KEY) || '';

    function authHeaders() {
      const h = { 'Content-Type': 'application/json' };
      if (authToken) {
        h['Authorization'] = 'Bearer ' + authToken;
      }
      if (atlasAdminToken) {
        h['X-Atlas-Token'] = atlasAdminToken;
      }
      return h;
    }

    (function() {
      var origFetch = window.fetch;
      if (typeof origFetch !== 'function') return;
      window.fetch = function(input, init) {
        var urlStr = (typeof input === 'string') ? input : (input && input.url ? input.url : '');
        if (atlasAdminToken && urlStr.indexOf('/api/') >= 0) {
          init = init ? Object.assign({}, init) : {};
          if (init.headers instanceof Headers) {
            if (!init.headers.has('X-Atlas-Token')) init.headers.set('X-Atlas-Token', atlasAdminToken);
          } else {
            var hdrs = Object.assign({}, init.headers || {});
            if (!hdrs['X-Atlas-Token']) hdrs['X-Atlas-Token'] = atlasAdminToken;
            init.headers = hdrs;
          }
        }
        return origFetch.call(window, input, init).then(function(resp) {
          if (resp && resp.status === 403 && resp.headers && resp.headers.get('X-Atlas-Admin-Required') === '1') {
            var msg = isEn()
              ? 'Admin API token required — open the top-right Appearance menu to enter X-Atlas-Token.'
              : 'Yönetici API anahtarı gerekli — sağ üst menüden X-Atlas-Token girin.';
            if (typeof showToast === 'function') showToast(msg, 'lock');
          } else if (resp && resp.status === 429) {
            var rmsg = isEn()
              ? 'Too many failed auth attempts — please wait a few minutes.'
              : 'Çok fazla başarısız deneme — lütfen birkaç dakika bekleyin.';
            if (typeof showToast === 'function') showToast(rmsg, 'warn');
          }
          return resp;
        });
      };
    })();

    // Material 3 Ripple Effect Implementation
    document.addEventListener('pointerdown', (e) => {
      const target = e.target.closest('.m3-ripple-container, .m3-pill-btn, .m3-filter-chip, .m3-card-btn, .m3-rail-item, .m3-bottom-item, .m3-icon-btn, .m3-media-card');
      if (!target) return;
      
      const rect = target.getBoundingClientRect();
      const circle = document.createElement('span');
      const diameter = Math.max(rect.width, rect.height);
      const radius = diameter / 2;
      
      circle.style.width = circle.style.height = diameter + 'px';
      circle.style.left = (e.clientX - rect.left - radius) + 'px';
      circle.style.top = (e.clientY - rect.top - radius) + 'px';
      circle.classList.add('m3-ripple-wave');
      
      const existing = target.getElementsByClassName('m3-ripple-wave')[0];
      if (existing) existing.remove();
      
      target.appendChild(circle);
      setTimeout(() => circle.remove(), 580);
    });

    // Hotkeys: Cmd/Ctrl+K search, Escape close all dialogs, Left/Right zap live channel
    window.addEventListener('keydown', (e) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        switchTab('search');
        const input = document.getElementById('searchInput');
        if (input) { input.focus(); input.select(); }
      }
      if (e.key === 'Escape') {
        closeSourceModal();
        closeConnectModal();
        closeLivePlayerModal();
        closeLiveSourceModal();
        if (typeof closeExtraSourcesModal === 'function') closeExtraSourcesModal();
        if (typeof closeEditChannelModal === 'function') closeEditChannelModal();
        if (typeof closeVersionInfo === 'function') closeVersionInfo();
        if (!authRequired) closeAuthModal();
      }
      var lpModal = document.getElementById('livePlayerModal');
      if (lpModal && lpModal.classList.contains('open')) {
        var tag = (document.activeElement && document.activeElement.tagName) || '';
        if (tag !== 'INPUT' && tag !== 'TEXTAREA') {
          if (e.key === 'ArrowLeft') { e.preventDefault(); zapLiveChannel(-1); }
          if (e.key === 'ArrowRight') { e.preventDefault(); zapLiveChannel(1); }
        }
      }
    });

    function escapeHtml(str) {
      if (!str) return '';
      return String(str).replace(/[&<>"']/g, s => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'})[s]);
    }

    function getReachableBaseOrigin() {
      const loc = window.location.origin;
      if ((loc.includes('127.0.0.1') || loc.includes('localhost')) && serverLanInfo && serverLanInfo.primary_url) {
        return serverLanInfo.primary_url;
      }
      return loc;
    }

    function updateOverviewCounters(data) {
      if (!data) return;
      var setTxt = function(id, val) {
        var el = document.getElementById(id);
        if (el && val !== undefined && val !== null) el.textContent = String(val);
      };
      setTxt('ovLiveCount', data.live_channels_count);
      setTxt('ovRadioCount', data.radio_stations_count);
      setTxt('ovMediaCount', data.local_media_count);
      setTxt('mrRadioCountBadge', data.radio_stations_count);
      setTxt('mrMediaCountBadge', data.local_media_count);
      setTxt('ovLibCount', data.library_count);
      setTxt('ovProvCount', data.providers_count !== undefined ? data.providers_count : data.provider_count);
      if (data.version) {
        var vb = document.getElementById('atlasVersionBadge');
        if (vb) { vb.textContent = 'v' + String(data.version).replace(/^v/i, ''); vb.style.display = 'inline-flex'; }
      }
      var tlsB = document.getElementById('atlasTlsBadge');
      if (tlsB) {
        var tlsOn = !!data.tls_enabled || window.location.protocol === 'https:';
        tlsB.style.display = tlsOn ? 'inline-flex' : 'none';
      }
      updateAtlasAdminTokenUI();
    }

    function closeVersionInfo() {
      var modal = document.getElementById('atlasVersionModal');
      if (modal) modal.classList.remove('open');
    }

    async function openVersionInfo() {
      var modal = document.getElementById('atlasVersionModal');
      if (modal) modal.classList.add('open');
      var status = document.getElementById('atlasVersionInfoStatus');
      if (status) status.textContent = t('Çalışan sunucu bilgileri alınıyor…', 'Loading running server build details…');
      try {
        var response = await fetch('/api/status', { headers: authHeaders(), cache: 'no-store' });
        if (!response.ok) throw new Error('status ' + response.status);
        var data = await response.json();
        serverStatusInfo = data || null;
        var version = data && data.version ? String(data.version).replace(/^v/i, '') : '';
        var versionLabel = document.getElementById('atlasVersionInfoVersion');
        if (versionLabel) versionLabel.textContent = version ? 'v' + version : t('Bilinmiyor', 'Unknown');
        var badge = document.getElementById('atlasVersionBadge');
        if (badge && version) { badge.textContent = 'v' + version; badge.style.display = 'inline-flex'; }
        var revision = data && data.build_revision ? String(data.build_revision) : '';
        var revisionLabel = document.getElementById('atlasVersionInfoRevision');
        if (revisionLabel) revisionLabel.textContent = revision ? revision.slice(0, 12) : t('Derlemeye eklenmemiş', 'Not embedded');
        var timeLabel = document.getElementById('atlasVersionInfoTime');
        if (timeLabel) timeLabel.textContent = data && data.build_time ? String(data.build_time) : t('Derlemeye eklenmemiş', 'Not embedded');
        var goLabel = document.getElementById('atlasVersionInfoGo');
        if (goLabel) goLabel.textContent = data && data.go_version ? String(data.go_version) : t('Bilinmiyor', 'Unknown');
        var modifiedLabel = document.getElementById('atlasVersionInfoModified');
        if (modifiedLabel) {
          modifiedLabel.textContent = data && typeof data.build_modified === 'boolean'
            ? (data.build_modified ? t('Değiştirilmiş', 'Modified') : t('Temiz', 'Clean'))
            : t('Bilinmiyor', 'Unknown');
        }
        if (status) status.textContent = t('Bilgiler çalışan sunucudan yenilendi.', 'Details refreshed from the running server.');
      } catch (error) {
        if (status) status.textContent = t('Sunucu derleme bilgileri alınamadı.', 'Could not load server build details.');
      }
    }

    async function loadServerStatus() {
      try {
        const res = await fetch('/api/status', { headers: authHeaders() });
        const data = await res.json();
        serverStatusInfo = data || null;
        if (data && data.lan) {
          serverLanInfo = data.lan;
        }
        if (data && data.multi_user !== undefined) {
          isMultiUser = !!data.multi_user;
        }
        if (data && data.ui_prefs) {
          initWebUIPrefs(data.ui_prefs);
        }
        updateOverviewCounters(data);
      } catch (e) {}
    }

    async function checkAuthMe() {
      try {
        const res = await fetch('/api/auth/me', { headers: authHeaders() });
        const data = await res.json();
        isMultiUser = !!data.multi_user;
        if (data.user && data.user.username && data.user.username !== 'local') {
          currentUser = data.user;
          authRequired = false;
        } else {
          currentUser = null;
        }
        updateUserHeader();
      } catch (e) {
        currentUser = null;
        updateUserHeader();
      }
    }

    function updateUserHeader() {
      const topBox = document.getElementById('topUserHeaderBox');
      const railBox = document.getElementById('railUserHeaderBox');
      
      const userHtml = (!isMultiUser)
        ? ''
        : (currentUser
            ? '<div style="display:flex; align-items:center; gap:8px;">' +
                '<span class="m3-pill-btn" style="height:36px; padding:0 12px; font-size:12px; border-color:var(--md-sys-color-primary);">' +
                  atlasIcon('user', 15) + '<strong>' + escapeHtml(currentUser.username) + '</strong>' +
                '</span>' +
                '<button class="m3-icon-btn" onclick="handleLogout()" title="' + t('Çıkış Yap', 'Sign Out') + '">' +
                  '<svg class="m3-icon" viewBox="0 0 24 24"><path d="M17 7l-1.41 1.41L18.17 11H8v2h10.17l-2.58 2.58L17 17l5-5zM4 5h8V3H4c-1.1 0-2 .9-2 2v14c0 1.1.9 2 2 2h8v-2H4V5z"/></svg>' +
                '</button>' +
              '</div>'
            : '<button class="m3-pill-btn primary m3-ripple-container" onclick="openAuthModal(\'login\', false)" style="height:36px; padding:0 14px; font-size:12.5px;">' + t('Giriş Yap', 'Sign In') + '</button>'
          );

      if (topBox) topBox.innerHTML = userHtml;
      if (railBox) {
        if (!isMultiUser) {
          railBox.innerHTML = '';
        } else if (currentUser) {
          railBox.innerHTML = '<button class="m3-icon-btn m3-ripple-container" onclick="handleLogout()" title="' + escapeHtml(currentUser.username) + ' (Çıkış)">' +
            '<svg class="m3-icon" viewBox="0 0 24 24"><path d="M12 12c2.21 0 4-1.79 4-4s-1.79-4-4-4-4 1.79-4 4 1.79 4 4 4zm0 2c-2.67 0-8 1.34-8 4v2h16v-2c0-2.66-5.33-4-8-4z"/></svg>' +
          '</button>';
        } else {
          railBox.innerHTML = '<button class="m3-icon-btn m3-ripple-container" onclick="openAuthModal(\'login\', false)" title="Giriş Yap">' +
            '<svg class="m3-icon" viewBox="0 0 24 24"><path d="M12 12c2.21 0 4-1.79 4-4s-1.79-4-4-4-4 1.79-4 4 1.79 4 4 4zm0 2c-2.67 0-8 1.34-8 4v2h16v-2c0-2.66-5.33-4-8-4z"/></svg>' +
          '</button>';
        }
      }
    }

    function openAuthModal(mode = 'login', required = false) {
      authRequired = required;
      document.getElementById('authModalClose').style.display = required ? 'none' : 'flex';
      switchAuthMode(mode);
      document.getElementById('authErrorMsg').style.display = 'none';
      document.getElementById('authModal').classList.add('open');
      setTimeout(() => document.getElementById('authUsername').focus(), 120);
    }

    function closeAuthModal() {
      if (authRequired && !currentUser) return;
      document.getElementById('authModal').classList.remove('open');
    }

    function switchAuthMode(mode) {
      currentAuthMode = mode;
      const isLogin = mode === 'login';
      document.getElementById('authTabLogin').classList.toggle('active', isLogin);
      document.getElementById('authTabRegister').classList.toggle('active', !isLogin);
      document.getElementById('authModalTitle').textContent = isLogin ? 'Atlas Girişi' : 'Yeni Hesap Oluştur';
      document.getElementById('authSubmitText').textContent = isLogin ? 'Giriş Yap' : 'Hesap Oluştur ve Başla';
      document.getElementById('authErrorMsg').style.display = 'none';
    }

    async function handleAuthSubmit(e) {
      e.preventDefault();
      const u = document.getElementById('authUsername').value.trim();
      const p = document.getElementById('authPassword').value;
      const errEl = document.getElementById('authErrorMsg');
      errEl.style.display = 'none';

      const endpoint = currentAuthMode === 'login' ? '/api/auth/login' : '/api/auth/register';
      try {
        const res = await fetch(endpoint, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ username: u, password: p })
        });
        const data = await res.json();
        if (!res.ok || data.error) {
          errEl.textContent = data.error || 'İşlem başarısız oldu.';
          errEl.style.display = 'block';
          return;
        }

        if (data.token) {
          authToken = data.token;
          localStorage.setItem('anthology_token', authToken);
        }
        currentUser = data.user;
        authRequired = false;
        updateUserHeader();
        if (currentTab === 'settings') renderSettingsPage();
        closeAuthModal();
        showToast(t('Hoş geldiniz, ', 'Welcome, ') + currentUser.username + '!', 'user');
        await loadLibrary();
      } catch (err) {
        errEl.textContent = 'Sunucuya bağlanırken hata oluştu.';
        errEl.style.display = 'block';
      }
    }

    async function handleLogout() {
      try {
        await fetch('/api/auth/logout', { method: 'POST', headers: authHeaders() });
      } catch (e) {}
      authToken = '';
      localStorage.removeItem('anthology_token');
      currentUser = null;
      updateUserHeader();
      if (currentTab === 'settings') renderSettingsPage();
      showToast(t('Oturum kapatıldı.', 'Signed out.'), 'check');
      if (isMultiUser) {
        libraryItems = [];
        updateLibraryBadges(0);
        renderLibrary();
        openAuthModal('login', true);
      }
    }

    function openConnectModal() {
      const baseOrigin = getReachableBaseOrigin();
      const vlcCode = document.getElementById('connectVlcCode');
      const liveCode = document.getElementById('connectLiveCode');
      const epgCode = document.getElementById('connectEpgCode');
      const radioCode = document.getElementById('connectRadioCode');
      const mediaCode = document.getElementById('connectMediaCode');
      const davCode = document.getElementById('connectDavCode');
      const vlcTokenBtn = document.getElementById('btnCopyVlcToken');
      const scheme = baseOrigin.startsWith('https://') ? 'https://' : 'http://';

      if (liveCode) liveCode.textContent = baseOrigin + '/live.m3u';
      if (epgCode) epgCode.textContent = baseOrigin + '/guide.xml.gz';
      if (radioCode) radioCode.textContent = baseOrigin + '/radio.m3u';
      if (mediaCode) mediaCode.textContent = baseOrigin + '/media.m3u';

      if (isMultiUser && currentUser) {
        if (vlcCode) {
          const hostPort = baseOrigin.replace(/^https?:\/\//i, '');
          vlcCode.innerHTML = scheme + '<strong style="color:var(--md-sys-color-primary);">' + escapeHtml(currentUser.username) + ':&lt;password&gt;</strong>@' + hostPort + '/playlist.m3u';
        }
        if (davCode) {
          davCode.innerHTML = escapeHtml(baseOrigin) + '/dav/<br><span style="font-size:11px; color:var(--md-sys-color-on-surface-variant);">' +
            t('Kullanıcı: ', 'User: ') + '<strong style="color:var(--md-sys-color-primary);">' + escapeHtml(currentUser.username) + '</strong></span>';
        }
        if (vlcTokenBtn) {
          vlcTokenBtn.style.display = authToken ? 'inline-block' : 'none';
        }
      } else {
        if (vlcCode) {
          vlcCode.textContent = baseOrigin + '/playlist.m3u';
        }
        if (davCode) {
          davCode.textContent = baseOrigin + '/dav/';
        }
        if (vlcTokenBtn) {
          vlcTokenBtn.style.display = 'none';
        }
      }
      document.getElementById('connectModal').classList.add('open');
    }

    function closeConnectModal() {
      document.getElementById('connectModal').classList.remove('open');
    }

    function copyVlcTokenPlaylist() {
      if (!authToken) return;
      const url = getReachableBaseOrigin() + '/playlist.m3u?token=' + encodeURIComponent(authToken);
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(url).then(() => showToast(t('Tokenli VLC linki kopyalandı!', 'Tokenized VLC link copied!'), 'copy'));
      } else {
        prompt('VLC M3U URL:', url);
      }
    }

    function copyEndpointPath(pathSuffix, msg) {
      const base = getReachableBaseOrigin();
      const scheme = base.startsWith('https://') ? 'https://' : 'http://';
      let txt = base + pathSuffix;
      if (isMultiUser && currentUser && pathSuffix === '/playlist.m3u') {
        txt = scheme + encodeURIComponent(currentUser.username) + ':password@' + base.replace(/^https?:\/\//i, '') + pathSuffix;
      }
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(txt).then(() => showToast(msg, 'copy'));
      } else {
        prompt(t('Aşağıdaki adresi kopyalayın:', 'Copy URL:'), txt);
      }
    }

    function openInVLC(streamUrl, title) {
      const ua = navigator.userAgent || '';
      const isAndroid = /Android/i.test(ua);
      const isIOS = /iPad|iPhone|iPod/i.test(ua) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);

      showToast((title || t('Medya', 'Media')) + t(' VLC uygulamasında açılıyor...', ' opening in VLC...'), 'play');

      if (isAndroid) {
        const noScheme = streamUrl.replace(/^https?:\/\//i, '');
        const scheme = streamUrl.startsWith('https://') ? 'https' : 'http';
        const fallbackVlc = 'vlc://' + streamUrl;
        const intentUrl = 'intent://' + noScheme +
          '#Intent;scheme=' + scheme +
          ';type=video/*;package=org.videolan.vlc' +
          (title ? ';S.title=' + encodeURIComponent(title) : '') +
          ';S.browser_fallback_url=' + encodeURIComponent(fallbackVlc) +
          ';end';
        window.location.href = intentUrl;
        return;
      }

      if (isIOS) {
        window.location.href = 'vlc-x-callback://x-callback-url/stream?url=' + encodeURIComponent(streamUrl);
        return;
      }

      // Desktop browsers can silently ignore vlc:// when VLC has not registered
      // its URL handler. Keep the Atlas tab available and offer a usable network-
      // stream URL instead of making the click appear to do nothing.
      var vlcOpened = false;
      var markVlcOpened = function() { vlcOpened = true; };
      window.addEventListener('blur', markVlcOpened, { once: true });
      window.location.href = 'vlc://' + streamUrl;
      window.setTimeout(function() {
        window.removeEventListener('blur', markVlcOpened);
        if (vlcOpened || document.visibilityState !== 'visible' || !document.hasFocus()) return;
        var fallbackMessage = t(
          'VLC otomatik açılmadı. VLC içinde Ctrl+N (Ağ Akışı Aç) seçip bu adresi yapıştırın:',
          'VLC did not launch. In VLC, press Ctrl+N (Open Network Stream) and paste this URL:'
        );
        window.prompt(fallbackMessage, streamUrl);
      }, 1800);
    }

    function openFullPlaylistInVLC() {
      let playlistUrl = getReachableBaseOrigin() + '/playlist.m3u';
      if (isMultiUser && authToken) {
        playlistUrl += '?token=' + encodeURIComponent(authToken);
      }
      openInVLC(playlistUrl, 'Atlas Kütüphanesi');
    }

    function atlasFormatPlayerTime(value) {
      if (!Number.isFinite(value) || value < 0) return '0:00';
      var seconds = Math.floor(value);
      var hours = Math.floor(seconds / 3600);
      var minutes = Math.floor((seconds % 3600) / 60);
      var remainder = seconds % 60;
      return hours ? hours + ':' + String(minutes).padStart(2, '0') + ':' + String(remainder).padStart(2, '0') : minutes + ':' + String(remainder).padStart(2, '0');
    }

    function atlasInstallCustomVideoControls() {
      if (atlasVideoControlsInitialized) return;
      atlasVideoControlsInitialized = true;
      document.querySelectorAll('video').forEach(function(video) {
        if (video.dataset.atlasControls === '1') return;
        video.dataset.atlasControls = '1';
        video.controls = false;
        video.removeAttribute('controls');
        video.setAttribute('playsinline', '');
        var stage = document.createElement('div');
        stage.className = 'atlas-custom-video-stage';
        stage.tabIndex = 0;
        stage.setAttribute('role', 'group');
        stage.setAttribute('aria-label', t('Video player controls', 'Video player controls'));
        video.parentNode.insertBefore(stage, video);
        stage.appendChild(video);

        var controls = document.createElement('div');
        controls.className = 'atlas-video-controls';
        var play = document.createElement('button');
        play.type = 'button'; play.className = 'atlas-video-control-btn';
        play.title = t('Oynat / Duraklat', 'Play / Pause');
        play.setAttribute('aria-label', play.title);
        play.innerHTML = atlasIcon('play', 18);
        var current = document.createElement('span'); current.className = 'atlas-video-time'; current.textContent = '0:00';
        var seek = document.createElement('input'); seek.type = 'range'; seek.className = 'atlas-video-seek'; seek.min = '0'; seek.max = '1000'; seek.value = '0';
        seek.setAttribute('aria-label', t('Video position', 'Video position'));
        var duration = document.createElement('span'); duration.className = 'atlas-video-time'; duration.textContent = '0:00';
        var mute = document.createElement('button'); mute.type = 'button'; mute.className = 'atlas-video-control-btn';
        mute.title = t('Sessiz', 'Mute'); mute.setAttribute('aria-label', mute.title); mute.innerHTML = atlasIcon('volume', 17);
        var volume = document.createElement('input'); volume.type = 'range'; volume.className = 'atlas-video-volume'; volume.min = '0'; volume.max = '1'; volume.step = '0.05'; volume.value = String(video.volume);
        volume.setAttribute('aria-label', t('Volume', 'Volume'));
        var rate = document.createElement('select'); rate.className = 'atlas-video-settings'; rate.title = t('Oynatma hızı', 'Playback speed'); rate.setAttribute('aria-label', rate.title);
        [['0.75','0.75×'],['1','1×'],['1.25','1.25×'],['1.5','1.5×'],['2','2×']].forEach(function(entry) { var option=document.createElement('option'); option.value=entry[0]; option.textContent=entry[1]; rate.appendChild(option); });
        rate.value = '1';
        var fullscreen = document.createElement('button'); fullscreen.type = 'button'; fullscreen.className = 'atlas-video-control-btn';
        fullscreen.title = t('Tam ekran', 'Fullscreen'); fullscreen.setAttribute('aria-label', fullscreen.title); fullscreen.innerHTML = atlasIcon('fullscreen', 18);
        controls.append(play, current, seek, duration, mute, volume, rate, fullscreen);
        stage.appendChild(controls);
        var framePreview = document.createElement('div');
        framePreview.className = 'atlas-frame-preview';
        framePreview.setAttribute('aria-hidden', 'true');
        var previewCanvas = document.createElement('canvas');
        previewCanvas.width = 320; previewCanvas.height = 180;
        var previewLabel = document.createElement('span');
        framePreview.append(previewCanvas, previewLabel);
        stage.appendChild(framePreview);
        var previewVideo = document.createElement('video');
        previewVideo.className = 'atlas-frame-preview-source';
        previewVideo.muted = true; previewVideo.volume = 0; previewVideo.preload = 'none';
        previewVideo.setAttribute('playsinline', '');
        previewVideo.crossOrigin = 'anonymous';
        document.body.appendChild(previewVideo);
        var previewHls = null;
        var previewSource = '';
        var previewReady = false;
        var previewTarget = 0;
        var previewToken = 0;
        var previewTimer = null;
        var previewLastSeek = 0;
        video._atlasFramePreview = { release: function() {
          ++previewToken;
          if (previewHls) { previewHls.destroy(); previewHls = null; }
          previewReady = false; previewSource = '';
          previewVideo.pause(); previewVideo.removeAttribute('src'); previewVideo.load();
          hideFramePreview();
        }};

        function hideFramePreview() { framePreview.classList.remove('visible'); }
        function drawFramePreview() {
          if (!framePreview.classList.contains('visible') || previewVideo.readyState < 2) return;
          try {
            var context = previewCanvas.getContext('2d');
            context.drawImage(previewVideo, 0, 0, previewCanvas.width, previewCanvas.height);
          } catch (e) { hideFramePreview(); }
        }
        function seekFramePreview() {
          if (!previewReady || !Number.isFinite(previewVideo.duration) || previewVideo.duration <= 0) return;
          var target = Math.max(0, Math.min(previewTarget, Math.max(0, previewVideo.duration - 0.1)));
          if (Math.abs(previewVideo.currentTime - target) < 0.35 && previewVideo.readyState >= 2) { drawFramePreview(); return; }
          try { previewVideo.currentTime = target; } catch (e) {}
        }
        function prepareFramePreviewSource(source) {
          if (!source || source === previewSource) return;
          previewSource = source;
          previewReady = false;
          var token = ++previewToken;
          if (previewHls) { previewHls.destroy(); previewHls = null; }
          previewVideo.pause(); previewVideo.removeAttribute('src'); previewVideo.load();
          previewVideo.onloadedmetadata = function() { if (token === previewToken) { previewReady = true; seekFramePreview(); } };
          previewVideo.onseeked = function() { if (token === previewToken) drawFramePreview(); };
          var isHls = video.dataset.atlasPreviewFormat === 'hls' || /\.m3u8(?:[?#]|$)/i.test(source);
          if (isHls && window.Hls && Hls.isSupported()) {
            previewHls = new Hls({ enableWorker: true, maxBufferLength: 2, maxMaxBufferLength: 3, backBufferLength: 0 });
            previewHls.on(Hls.Events.MANIFEST_PARSED, function() { if (token === previewToken) { previewReady = true; seekFramePreview(); } });
            previewHls.loadSource(source);
            previewHls.attachMedia(previewVideo);
          } else {
            previewVideo.src = source;
            previewVideo.load();
          }
        }
        function showFramePreview(event) {
          if (video.dataset.atlasLive === '1' || seek.disabled || !Number.isFinite(video.duration) || video.duration <= 0) { hideFramePreview(); return; }
          var bounds = seek.getBoundingClientRect();
          if (!bounds.width) return;
          var ratio = Math.max(0, Math.min(1, (event.clientX - bounds.left) / bounds.width));
          previewTarget = ratio * video.duration;
          var stageBounds = stage.getBoundingClientRect();
          framePreview.style.left = Math.max(92, Math.min(stageBounds.width - 92, event.clientX - stageBounds.left)) + 'px';
          framePreview.style.bottom = (controls.offsetHeight + 12) + 'px';
          previewLabel.textContent = atlasFormatPlayerTime(previewTarget);
          framePreview.classList.add('visible');
          var source = video.dataset.atlasPreviewSource || video.currentSrc || video.src;
          if (!source) { hideFramePreview(); return; }
          prepareFramePreviewSource(source);
          var now = Date.now();
          if (now - previewLastSeek < 120) {
            window.clearTimeout(previewTimer);
            previewTimer = window.setTimeout(seekFramePreview, 120);
          } else {
            previewLastSeek = now;
            seekFramePreview();
          }
        }
        seek.addEventListener('pointermove', showFramePreview);
        seek.addEventListener('pointerleave', hideFramePreview);
        stage.addEventListener('pointerleave', hideFramePreview);

        function updatePlayButton() { play.innerHTML = atlasIcon(video.paused ? 'play' : 'pause', 18); }
        function updateTime() {
          current.textContent = atlasFormatPlayerTime(video.currentTime);
          duration.textContent = atlasFormatPlayerTime(video.duration);
          seek.value = Number.isFinite(video.duration) && video.duration > 0 ? String(Math.round(video.currentTime / video.duration * 1000)) : '0';
          seek.disabled = !Number.isFinite(video.duration) || video.duration <= 0;
        }
        function updateVolume() {
          mute.innerHTML = atlasIcon(video.muted || video.volume === 0 ? 'volumeOff' : 'volume', 17);
          volume.value = String(video.muted ? 0 : video.volume);
        }
        play.addEventListener('click', function() { if (video.paused) video.play().catch(function() {}); else video.pause(); });
        mute.addEventListener('click', function() { video.muted = !video.muted; updateVolume(); });
        volume.addEventListener('input', function() { video.volume = Number(volume.value); video.muted = video.volume === 0; updateVolume(); });
        seek.addEventListener('input', function() { if (Number.isFinite(video.duration)) video.currentTime = Number(seek.value) / 1000 * video.duration; });
        rate.addEventListener('change', function() { video.playbackRate = Number(rate.value) || 1; });
        function updateFullscreenButton() {
          var isFullscreen = document.fullscreenElement === stage || document.webkitFullscreenElement === stage;
          fullscreen.innerHTML = atlasIcon(isFullscreen ? 'fullscreenExit' : 'fullscreen', 18);
          fullscreen.title = isFullscreen ? t('Tam ekrandan çık', 'Exit fullscreen') : t('Tam ekran', 'Fullscreen');
          fullscreen.setAttribute('aria-label', fullscreen.title);
        }
        fullscreen.addEventListener('click', function() {
          var target = stage;
          if (document.fullscreenElement || document.webkitFullscreenElement) {
            var exitFullscreen = document.exitFullscreen || document.webkitExitFullscreen;
            if (exitFullscreen) {
              var exitPromise = exitFullscreen.call(document);
              if (exitPromise && exitPromise.catch) exitPromise.catch(function() {});
            }
          } else if (target.requestFullscreen) {
            var fullscreenPromise = target.requestFullscreen();
            if (fullscreenPromise && fullscreenPromise.catch) fullscreenPromise.catch(function() {});
          } else if (video.webkitEnterFullscreen) video.webkitEnterFullscreen();
        });
        document.addEventListener('fullscreenchange', updateFullscreenButton);
        document.addEventListener('webkitfullscreenchange', updateFullscreenButton);
        function markActiveVideo() { window.atlasActiveVideo = video; }
        stage.addEventListener('pointerdown', markActiveVideo);
        video.addEventListener('play', function() { markActiveVideo(); updatePlayButton(); });
        video.addEventListener('pause', updatePlayButton);
        video.addEventListener('timeupdate', updateTime); video.addEventListener('durationchange', updateTime); video.addEventListener('volumechange', updateVolume);
        video.addEventListener('emptied', function() { if (video._atlasFramePreview) video._atlasFramePreview.release(); });
        video.addEventListener('click', function() { markActiveVideo(); if (video.paused) video.play().catch(function() {}); else video.pause(); });
        stage.addEventListener('keydown', function(event) {
          if (event.target && /INPUT|SELECT|BUTTON/.test(event.target.tagName)) return;
          if (event.code === 'Space') { event.preventDefault(); if (video.paused) video.play().catch(function() {}); else video.pause(); }
          else if (event.key === 'ArrowRight' && Number.isFinite(video.duration)) video.currentTime = Math.min(video.duration, video.currentTime + 10);
          else if (event.key === 'ArrowLeft') video.currentTime = Math.max(0, video.currentTime - 10);
          else if (event.key === 'ArrowUp') video.volume = Math.min(1, video.volume + 0.05);
          else if (event.key === 'ArrowDown') video.volume = Math.max(0, video.volume - 0.05);
        });
        var idleTimer;
        stage.addEventListener('pointermove', function() {
          stage.classList.remove('atlas-controls-idle');
          window.clearTimeout(idleTimer);
          if (!video.paused) idleTimer = window.setTimeout(function() { stage.classList.add('atlas-controls-idle'); }, 2400);
        });
        updatePlayButton(); updateTime(); updateVolume();
      });
    }

    function buildCatalogStreamURL(item, options) {
      options = options || {};
      var params = new URLSearchParams({
        type: item.type || 'movie',
        tmdb_id: String(item.tmdb_id || ''),
        title: item.title || '',
        original_title: item.original_title || '',
        year: item.year || '',
        season: String(options.season || 1),
        episode: String(options.episode || 1),
        provider: options.provider || item.selected_provider || 'auto',
        audio: options.audio || 'auto',
        quality: options.quality || 'auto'
      });
      if (isMultiUser && authToken) params.set('token', authToken);
      return '/stream/resolve?' + params.toString();
    }

    function openAtlasCatalogPlayer(item, options) {
      if (!item) return;
      options = options || {};
      var page = document.getElementById('atlasCatalogPlayerPage');
      var video = document.getElementById('atlasCatalogPlayerVideo');
      var status = document.getElementById('atlasCatalogPlayerStatus');
      var requestId = ++atlasCatalogRequest;
      if (!video.paused) video.pause();
      saveWatchProgress(true);
      var streamURL = buildCatalogStreamURL(item, options);
      atlasActiveWatchItem = { tmdb_id:Number(item.tmdb_id || item.id), title:item.title || '', original_title:item.original_title || item.title || '', year:item.year || '', type:item.type || 'movie', poster_url:item.poster_url || '', backdrop_url:item.backdrop_url || '', overview:item.overview || '', selected_provider:options.provider || item.selected_provider || 'auto', season:item.type === 'movie' ? 0 : Number(options.season || 1), episode:item.type === 'movie' ? 0 : Number(options.episode || 1) };
      atlasHistoryWriteAt = 0;
      video.ontimeupdate = function() { saveWatchProgress(false); };
      video.onpause = function() { saveWatchProgress(true); };
      video.onended = function() { saveWatchProgress(true); };
      video.onloadedmetadata = function() {
        var key = String(atlasActiveWatchItem.type) + ':' + String(atlasActiveWatchItem.tmdb_id) + ':' + String(atlasActiveWatchItem.season || 0) + ':' + String(atlasActiveWatchItem.episode || 0);
        var saved = getWatchHistory().find(function(x){ return x.key === key; });
        if (saved && saved.position > 15 && video.duration && saved.position < video.duration - 30) {
          video.currentTime = saved.position;
          status.textContent = t('Kaldığınız yerden devam ediliyor.', 'Resuming from your saved position.');
        }
      };
      var episodeLabel = item.type === 'movie' ? '' : 'S' + String(options.season || 1).padStart(2, '0') + 'E' + String(options.episode || 1).padStart(2, '0');
      document.getElementById('atlasCatalogPlayerTitle').textContent = item.title + (item.year ? ' (' + item.year + ')' : '');
      document.getElementById('atlasCatalogPlayerSubtitle').textContent = episodeLabel ? t('Bölüm ', 'Episode ') + episodeLabel : t('Tarayıcı oynatıcısı', 'Browser player');
      page.hidden = false;
      document.body.style.overflow = 'hidden';
      status.classList.remove('error');
      status.textContent = t('Kaynak bulunuyor ve tarayıcı oynatıcısı hazırlanıyor…', 'Finding a source and preparing the browser player…');
      atlasCatalogVlcURL = streamURL;
      video.dataset.atlasPreviewSource = streamURL;
      delete video.dataset.atlasPreviewFormat;
      if (!video.dataset.atlasControls) atlasInstallCustomVideoControls();
      document.querySelectorAll('video').forEach(function(other) { if (other !== video) other.pause(); });
      if (atlasCatalogHls) { atlasCatalogHls.destroy(); atlasCatalogHls = null; }
      video.pause(); video.removeAttribute('src'); video.load();
      fetch(streamURL, { method: 'HEAD', headers: authHeaders() }).then(function(response) {
        if (requestId !== atlasCatalogRequest) return;
        if (!response.ok) throw new Error(t('Bu başlık için tarayıcıda oynatılabilir kaynak bulunamadı.', 'No playable browser source was found for this title.'));
        var contentType = (response.headers.get('Content-Type') || '').toLowerCase();
        video.dataset.atlasPreviewFormat = contentType.indexOf('mpegurl') !== -1 ? 'hls' : 'direct';
        if (contentType.indexOf('mpegurl') !== -1) {
          if (window.Hls && Hls.isSupported()) {
            atlasCatalogHls = new Hls({ enableWorker: true });
            atlasCatalogHls.loadSource(streamURL);
            atlasCatalogHls.attachMedia(video);
            atlasCatalogHls.on(Hls.Events.MANIFEST_PARSED, function() {
              if (requestId !== atlasCatalogRequest) return;
              status.textContent = getLocalCustomization().autoplay ? t('Akış hazır. Oynatılıyor…', 'Stream ready. Starting playback…') : t('Akış hazır. Oynatmak için başlat düğmesine basın.', 'Stream ready. Press play to start.');
              if (getLocalCustomization().autoplay) video.play().catch(function() {});
            });
            atlasCatalogHls.on(Hls.Events.ERROR, function(event, data) {
              if (requestId === atlasCatalogRequest && data && data.fatal) {
                status.classList.add('error');
                status.textContent = t('Bu kaynak tarayıcıda açılamadı (kodek, DRM veya sağlayıcı kısıtlaması). VLC seçeneğini deneyin.', 'This source cannot play in the browser (codec, DRM, or provider restriction). Try the VLC option.');
              }
            });
          } else if (video.canPlayType('application/vnd.apple.mpegurl')) {
            status.textContent = getLocalCustomization().autoplay ? t('Akış hazır. Oynatılıyor…', 'Stream ready. Starting playback…') : t('Akış hazır. Oynatmak için başlat düğmesine basın.', 'Stream ready. Press play to start.');
            video.src = streamURL;
            if (getLocalCustomization().autoplay) video.play().catch(function() {});
          } else {
            throw new Error(t('Bu tarayıcı HLS oynatmayı desteklemiyor. VLC seçeneğini deneyin.', 'This browser does not support HLS playback. Try the VLC option.'));
          }
        } else {
          status.textContent = getLocalCustomization().autoplay ? t('Akış hazır. Oynatılıyor…', 'Stream ready. Starting playback…') : t('Akış hazır. Oynatmak için başlat düğmesine basın.', 'Stream ready. Press play to start.');
          video.src = streamURL;
          if (getLocalCustomization().autoplay) video.play().catch(function() {});
        }
      }).catch(function(error) {
        if (requestId !== atlasCatalogRequest) return;
        status.classList.add('error');
        status.textContent = error.message || t('Tarayıcı oynatıcısı kaynağı açamadı.', 'The browser player could not open this source.');
      });
    }

    let atlasCatalogVlcURL = '';
    let atlasActiveWatchItem = null;
    let atlasCurrentDetail = null;
    let atlasHistoryWriteAt = 0;

    function atlasWatchStorageKey() {
      return 'atlas-watch-history-v1-' + (currentUser && currentUser.id ? currentUser.id : 'local');
    }
    function getWatchHistory() {
      try { var raw = JSON.parse(localStorage.getItem(atlasWatchStorageKey()) || '[]'); return Array.isArray(raw) ? raw : []; } catch (e) { return []; }
    }
    function saveWatchHistory(list) {
      try { localStorage.setItem(atlasWatchStorageKey(), JSON.stringify(list.slice(0, 100))); } catch (e) {}
    }
    function saveWatchProgress(force) {
      var video = document.getElementById('atlasCatalogPlayerVideo');
      var item = atlasActiveWatchItem;
      if (!video || !item || !item.tmdb_id || !isFinite(video.currentTime)) return;
      var now = Date.now();
      if (!force && now - atlasHistoryWriteAt < 8000) return;
      atlasHistoryWriteAt = now;
      var history = getWatchHistory();
      var key = String(item.type) + ':' + String(item.tmdb_id) + ':' + String(item.season || 0) + ':' + String(item.episode || 0);
      var record = Object.assign({}, item, { position: Math.max(0, Math.floor(video.currentTime || 0)), duration: Math.max(0, Math.floor(video.duration || 0)), updated_at: now, completed: !!(video.duration && video.currentTime >= video.duration - 45) });
      history = history.filter(function(entry) { return entry.key !== key; });
      record.key = key;
      history.unshift(record);
      saveWatchHistory(history);
      renderWatchProgress();
      var settingsHistory = document.getElementById('settingsWatchHistory');
      if (settingsHistory) renderSettingsHistory();
    }
    function formatWatchTime(sec) {
      sec = Math.max(0, Math.floor(Number(sec) || 0));
      var h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60);
      return h ? (h + ':' + String(m).padStart(2, '0')) : (m + ' min');
    }
    function atlasWatchItemFromHistory(entry) {
      return { id: entry.tmdb_id, tmdb_id: entry.tmdb_id, title: entry.title, original_title: entry.original_title || entry.title, year: entry.year, type: entry.type || 'movie', poster_url: entry.poster_url || '', backdrop_url: entry.backdrop_url || '', overview: entry.overview || '', selected_provider: entry.selected_provider || 'auto' };
    }
    function renderWatchProgress() {
      var wrap = document.getElementById('watchProgressSection');
      var grid = document.getElementById('watchProgressGrid');
      if (!wrap || !grid) return;
      var items = getWatchHistory().filter(function(x) { return !x.completed && x.position > 0 && (!x.duration || x.position < x.duration - 45); }).slice(0, 8);
      wrap.hidden = !items.length;
      if (!items.length) { grid.innerHTML = ''; return; }
      grid.innerHTML = items.map(function(x) {
        var pct = x.duration ? Math.min(100, Math.round((x.position / x.duration) * 100)) : 5;
        var label = x.type === 'movie' ? '' : ('S' + String(x.season || 1).padStart(2, '0') + 'E' + String(x.episode || 1).padStart(2, '0') + ' · ');
        return '<article class="atlas-history-card" role="button" tabindex="0" onclick="resumeWatchItem(' + JSON.stringify(x.key).replace(/"/g, '&quot;') + ')" onkeydown="if(event.key===\'Enter\'||event.key===\' \')resumeWatchItem(' + JSON.stringify(x.key).replace(/"/g, '&quot;') + ')"><div class="atlas-history-poster"><img src="' + escapeHtml(x.poster_url || POSTER_FALLBACK) + '" loading="lazy" alt="' + escapeHtml(x.title) + '" onerror="this.src=POSTER_FALLBACK"><div class="atlas-history-progress"><i style="width:' + pct + '%"></i></div></div><div class="atlas-history-name">' + escapeHtml(x.title || '') + '</div><div class="atlas-history-sub">' + label + t('Kaldı ', 'Resume at ') + formatWatchTime(x.position) + '</div></article>';
      }).join('');
    }
    function resumeWatchItem(key) {
      var entry = getWatchHistory().find(function(x) { return x.key === key; });
      if (!entry) return;
      var item = atlasWatchItemFromHistory(entry);
      if (item.type === 'movie') openAtlasCatalogPlayer(item, { provider: item.selected_provider || 'auto' });
      else openAtlasCatalogPlayer(item, { provider: item.selected_provider || 'auto', season: entry.season || 1, episode: entry.episode || 1 });
    }
    function renderSettingsHistory() {
      var el = document.getElementById('settingsWatchHistory');
      if (!el) return;
      var items = getWatchHistory().slice(0, 30);
      if (!items.length) { el.innerHTML = '<div class="m3-empty-state" style="grid-column:1/-1;padding:18px;">' + t('Henüz izleme geçmişi yok.', 'No watch history yet.') + '</div>'; return; }
      el.innerHTML = items.map(function(x) {
        var pct = x.duration ? Math.min(100, Math.round((x.position / x.duration) * 100)) : 0;
        return '<article class="atlas-history-card" data-type="' + escapeHtml(x.type || 'movie') + '" onclick="openMediaDetailById(' + Number(x.tmdb_id) + ',this.dataset.type)"><div class="atlas-history-poster"><img src="' + escapeHtml(x.poster_url || POSTER_FALLBACK) + '" loading="lazy" alt="' + escapeHtml(x.title) + '" onerror="this.src=POSTER_FALLBACK"><div class="atlas-history-progress"><i style="width:' + pct + '%"></i></div></div><div class="atlas-history-name">' + escapeHtml(x.title || '') + '</div><div class="atlas-history-sub">' + (x.completed ? t('Tamamlandı', 'Completed') : t('İzlendi: ', 'Watched: ') + formatWatchTime(x.position)) + '</div></article>';
      }).join('');
    }
    function clearWatchHistory() {
      if (!window.confirm(t('Bu tarayıcıdaki izleme geçmişi silinsin mi?', 'Clear watch history stored in this browser?'))) return;
      saveWatchHistory([]);
      renderWatchProgress(); renderSettingsHistory();
      showToast(t('İzleme geçmişi temizlendi.', 'Watch history cleared.'), 'check');
    }

    function openMediaDetailById(id, type) {
      var item = { id: Number(id), type: type || 'movie' };
      return openMediaDetail(item);
    }
    async function openMediaDetail(item) {
      if (!item || !(Number(item.id || item.tmdb_id) > 0)) return;
      var id = Number(item.id || item.tmdb_id);
      var type = item.type || 'movie';
      if (type === 'tv') type = 'series';
      atlasCurrentDetail = Object.assign({}, item, { id: id, tmdb_id: id, type: type });
      var page = document.getElementById('atlasTitlePage');
      var root = document.getElementById('atlasTitlePageContent');
      if (!page || !root) return;
      page.hidden = false;
      document.body.style.overflow = 'hidden';
      root.innerHTML = '<div class="atlas-title-hero"><div class="atlas-title-shade"></div><div class="atlas-title-toolbar"><button class="m3-pill-btn" onclick="closeMediaDetail()">← ' + t('Geri', 'Back') + '</button></div><div class="atlas-title-hero-content">' + atlasSpinner(true) + '<h1 class="atlas-title-heading">' + escapeHtml(item.title || t('Yükleniyor…', 'Loading…')) + '</h1></div></div>';
      if (location.hash !== '#title/' + type + '/' + id) history.pushState({ atlasTitle: true }, '', '#title/' + type + '/' + id);
      try {
        var res = await fetch('/api/tmdb/details?id=' + encodeURIComponent(id) + '&type=' + encodeURIComponent(type), { headers: authHeaders() });
        if (!res.ok) throw new Error('details ' + res.status);
        var detail = await res.json();
        atlasCurrentDetail = Object.assign({}, item, detail, { id: id, tmdb_id: id, type: detail.type || type });
        renderMediaDetail(atlasCurrentDetail);
      } catch (e) {
        root.innerHTML = '<div class="atlas-title-toolbar"><button class="m3-pill-btn" onclick="closeMediaDetail()">← ' + t('Geri', 'Back') + '</button></div><div class="m3-empty-state" style="padding:100px 20px;">' + t('Başlık ayrıntıları yüklenemedi.', 'Could not load title details.') + '</div>';
      }
    }
    function renderMediaDetail(d) {
      var root = document.getElementById('atlasTitlePageContent');
      if (!root) return;
      var item = { id: d.id, tmdb_id: d.id, title: d.title, original_title: d.original_title, year: d.year, type: d.type, poster_url: d.poster_url, backdrop_url: d.backdrop_url, overview: d.overview, selected_provider: 'auto' };
      var isMovie = d.type === 'movie';
      var info = [d.year, d.runtime ? formatWatchTime(d.runtime * 60) : '', d.content_rating, d.rating ? ('★ ' + Number(d.rating).toFixed(1)) : ''].filter(Boolean).map(escapeHtml).join('<span aria-hidden="true">·</span>');
      var genres = (d.genres || []).map(function(g) { return '<span class="m3-filter-chip" style="cursor:default;">' + escapeHtml(g) + '</span>'; }).join('');
      var cast = (d.cast || []).map(function(c) { return '<div class="atlas-cast-card"><img src="' + escapeHtml(c.profile_url || POSTER_FALLBACK) + '" loading="lazy" alt="' + escapeHtml(c.name) + '" onerror="this.src=POSTER_FALLBACK"><strong>' + escapeHtml(c.name) + '</strong><span>' + escapeHtml(c.character || '') + '</span></div>'; }).join('');
      var trailer = d.trailer_key ? '<h3>' + t('Fragman', 'Trailer') + '</h3><a class="m3-pill-btn" href="https://www.youtube.com/watch?v=' + encodeURIComponent(d.trailer_key) + '" target="_blank" rel="noopener noreferrer" style="display:flex;align-items:center;gap:12px;width:min(640px,100%);padding:12px;text-decoration:none;"><img src="https://img.youtube.com/vi/' + encodeURIComponent(d.trailer_key) + '/hqdefault.jpg" alt="" loading="lazy" style="width:160px;aspect-ratio:16/9;object-fit:cover;border-radius:8px;"><span>' + atlasIcon('play', 18) + t('Fragmanı YouTube’da aç', 'Watch trailer on YouTube') + '</span></a>' : '';
      root.innerHTML = '<div class="atlas-title-hero">' + (d.backdrop_url ? '<img class="atlas-title-backdrop" src="' + escapeHtml(d.backdrop_url) + '" alt="" onerror="this.style.display=\'none\'">' : '') + '<div class="atlas-title-shade"></div><div class="atlas-title-toolbar"><button class="m3-pill-btn" onclick="closeMediaDetail()">← ' + t('Geri', 'Back') + '</button><span class="m3-status-chip">' + escapeHtml(isMovie ? t('Film', 'Movie') : t('Dizi', 'Series')) + '</span></div><div class="atlas-title-hero-content"><div class="atlas-title-meta">' + info + '</div><h1 class="atlas-title-heading">' + escapeHtml(d.title || '') + '</h1><div class="atlas-title-meta">' + genres + '</div><p class="atlas-title-overview">' + escapeHtml(d.overview || t('Açıklama bulunamadı.', 'No description available.')) + '</p><div class="atlas-title-actions">' + (isMovie ? '<button class="m3-pill-btn primary" onclick="playCurrentDetail()">' + atlasIcon('play', 17) + '<span>' + t('Şimdi Oynat', 'Play now') + '</span></button>' : '<button class="m3-pill-btn primary" onclick="playCurrentDetail()">' + atlasIcon('play', 17) + '<span>' + t('İlk bölümü oynat', 'Play first episode') + '</span></button>') + renderDetailLibraryButton(d) + '</div></div></div><div class="atlas-title-content">' + (d.director ? '<div class="atlas-title-meta"><strong>' + t('Yönetmen:', 'Director:') + '</strong> ' + escapeHtml(d.director) + '</div>' : '') + (cast ? '<h3>' + t('Oyuncular', 'Cast') + '</h3><div class="atlas-cast-row">' + cast + '</div>' : '') + (!isMovie && d.seasons && d.seasons.length ? '<h3>' + t('Bölümler', 'Episodes') + '</h3><div style="display:flex;gap:10px;align-items:center;"><label for="detailSeasonSelect">' + t('Sezon', 'Season') + '</label><select id="detailSeasonSelect" class="m3-card-select" onchange="loadDetailSeason(this.value)">' + d.seasons.filter(function(x){return x.season_number > 0;}).map(function(x){return '<option value="' + Number(x.season_number) + '">' + escapeHtml(x.name || (t('Sezon ', 'Season ') + x.season_number)) + '</option>';}).join('') + '</select></div><div id="detailEpisodeList" class="atlas-episode-list"></div>' : '') + trailer + ((d.recommendations || []).length ? '<h3>' + t('Benzer içerikler', 'More like this') + '</h3><div class="m3-media-grid">' + d.recommendations.slice(0,8).map(renderMediaCardItem).join('') + '</div>' : '') + '</div>';
      if (!isMovie && d.seasons && d.seasons.some(function(x){return x.season_number > 0;})) loadDetailSeason(document.getElementById('detailSeasonSelect').value);
    }
    function findCurrentDetailLibraryItem() {
      if (!atlasCurrentDetail) return null;
      var detailID = Number(atlasCurrentDetail.id || atlasCurrentDetail.tmdb_id);
      if (!detailID) return null;
      return libraryItems.find(function(item) {
        return Number(item.tmdb_id || item.id) === detailID;
      }) || null;
    }
    function renderDetailLibraryButton(detail) {
      var alreadyAdded = libraryItems.some(function(item) {
        return Number(item.tmdb_id || item.id) === Number(detail.id || detail.tmdb_id);
      });
      var label = alreadyAdded ? t('Kütüphaneden çıkar', 'Remove from library') : t('Kütüphaneye ekle', 'Add to library');
      return '<button id="detailLibraryButton" class="m3-pill-btn' + (alreadyAdded ? '' : ' primary') + '" type="button" aria-pressed="' + (alreadyAdded ? 'true' : 'false') + '" title="' + label + '" onclick="toggleCurrentDetailLibrary()">' + atlasIcon(alreadyAdded ? 'check' : 'plus', 16) + '<span>' + label + '</span></button>';
    }
    function updateDetailLibraryButton() {
      var button = document.getElementById('detailLibraryButton');
      if (!button || !atlasCurrentDetail) return;
      var alreadyAdded = !!findCurrentDetailLibraryItem();
      var label = alreadyAdded ? t('Kütüphaneden çıkar', 'Remove from library') : t('Kütüphaneye ekle', 'Add to library');
      button.classList.toggle('primary', !alreadyAdded);
      button.setAttribute('aria-pressed', alreadyAdded ? 'true' : 'false');
      button.title = label;
      button.innerHTML = atlasIcon(alreadyAdded ? 'check' : 'plus', 16) + '<span>' + label + '</span>';
    }
    async function toggleCurrentDetailLibrary() {
      if (!atlasCurrentDetail) return;
      var button = document.getElementById('detailLibraryButton');
      if (button) button.disabled = true;
      var existing = findCurrentDetailLibraryItem();
      if (existing) await removeFromLibrary(existing.id, existing.title || atlasCurrentDetail.title);
      else await addCurrentDetailToLibrary();
      if (button && button.isConnected) button.disabled = false;
      updateDetailLibraryButton();
    }
    async function loadDetailSeason(season) {
      if (!atlasCurrentDetail) return;
      var wrap = document.getElementById('detailEpisodeList');
      if (!wrap) return;
      wrap.innerHTML = atlasSpinner(false);
      try {
        var res = await fetch('/api/tmdb/season?id=' + encodeURIComponent(atlasCurrentDetail.id) + '&season=' + encodeURIComponent(season), { headers: authHeaders() });
        var data = await res.json();
        var eps = data.episodes || [];
        wrap.innerHTML = eps.length ? eps.map(function(ep) {
          var episodeName = ep.name || t('Bölüm', 'Episode');
          var episodeStill = ep.still_path
            ? 'https://image.tmdb.org/t/p/w500' + ep.still_path
            : (atlasCurrentDetail.backdrop_url || atlasCurrentDetail.poster_url || POSTER_FALLBACK);
          return '<article class="atlas-episode-row">' +
            '<img class="atlas-episode-still" src="' + escapeHtml(episodeStill) + '" loading="lazy" alt="' + escapeHtml(episodeName) + '" onerror="this.onerror=null;this.src=POSTER_FALLBACK;">' +
            '<div style="min-width:0;flex:1;"><strong>' + escapeHtml('E' + ep.episode_number + ' · ' + episodeName) + '</strong><div class="atlas-history-sub">' + escapeHtml(ep.overview || '') + '</div></div>' +
            '<button class="m3-pill-btn primary" onclick="playDetailEpisode(' + Number(season) + ',' + Number(ep.episode_number) + ')">' + atlasIcon('play', 15) + '<span>' + t('Oynat', 'Play') + '</span></button>' +
          '</article>';
        }).join('') : '<div class="atlas-history-sub">' + t('Bölüm bilgisi bulunamadı.', 'No episode information found.') + '</div>';
      } catch (e) { wrap.innerHTML = '<div class="atlas-history-sub">' + t('Bölümler yüklenemedi.', 'Could not load episodes.') + '</div>'; }
    }
    function playCurrentDetail() {
      if (!atlasCurrentDetail) return;
      var item = { id: atlasCurrentDetail.id, tmdb_id: atlasCurrentDetail.id, title: atlasCurrentDetail.title, original_title: atlasCurrentDetail.original_title, year: atlasCurrentDetail.year, type: atlasCurrentDetail.type, poster_url: atlasCurrentDetail.poster_url, backdrop_url: atlasCurrentDetail.backdrop_url, overview: atlasCurrentDetail.overview, selected_provider: 'auto' };
      if (item.type === 'movie') openAtlasCatalogPlayer(item, { provider: 'auto' });
      else { var select = document.getElementById('detailSeasonSelect'); playDetailEpisode(select ? Number(select.value) : 1, 1); }
    }
    function playDetailEpisode(season, episode) {
      if (!atlasCurrentDetail) return;
      var d = atlasCurrentDetail;
      openAtlasCatalogPlayer({ id:d.id, tmdb_id:d.id, title:d.title, original_title:d.original_title, year:d.year, type:d.type, poster_url:d.poster_url, backdrop_url:d.backdrop_url, overview:d.overview, selected_provider:'auto' }, { provider:'auto', season:season, episode:episode });
    }
    async function addCurrentDetailToLibrary() {
      if (!atlasCurrentDetail) return;
      await addToLibrary({ id:atlasCurrentDetail.id, title:atlasCurrentDetail.title, original_title:atlasCurrentDetail.original_title, year:atlasCurrentDetail.year, type:atlasCurrentDetail.type, poster_url:atlasCurrentDetail.poster_url, backdrop_url:atlasCurrentDetail.backdrop_url, overview:atlasCurrentDetail.overview });
    }
    function closeMediaDetail(fromPop) {
      var page = document.getElementById('atlasTitlePage');
      if (!page || page.hidden) return;
      page.hidden = true;
      document.body.style.overflow = '';
      atlasCurrentDetail = null;
      if (!fromPop && location.hash.indexOf('#title/') === 0) history.back();
    }
    window.addEventListener('popstate', function() { var page = document.getElementById('atlasTitlePage'); if (page && !page.hidden && location.hash.indexOf('#title/') !== 0) closeMediaDetail(true); });
    window.addEventListener('hashchange', function() {
      var match = location.hash.match(/^#title\/(movie|series|anime)\/(\d+)$/);
      if (match && (!atlasCurrentDetail || Number(atlasCurrentDetail.id) !== Number(match[2]))) openMediaDetailById(match[2], match[1]);
      else if (!match) closeMediaDetail(true);
    });

    function getLocalCustomization() {
      try { return Object.assign({ compact:false, reduce_motion:false, autoplay:true }, JSON.parse(localStorage.getItem('atlas_customization_v1') || '{}')); } catch (e) { return { compact:false, reduce_motion:false, autoplay:true }; }
    }
    function applyLocalCustomization() {
      var p = getLocalCustomization();
      document.documentElement.classList.toggle('atlas-compact-cards', !!p.compact);
      document.documentElement.classList.toggle('atlas-reduced-motion', !!p.reduce_motion);
      ['prefCompactCards','prefReduceMotion','prefAutoplay'].forEach(function(id, i) { var el = document.getElementById(id); if (el) el.checked = !!([p.compact,p.reduce_motion,p.autoplay][i]); });
    }
    function setLocalCustomization(key, value) {
      var p = getLocalCustomization(); p[key] = !!value;
      try { localStorage.setItem('atlas_customization_v1', JSON.stringify(p)); } catch (e) {}
      applyLocalCustomization();
      showToast(t('Tercih kaydedildi.', 'Preference saved.'), 'check');
    }
    function renderSettingsPage() {
      var summary = document.getElementById('settingsAccountSummary');
      var actions = document.getElementById('settingsAccountActions');
      if (summary) summary.textContent = isMultiUser ? (currentUser ? t('Oturum açık: ', 'Signed in as ') + currentUser.username : t('Çok kullanıcılı kimlik doğrulaması etkin.', 'Multi-user authentication is enabled.')) : t('Çok kullanıcılı oturum açma sunucuda etkin değil.', 'Multi-user sign-in is not enabled on this server.');
      if (actions) {
        actions.innerHTML = '';
        function addSettingsAction(label, primary, fn) { var btn = document.createElement('button'); btn.type = 'button'; btn.className = 'm3-pill-btn' + (primary ? ' primary' : ''); btn.textContent = label; btn.addEventListener('click', fn); actions.appendChild(btn); }
        if (!isMultiUser) { /* Sign-in is configured by the server operator. */ }
        else if (currentUser) addSettingsAction(t('Oturumu kapat', 'Sign out'), false, handleLogout);
        else { addSettingsAction(t('Giriş yap', 'Sign in'), true, function(){ openAuthModal('login', false); }); addSettingsAction(t('Hesap oluştur', 'Create account'), false, function(){ openAuthModal('register', false); }); }
      }
      applyLocalCustomization();
      updateAtlasAdminTokenUI();
      loadMovieOfTheNightApiKeyStatus();
      renderSettingsHistory();
    }

    function atlasCatalogPlayerFullscreen() {
      var stage = document.getElementById('atlasCatalogPlayerVideo').parentElement;
      if (document.fullscreenElement) document.exitFullscreen().catch(function() {});
      else if (stage && stage.requestFullscreen) stage.requestFullscreen().catch(function() {});
    }

    function atlasCatalogPlayerOpenVLC() {
      if (atlasCatalogVlcURL) openInVLC(getReachableBaseOrigin() + atlasCatalogVlcURL, document.getElementById('atlasCatalogPlayerTitle').textContent);
    }

    function closeAtlasCatalogPlayer() {
      saveWatchProgress(true);
      ++atlasCatalogRequest;
      if (atlasCatalogHls) { atlasCatalogHls.destroy(); atlasCatalogHls = null; }
      var video = document.getElementById('atlasCatalogPlayerVideo');
      video.pause(); video.removeAttribute('src'); video.load();
      document.getElementById('atlasCatalogPlayerPage').hidden = true;
      if (document.getElementById('atlasTitlePage').hidden) document.body.style.overflow = '';
    }

    function playMovieInBrowser(itemId) {
      var item = libraryItems.find(function(candidate) { return candidate.id === itemId; });
      if (item) openAtlasCatalogPlayer(item, { provider: item.selected_provider || 'auto' });
    }

    function playLibraryItemInBrowser(itemId) {
      var item = libraryItems.find(function(candidate) { return candidate.id === itemId; });
      if (!item) return;
      if (item.type === 'movie') playMovieInBrowser(itemId);
      else openSourceFinder(itemId);
    }

    function playModalCurrentInBrowser(providerOverride, audioOverride, qualityOverride) {
      if (!activeModalItem) return;
      var item = activeModalItem;
      var season = parseInt(document.getElementById('modalSeason').value || '1', 10);
      var episode = parseInt(document.getElementById('modalEpisode').value || '1', 10);
      var provider = providerOverride || item.selected_provider || 'auto';
      openAtlasCatalogPlayer(item, { provider: provider, audio: audioOverride || 'auto', quality: qualityOverride || 'auto', season: season, episode: episode });
      closeSourceModal();
    }

    function playMovieInVLC(itemId) {
      const it = libraryItems.find(x => x.id === itemId);
      if (!it) return;
      const prov = it.selected_provider || 'auto';
      let playUrl = getReachableBaseOrigin() + '/playlist.m3u?id=' + encodeURIComponent(it.id) +
        '&provider=' + encodeURIComponent(prov);
      if (isMultiUser && authToken) {
        playUrl += '&token=' + encodeURIComponent(authToken);
      }
      openInVLC(playUrl, it.title + (it.year ? ' (' + it.year + ')' : ''));
    }

    function playModalCurrentInVLC(provOverride, audioOverride, qualityOverride) {
      if (!activeModalItem) return;
      const it = activeModalItem;
      const s = parseInt(document.getElementById('modalSeason').value || '1', 10);
      const e = parseInt(document.getElementById('modalEpisode').value || '1', 10);
      const prov = provOverride || it.selected_provider || 'auto';
      const audio = audioOverride || 'auto';
      const qual = qualityOverride || 'auto';
      let playUrl = getReachableBaseOrigin() + '/playlist.m3u?id=' + encodeURIComponent(it.id) +
        '&season=' + s + '&episode=' + e +
        '&provider=' + encodeURIComponent(prov) +
        '&audio=' + encodeURIComponent(audio) +
        '&quality=' + encodeURIComponent(qual);
      if (isMultiUser && authToken) {
        playUrl += '&token=' + encodeURIComponent(authToken);
      }
      const label = it.type === 'movie'
        ? it.title
        : (it.title + ' - S' + String(s).padStart(2, '0') + 'E' + String(e).padStart(2, '0'));
      openInVLC(playUrl, label);
    }

    function copyItemM3UPlaylist() {
      if (!activeModalItem) return;
      let url = getReachableBaseOrigin() + '/playlist.m3u?id=' + encodeURIComponent(activeModalItem.id);
      if (isMultiUser && authToken) {
        url += '&token=' + encodeURIComponent(authToken);
      }
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(url).then(() => {
          showToast(activeModalItem.title + t(' M3U listesi kopyalandı!', ' M3U playlist copied!'), 'copy');
        });
      } else {
        prompt('M3U URL:', url);
      }
    }

    var atlasToastTimer = null;
    function showToast(msg, iconKey) {
      var snackbar = document.getElementById('m3Snackbar');
      var msgEl = document.getElementById('snackbarMsg');
      var icoEl = document.getElementById('snackbarIcon');
      if (!snackbar || !msgEl || !icoEl) return;
      var k = iconKey || 'check';
      if (!ATLAS_ICONS[k]) k = 'check';
      var tone = '';
      if (k === 'warn' || k === 'lock') tone = ' warn';
      else if (k === 'close' || k === 'error') tone = ' error';
      else if (k === 'copy' || k === 'info' || k === 'user') tone = ' info';
      else if (k === 'play' || k === 'bolt' || k === 'key' || k === 'music') tone = ' accent';
      icoEl.className = 'atlas-toast-ico' + tone;
      icoEl.innerHTML = atlasIcon(k, 14);
      msgEl.textContent = msg;
      snackbar.classList.add('show');
      if (atlasToastTimer) clearTimeout(atlasToastTimer);
      atlasToastTimer = setTimeout(function() {
        snackbar.classList.remove('show');
        atlasToastTimer = null;
      }, 3000);
    }

    var ATLAS_UI_SESSION_STORAGE_KEY = 'atlas_ui_session_v1';
    var atlasUIStateReady = false;
    var atlasRestoringUIState = false;
    var atlasUIStateSaveTimer = null;
    var atlasUIState = null;
    var atlasPersistentTabs = ['search', 'youtube', 'library', 'live', 'media', 'settings', 'admin'];
    var atlasPersistentInputIDs = ['searchInput', 'librarySearchInput', 'liveSearchInput', 'providerSearchInput', 'streamingProviderSearch', 'streamingMoviesSearch', 'musicQuery', 'mrRadioSearch', 'mrMediaSearch', 'mrRadioDiscoverQuery', 'mrRadioDiscoverCountry', 'ytSearchInput', 'ytChannelSearch'];

    function atlasUIStateKey() {
      var owner = currentUser && (currentUser.id || currentUser.username) ? (currentUser.id || currentUser.username) : 'local';
      return ATLAS_UI_SESSION_STORAGE_KEY + ':' + String(owner);
    }

    function saveAtlasUIState(skipScroll) {
      if (!atlasUIStateReady || atlasRestoringUIState) return;
      var state = atlasUIState || { version: 1, scroll: {}, fields: {} };
      state.version = 1;
      state.tab = currentTab;
      state.scroll = state.scroll || {};
      state.fields = state.fields || {};
      if (!skipScroll && currentTab) state.scroll[currentTab] = Math.max(0, Math.round(window.scrollY || 0));
      atlasPersistentInputIDs.forEach(function(id) {
        var input = document.getElementById(id);
        if (input) state.fields[id] = String(input.value || '').slice(0, 300);
      });
      state.libraryFilter = activeFilter;
      state.searchFilter = activeSearchFilter;
      state.discoverFeed = activeDiscoverFeed;
      state.providerCategory = activeProviderCat;
      state.liveGroup = activeLiveGroup;
      state.liveOnlyWorking = !!liveOnlyWorking;
      state.showHiddenLive = !!showHiddenLive;
      state.mediaSubTab = mrActiveSubTab;
      state.youtubeView = ytView;
      atlasUIState = state;
      try { localStorage.setItem(atlasUIStateKey(), JSON.stringify(state)); } catch (e) {}
    }

    function restoreAtlasUIState() {
      var state = null;
      try {
        state = JSON.parse(localStorage.getItem(atlasUIStateKey()) || 'null');
      } catch (e) {}
      if (!state || typeof state !== 'object' || Array.isArray(state)) state = {};
      atlasUIState = state;
      if (state.tab === 'providers') state.tab = 'settings';
      if (state.tab === 'admin' && !atlasAdminToken) state.tab = 'settings';
      var validTabs = atlasPersistentTabs;
      if (validTabs.indexOf(state.tab) >= 0) currentTab = state.tab;
      if (['all', 'movie', 'series', 'anime'].indexOf(state.libraryFilter) >= 0) activeFilter = state.libraryFilter;
      if (['all', 'movie', 'series', 'anime'].indexOf(state.searchFilter) >= 0) activeSearchFilter = state.searchFilter;
      if (['trending', 'popular_movies', 'popular_series', 'popular_anime'].indexOf(state.discoverFeed) >= 0) activeDiscoverFeed = state.discoverFeed;
      if (typeof state.providerCategory === 'string' && state.providerCategory.length <= 40) activeProviderCat = state.providerCategory;
      if (typeof state.liveGroup === 'string' && state.liveGroup.length <= 80) activeLiveGroup = state.liveGroup;
      liveOnlyWorking = !!state.liveOnlyWorking;
      showHiddenLive = !!state.showHiddenLive;
      if (state.mediaSubTab === 'radio' || state.mediaSubTab === 'media') mrActiveSubTab = state.mediaSubTab;
      if (['home', 'subscriptions', 'recommendations', 'watch-later', 'history'].indexOf(state.youtubeView) >= 0) ytView = state.youtubeView;
      if (state.fields && typeof state.fields === 'object') {
        atlasPersistentInputIDs.forEach(function(id) {
          var input = document.getElementById(id);
          var value = state.fields[id];
          if (input && typeof value === 'string') input.value = value.slice(0, 300);
        });
      }
      document.querySelectorAll('#discoverFeedTabs [data-feed]').forEach(function(button) {
        button.classList.toggle('active', button.getAttribute('data-feed') === activeDiscoverFeed);
      });
      function restoreFilterChip(containerSelector, handlerName, selected) {
        document.querySelectorAll(containerSelector + ' button').forEach(function(button) {
          var handler = button.getAttribute('onclick') || '';
          if (handler.indexOf(handlerName + '(') >= 0) {
            button.classList.toggle('active', handler.indexOf(handlerName + "('" + selected + "'") >= 0);
          }
        });
      }
      restoreFilterChip('#tab-library .m3-section-header', 'filterLibrary', activeFilter);
      restoreFilterChip('#tab-search .m3-search-anchor .m3-chips-row', 'filterSearchResults', activeSearchFilter);
      atlasUIStateReady = true;
      return state;
    }

    function restoreAtlasTabScroll(tab) {
      var y = atlasUIState && atlasUIState.scroll && Number(atlasUIState.scroll[tab]);
      if (!Number.isFinite(y) || y < 0) return;
      requestAnimationFrame(function() { window.scrollTo(0, y); });
    }

    function bindAtlasUIStatePersistence() {
      atlasPersistentInputIDs.forEach(function(id) {
        var input = document.getElementById(id);
        if (!input || input.dataset.atlasPersistBound === '1') return;
        input.dataset.atlasPersistBound = '1';
        input.addEventListener('input', saveAtlasUIState);
        input.addEventListener('change', saveAtlasUIState);
      });
      window.addEventListener('scroll', function() {
        if (!atlasUIStateReady || atlasUIStateSaveTimer) return;
        atlasUIStateSaveTimer = setTimeout(function() { atlasUIStateSaveTimer = null; saveAtlasUIState(); }, 250);
      }, { passive: true });
      window.addEventListener('pagehide', saveAtlasUIState);
      document.addEventListener('click', function() {
        if (!atlasUIStateReady) return;
        if (atlasUIStateSaveTimer) clearTimeout(atlasUIStateSaveTimer);
        atlasUIStateSaveTimer = setTimeout(function() { atlasUIStateSaveTimer = null; saveAtlasUIState(true); }, 0);
      });
    }

    var atlasDockedSearchNode = null;
    var atlasDockedSearchMarker = null;

    function restoreAtlasSearchToPage() {
      if (!atlasDockedSearchNode) return;
      if (atlasDockedSearchMarker && atlasDockedSearchMarker.parentNode) {
        var originalParent = atlasDockedSearchMarker.parentNode;
        originalParent.insertBefore(atlasDockedSearchNode, atlasDockedSearchMarker.nextSibling);
        if (originalParent.getAttribute('data-atlas-search-docked') === 'true') originalParent.removeAttribute('data-atlas-search-docked');
        originalParent.removeChild(atlasDockedSearchMarker);
      }
      atlasDockedSearchNode = null;
      atlasDockedSearchMarker = null;
    }

    function currentPageSearchNode() {
      var input, page;
      if (currentTab === 'search') {
        page = document.getElementById('streamingMoviesPage');
        if (page && !page.hidden) return document.getElementById('streamingMoviesSearch').closest('.m3-search-bar');
        page = document.getElementById('streamingServicesPage');
        if (page && !page.hidden) return document.getElementById('streamingProviderSearch').closest('.m3-search-bar');
        return document.getElementById('searchInput').closest('.m3-search-bar');
      }
      if (currentTab === 'library') return document.getElementById('librarySearchInput').closest('.m3-search-bar');
      if (currentTab === 'live') return document.getElementById('liveSearchInput').closest('.m3-search-bar');
      if (currentTab === 'media') {
        input = document.getElementById(mrActiveSubTab === 'media' ? 'mrMediaSearch' : 'mrRadioSearch');
        return input ? input.closest('.m3-search-bar') : null;
      }
      if (currentTab === 'settings') return document.getElementById('providerSearchInput').closest('.m3-search-bar');
      if (currentTab === 'youtube') {
        page = document.getElementById('ytChannelPage');
        if (page && !page.hidden) return document.getElementById('ytChannelSearch').closest('.m3-search-bar');
        return document.getElementById('ytSearchForm');
      }
      return null;
    }

    function updateContextSearchDock() {
      var dock = document.getElementById('atlasContextSearchDock');
      if (!dock) return;
      restoreAtlasSearchToPage();
      dock.innerHTML = '';
      dock.classList.remove('active');
      var node = currentPageSearchNode();
      if (!node || !node.parentNode) return;
      var originalParent = node.parentElement;
      if (originalParent && originalParent.classList.contains('m3-search-anchor') && originalParent.children.length === 1) {
        originalParent.setAttribute('data-atlas-search-docked', 'true');
      }
      atlasDockedSearchMarker = document.createComment('atlas-context-search-home');
      node.parentNode.insertBefore(atlasDockedSearchMarker, node);
      atlasDockedSearchNode = node;
      dock.appendChild(node);
      dock.classList.add('active');
    }

    function switchTab(tab) {
      if (tab === 'providers') tab = 'settings';
      if (tab === 'admin' && !atlasAdminToken) {
        showToast(t('Yönetici jetonunu Ayarlar bölümüne ekleyin.', 'Add the admin token in Settings first.'), 'warn');
        tab = 'settings';
      }
      if (atlasPersistentTabs.indexOf(tab) < 0) return;
      if (atlasUIStateReady && !atlasRestoringUIState) saveAtlasUIState();
      var previousTab = currentTab;
      currentTab = tab;
      var map = [
        ['search', 'railTabSearch', 'bottomTabSearch', 'tab-search'],
        ['library', 'railTabLibrary', 'bottomTabLibrary', 'tab-library'],
        ['live', 'railTabLive', 'bottomTabLive', 'tab-live'],
        ['media', 'railTabMedia', 'bottomTabMedia', 'tab-media'],
        ['settings', 'railTabSettings', 'bottomTabSettings', 'tab-settings'],
        ['admin', 'railTabAdmin', 'bottomTabAdmin', 'tab-admin'],
        ['youtube', 'railTabYouTube', 'bottomTabYouTube', 'tab-youtube']
      ];
      for (var i = 0; i < map.length; i++) {
        var on = (tab === map[i][0]);
        var rEl = document.getElementById(map[i][1]);
        var bEl = document.getElementById(map[i][2]);
        var pEl = document.getElementById(map[i][3]);
        if (rEl) rEl.classList.toggle('active', on);
        if (bEl) bEl.classList.toggle('active', on);
        if (pEl) pEl.classList.toggle('active', on);
      }

      if (tab === 'library') loadLibrary();
      if (tab === 'live') loadLiveChannels();
      if (tab === 'media') switchMediaRadioTab(mrActiveSubTab);
      if (tab === 'settings') {
        renderSettingsPage();
        loadProviders();
      }
      if (tab === 'admin') loadAdminDashboard();
      if (tab === 'search') {
        if (atlasUIStateReady && !atlasRestoringUIState && searchInputEl && searchInputEl.value.trim()) doSearch(searchInputEl.value.trim());
        else renderWatchProgress();
      }
      if (tab === 'youtube') {
        ytSearchMode = false;
        ytLoadProfiles();
      }
      updateContextSearchDock();
      if (atlasUIStateReady && !atlasRestoringUIState) {
        if (previousTab !== tab) {
          restoreAtlasTabScroll(tab);
          atlasUIState = atlasUIState || { version: 1, scroll: {}, fields: {} };
          atlasUIState.tab = tab;
          try { localStorage.setItem(atlasUIStateKey(), JSON.stringify(atlasUIState)); } catch (e) {}
        } else {
          saveAtlasUIState();
        }
      }
    }

    function ytApi(path, options) {
      options = options || {};
      var init = Object.assign({ credentials: 'same-origin' }, options);
      init.headers = Object.assign({}, authHeaders(), options.headers || {});
      return fetch('/api/youtube/' + path, init).then(function(response) {
        return response.json().catch(function() { return {}; }).then(function(data) {
          if (!response.ok) {
            if (response.status === 401 && isMultiUser) openAuthModal('login', true);
            throw new Error(data.error || ('Request failed (' + response.status + ')'));
          }
          return data;
        });
      });
    }

    function ytUserProfileKey() {
      return 'atlas-yt-profile-' + (currentUser && currentUser.id ? currentUser.id : 'local');
    }

    function ytSetStatus(message, isError) {
      var empty = document.getElementById('ytEmpty');
      if (!empty) return;
      empty.hidden = false;
      empty.classList.toggle('is-error', !!isError);
      empty.innerHTML = '<svg class="m3-empty-icon" viewBox="0 0 24 24"><path d="' + (isError ? ATLAS_ICONS.warn : ATLAS_ICONS.info) + '"/></svg><p></p>';
      empty.querySelector('p').textContent = message;
      document.getElementById('ytResults').innerHTML = '';
    }

    function ytLoadProfiles() {
      return ytApi('profiles').then(function(profiles) {
        ytProfiles = profiles || [];
        var saved = localStorage.getItem(ytUserProfileKey());
        ytProfileId = ytProfiles.some(function(profile) { return profile.id === saved; }) ? saved : 'default';
        ytRenderProfileMenu();
        document.querySelectorAll('#ytViewFilters [data-yt-view]').forEach(function(item) {
          item.classList.toggle('active', item.getAttribute('data-yt-view') === ytView);
        });
        return ytRefreshFollowed().then(ytLoadView);
      }).catch(function(error) { ytSetStatus(error.message, true); });
    }

    function ytRenderProfileMenu() {
      var options = document.getElementById('ytProfileOptions');
      var avatar = document.getElementById('ytProfileAvatar');
      if (!options || !avatar) return;
      var selected = ytProfiles.find(function(profile) { return profile.id === ytProfileId; }) || ytProfiles[0];
      avatar.textContent = ytInitial(selected ? selected.name : 'YouTube');
      avatar.title = selected ? selected.name : t('YouTube profilleri', 'YouTube profiles');
      avatar.setAttribute('aria-label', selected ? selected.name : t('YouTube profilleri', 'YouTube profiles'));
      options.innerHTML = ytProfiles.map(function(profile, index) {
        var active = profile.id === ytProfileId;
        return '<button type="button" role="menuitemradio" aria-checked="' + active + '" class="atlas-yt-profile-option' + (active ? ' active' : '') + '" onclick="ytSelectProfile(' + index + ')"><span class="atlas-yt-profile-initial">' + ytEscape(ytInitial(profile.name)) + '</span><span class="atlas-yt-profile-name">' + ytEscape(profile.name) + '</span>' + (active ? '<span class="atlas-yt-profile-check" aria-hidden="true">✓</span>' : '') + '</button>';
      }).join('');
    }

    function ytToggleProfileMenu() {
      var menu = document.getElementById('ytProfileMenu');
      var button = document.getElementById('ytProfileAvatar');
      menu.hidden = !menu.hidden;
      button.setAttribute('aria-expanded', String(!menu.hidden));
    }

    function ytCloseProfileMenu() {
      var menu = document.getElementById('ytProfileMenu');
      var button = document.getElementById('ytProfileAvatar');
      if (menu) menu.hidden = true;
      if (button) button.setAttribute('aria-expanded', 'false');
    }

    function ytSelectProfile(index) {
      var profile = ytProfiles[index];
      if (!profile) return;
      ++ytItemsRequest;
      ytProfileId = profile.id;
      localStorage.setItem(ytUserProfileKey(), ytProfileId);
      ytSearchMode = false;
      ytView = 'home';
      ytRenderProfileMenu();
      ytCloseProfileMenu();
      document.querySelectorAll('#ytViewFilters [data-yt-view]').forEach(function(item) {
        item.classList.toggle('active', item.getAttribute('data-yt-view') === 'home');
      });
      ytRefreshFollowed().then(ytLoadView);
    }

    function ytRefreshFollowed() {
      return ytApi('library?profile=' + encodeURIComponent(ytProfileId) + '&kind=subscriptions').then(function(channels) {
        ytFollowedChannelIDs = new Set((channels || []).map(function(channel) { return channel.id; }));
      }).catch(function() { ytFollowedChannelIDs = new Set(); });
    }

    document.addEventListener('click', function(event) {
      var control = document.querySelector('.atlas-yt-profile-control');
      if (control && !control.contains(event.target)) ytCloseProfileMenu();
    });

    function ytEscape(value) {
      return String(value || '').replace(/[&<>"']/g, function(character) {
        return character === '&' ? '&amp;' : character === '<' ? '&lt;' : character === '>' ? '&gt;' : character === '"' ? '&quot;' : '&#39;';
      });
    }


    function ytSetView(view, button) {
      ytView = view;
      ytSearchMode = false;
      document.querySelectorAll('#ytViewFilters [data-yt-view]').forEach(function(item) {
        item.classList.toggle('active', item === button);
      });
      ytLoadView();
    }

    function ytLoadView() {
      if (ytSearchMode) return;
      var requestID = ++ytItemsRequest;
      ytSetStatus(t('Yükleniyor…', 'Loading…'));
      var path = 'library?profile=' + encodeURIComponent(ytProfileId) + '&kind=' + encodeURIComponent(ytView);
      return ytApi(path).then(function(items) {
        if (requestID !== ytItemsRequest || ytSearchMode) return;
        ytRender(items);
      }).catch(function(error) {
        if (requestID === ytItemsRequest && !ytSearchMode) ytSetStatus(error.message, true);
      });
    }

    function ytSearch(event) {
      event.preventDefault();
      if (!document.getElementById('ytWatchPage').hidden) ytClosePlayer();
      if (!document.getElementById('ytChannelPage').hidden) ytCloseChannelPage();
      var query = document.getElementById('ytSearchInput').value.trim();
      if (!query) return;
      ytSearchMode = true;
      var requestID = ++ytItemsRequest;
      document.querySelectorAll('#ytViewFilters [data-yt-view]').forEach(function(item) { item.classList.remove('active'); });
      ytSetStatus(t('Aranıyor…', 'Searching…'));
      ytApi('search?q=' + encodeURIComponent(query)).then(function(items) {
        if (requestID !== ytItemsRequest || !ytSearchMode) return;
        ytRender(items);
      }).catch(function(error) {
        if (requestID === ytItemsRequest && ytSearchMode) ytSetStatus(error.message, true);
      });
    }

    function ytRender(items) {
      ytItems = items || [];
      var results = document.getElementById('ytResults');
      var empty = document.getElementById('ytEmpty');
      results.innerHTML = '';
      if (ytItems.length === 0) {
        var message = ytSearchMode ? t('Sonuç bulunamadı.', 'No results found.') :
          (ytView === 'subscriptions' ? t('Henüz kanal takip etmiyorsunuz. Arama sonuçlarından Takip et seçeneğini kullanın.', 'No channels followed yet. Search and use Follow on a result.') :
          ytView === 'history' ? t('İzleme geçmişiniz boş.', 'Your watch history is empty.') :
          ytView === 'watch-later' ? t('Daha sonra izlemek için video eklemediniz.', 'No videos saved for later.') :
          t('Henüz video yok. Kanal takip edin veya YouTube’da arama yapın.', 'No videos yet. Follow channels or search YouTube.'));
        ytSetStatus(message);
        return;
      }
      empty.hidden = true;
      if (ytView === 'subscriptions' && !ytSearchMode) {
        results.innerHTML = ytItems.map(function(channel, index) {
          var avatar = ytChannelAvatarMarkup(channel.name || 'YouTube', channel.thumbnail, null, 'ytOpenChannelFromSubscription(' + index + ')');
          var channelTitle = '<button class="atlas-yt-channel-link" type="button" onclick="ytOpenChannelFromSubscription(' + index + ')">' + ytEscape(channel.name) + '</button>';
          return '<div class="atlas-yt-channel-card"><div class="atlas-yt-channel-info">' + avatar + '<div>' + channelTitle + '<div class="atlas-yt-card-meta">' + ytEscape(channel.id) + '</div></div></div><button class="m3-pill-btn atlas-yt-unfollow" onclick="ytUnfollow(' + index + ')">' + ytEscape(t('Abone olundu', 'Subscribed')) + '</button></div>';
        }).join('');
        return;
      }
      results.innerHTML = ytItems.map(function(video, index) {
        var thumbnail = video.thumbnail || ('https://i.ytimg.com/vi/' + encodeURIComponent(video.id) + '/hqdefault.jpg');
        var channelName = video.channel || 'YouTube';
        var avatar = ytChannelAvatarMarkup(channelName, video.channel_thumbnail, null, video.channel_id ? 'ytOpenChannelFromVideo(' + index + ')' : '');
        var duration = video.duration ? '<span class="atlas-yt-duration">' + ytEscape(video.duration) + '</span>' : '';
        var actions = '';
        if (video.channel_id) {
          var followed = ytFollowedChannelIDs.has(video.channel_id);
          actions += '<button class="m3-pill-btn' + (followed ? ' is-followed' : '') + '"' + (followed ? ' disabled aria-pressed="true"' : ' onclick="ytFollowFromVideo(' + index + ')"') + '>' + ytEscape(followed ? t('Abone olundu', 'Subscribed') : t('Abone ol', 'Subscribe')) + '</button>';
        }
        if (ytView === 'watch-later' && !ytSearchMode) actions += '<button class="m3-pill-btn" onclick="ytRemoveWatchLater(' + index + ')">' + ytEscape(t('Listeden kaldır', 'Remove from list')) + '</button>';
        var meta = video.channel_id ? '<button class="atlas-yt-channel-link" type="button" onclick="ytOpenChannelFromVideo(' + index + ')">' + ytEscape(channelName) + '</button>' : ytEscape(channelName);
        var publishedLabel = ytPublishedLabel(video);
        if (publishedLabel) meta += ' · ' + ytEscape(publishedLabel);
        return '<article class="atlas-yt-card"><div class="atlas-yt-thumb-wrap" onclick="ytPlay(' + index + ')" onkeydown="if(event.keyCode===13||event.keyCode===32){event.preventDefault();ytPlay(' + index + ')}" role="button" tabindex="0" aria-label="' + ytEscape(t('Oynat: ', 'Play: ') + video.title) + '"><img class="atlas-yt-thumb" loading="lazy" src="' + ytEscape(thumbnail) + '" alt="" onerror="this.onerror=null;this.src=\'/assets/logo.png\'">' + duration + '<button class="atlas-yt-watch-overlay" type="button" title="' + ytEscape(t('Daha sonra izle', 'Watch later')) + '" aria-label="' + ytEscape(t('Daha sonra izle', 'Add to Watch later')) + '" onclick="event.stopPropagation();ytAddWatchLater(' + index + ')"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M19 3H5c-1.1 0-2 .9-2 2v16l9-4 9 4V5c0-1.1-.9-2-2-2zm0 14.9-7-3.1-7 3.1V5h14v12.9z"/></svg></button></div><div class="atlas-yt-card-body">' + avatar + '<div class="atlas-yt-card-copy"><h3 class="atlas-yt-card-title" onclick="ytPlay(' + index + ')">' + ytEscape(video.title) + '</h3><div class="atlas-yt-card-meta">' + meta + '</div>' + (actions ? '<div class="atlas-yt-actions">' + actions + '</div>' : '') + '</div></div></article>';
      }).join('');
    }

    function ytRenderUpNext(currentIndex) {
      var host = document.getElementById('ytUpNext');
      if (!host) return;
      var upcoming = ytItems.map(function(video, index) { return { video: video, index: index }; }).filter(function(item) {
        return item.index !== currentIndex && item.video && item.video.title && /^[A-Za-z0-9_-]{11}$/.test(item.video.id || '');
      }).slice(0, 12);
      if (!upcoming.length) {
        host.innerHTML = '<p class="atlas-yt-next-meta">' + ytEscape(t('Önerilen videolar burada görünecek.', 'More videos will appear here when available.')) + '</p>';
        return;
      }
      host.innerHTML = upcoming.map(function(item) {
        var video = item.video;
        var thumbnail = video.thumbnail || ('https://i.ytimg.com/vi/' + encodeURIComponent(video.id) + '/hqdefault.jpg');
        var nextMeta = video.channel_id ? '<button class="atlas-yt-channel-link" type="button" onclick="event.stopPropagation();ytOpenChannelFromVideo(' + item.index + ')">' + ytEscape(video.channel || 'YouTube') + '</button>' : ytEscape(video.channel || 'YouTube');
        var nextPublished = ytPublishedLabel(video);
        if (nextPublished) nextMeta += ' · ' + ytEscape(nextPublished);
        return '<article class="atlas-yt-next-card" role="button" tabindex="0" onclick="ytPlay(' + item.index + ')" onkeydown="if(event.keyCode===13||event.keyCode===32){event.preventDefault();ytPlay(' + item.index + ')}"><div class="atlas-yt-next-thumb"><img loading="lazy" src="' + ytEscape(thumbnail) + '" alt="" onerror="this.onerror=null;this.src=\'/assets/logo.png\'">' + (video.duration ? '<span class="atlas-yt-duration">' + ytEscape(video.duration) + '</span>' : '') + '</div><div class="atlas-yt-next-copy"><div class="atlas-yt-next-title">' + ytEscape(video.title) + '</div><div class="atlas-yt-next-meta">' + nextMeta + '</div></div></article>';
      }).join('');
    }

    function ytOpenChannelFromVideo(index) {
      var video = ytItems[index];
      if (!video || !video.channel_id) return;
      ytOpenChannel(video.channel_id, video.channel, video.channel_thumbnail);
    }

    function ytOpenChannelFromSubscription(index) {
      var channel = ytItems[index];
      if (!channel || !channel.id) return;
      ytOpenChannel(channel.id, channel.name, channel.thumbnail);
    }

    function ytOpenChannel(channelID, channelName, channelThumbnail) {
      if (!/^UC[A-Za-z0-9_-]{22}$/.test(channelID || '')) return;
      ++ytItemsRequest;
      if (ytChannelInfo && ytChannelInfo.id === channelID && (!document.getElementById('ytChannelPage').hidden || ytPlaybackFromChannel)) {
        if (ytPlaybackFromChannel) ytClosePlayer();
        return;
      }
      var alreadyInChannelFlow = !document.getElementById('ytChannelPage').hidden || ytPlaybackFromChannel || ytChannelReturnItems !== null;
      if (!alreadyInChannelFlow) {
        ytChannelReturnItems = ytItems.slice();
        ytChannelReturnSearchMode = ytSearchMode;
        ytChannelReturnView = ytView;
      }
      if (!document.getElementById('ytWatchPage').hidden) ytClosePlayer();
      ++ytChannelRequest;
      var requestID = ytChannelRequest;
      ytChannelInfo = { id: channelID, name: channelName || channelID, thumbnail: channelThumbnail || '' };
      ytChannelItems = [];
      ytItems = [];
      document.getElementById('ytChannelPage').hidden = false;
      document.getElementById('ytWatchPage').hidden = true;
      document.getElementById('ytResults').hidden = true;
      if (currentTab === 'youtube') updateContextSearchDock();
      document.getElementById('ytEmpty').hidden = true;
      document.querySelector('.atlas-yt-toolbar').hidden = true;
      document.getElementById('ytChannelPageId').textContent = channelID;
      document.getElementById('ytChannelPageName').textContent = ytChannelInfo.name;
      document.getElementById('ytChannelPageAvatar').outerHTML = ytChannelAvatarMarkup(ytChannelInfo.name, ytChannelInfo.thumbnail, 'ytChannelPageAvatar');
      document.getElementById('ytChannelSearch').value = '';
      document.getElementById('ytChannelSort').value = 'newest';
      ytChannelRange = 'all';
      document.querySelectorAll('#ytChannelDateFilters [data-range]').forEach(function(button) {
        button.classList.toggle('active', button.getAttribute('data-range') === 'all');
      });
      var empty = document.getElementById('ytChannelEmpty');
      empty.hidden = false;
      empty.querySelector('p').textContent = t('Kanal videoları yükleniyor…', 'Loading channel videos…');
      ytUpdateChannelSubscribeButton();
      var query = 'channel?id=' + encodeURIComponent(channelID) + '&name=' + encodeURIComponent(ytChannelInfo.name) + '&thumbnail=' + encodeURIComponent(ytChannelInfo.thumbnail);
      ytApi(query).then(function(channel) {
        if (requestID !== ytChannelRequest) return;
        ytChannelInfo = channel;
        ytChannelItems = channel.videos || [];
        ytItems = ytChannelItems.slice();
        document.getElementById('ytChannelPageName').textContent = channel.name || channelID;
        document.getElementById('ytChannelPageAvatar').outerHTML = ytChannelAvatarMarkup(channel.name || channelID, channel.thumbnail, 'ytChannelPageAvatar');
        ytUpdateChannelSubscribeButton();
        ytRenderChannelPage();
      }).catch(function(error) {
        if (requestID !== ytChannelRequest) return;
        empty.hidden = false;
        empty.querySelector('p').textContent = error.message || t('Kanal videoları yüklenemedi.', 'Could not load channel videos.');
        document.getElementById('ytChannelResults').innerHTML = '';
      });
    }

    function ytRenderChannelPage() {
      var host = document.getElementById('ytChannelResults');
      var empty = document.getElementById('ytChannelEmpty');
      if (!ytChannelInfo) return;
      var query = (document.getElementById('ytChannelSearch').value || '').trim().toLocaleLowerCase();
      var now = Date.now();
      var threshold = ytChannelRange === 'month' ? now - 30 * 86400000 : ytChannelRange === 'year' ? now - 365 * 86400000 : 0;
      var filtered = ytChannelItems.filter(function(video) {
        if (query && !(video.title || '').toLocaleLowerCase().includes(query)) return false;
        var published = ytPublishedTimestamp(video);
        if (threshold && (!published || published < threshold)) return false;
        return true;
      });
      var sort = document.getElementById('ytChannelSort').value;
      filtered.sort(function(a, b) {
        if (sort === 'title') return (a.title || '').localeCompare(b.title || '');
        var at = ytPublishedTimestamp(a);
        var bt = ytPublishedTimestamp(b);
        return sort === 'oldest' ? at - bt : bt - at;
      });
      ytItems = filtered;
      if (!filtered.length) {
        host.innerHTML = '';
        empty.hidden = false;
        empty.querySelector('p').textContent = ytChannelItems.length ? t('Filtrelerle eşleşen video yok.', 'No videos match these filters.') : t('Bu kanalda video bulunamadı.', 'No videos were found for this channel.');
        return;
      }
      var wasSearchMode = ytSearchMode;
      ytSearchMode = true;
      ytRender(filtered);
      ytSearchMode = wasSearchMode;
      host.innerHTML = document.getElementById('ytResults').innerHTML;
      document.getElementById('ytResults').innerHTML = '';
      empty.hidden = true;
    }

    function ytSetChannelRange(range, button) {
      ytChannelRange = range;
      document.querySelectorAll('#ytChannelDateFilters [data-range]').forEach(function(item) { item.classList.toggle('active', item === button); });
      ytRenderChannelPage();
    }

    function ytUpdateChannelSubscribeButton() {
      var button = document.getElementById('ytChannelSubscribe');
      if (!button || !ytChannelInfo) return;
      var subscribed = ytFollowedChannelIDs.has(ytChannelInfo.id);
      button.textContent = t(subscribed ? 'Abone olundu' : 'Abone ol', subscribed ? 'Subscribed' : 'Subscribe');
      button.classList.toggle('primary', !subscribed);
      button.setAttribute('aria-pressed', String(subscribed));
    }

    function ytToggleChannelSubscription() {
      if (!ytChannelInfo) return;
      var id = ytChannelInfo.id;
      var subscribed = ytFollowedChannelIDs.has(id);
      var request = subscribed
        ? ytApi('subscriptions/' + encodeURIComponent(id) + '?profile=' + encodeURIComponent(ytProfileId), { method: 'DELETE' })
        : ytApi('subscriptions', { method: 'POST', body: JSON.stringify({ profile_id: ytProfileId, channel_id: id, channel_name: ytChannelInfo.name, channel_thumbnail: ytChannelInfo.thumbnail }) });
      request.then(function() {
        if (subscribed) ytFollowedChannelIDs.delete(id); else ytFollowedChannelIDs.add(id);
        ytUpdateChannelSubscribeButton();
        showToast(t(subscribed ? 'Kanal aboneliklerden çıkarıldı.' : 'Kanala abone olundu.', subscribed ? 'Channel unsubscribed.' : 'Channel subscribed.'), 'check');
      }).catch(function(error) { showToast(error.message, 'warn'); });
    }

    function ytCloseChannelPage() {
      if (!document.getElementById('ytWatchPage').hidden) ytClosePlayer();
      ++ytChannelRequest;
      document.getElementById('ytChannelPage').hidden = true;
      document.getElementById('ytResults').hidden = false;
      document.querySelector('.atlas-yt-toolbar').hidden = false;
      ytChannelInfo = null;
      ytChannelItems = [];
      ytItems = ytChannelReturnItems || [];
      ytSearchMode = ytChannelReturnSearchMode;
      ytView = ytChannelReturnView;
      ytChannelReturnItems = null;
      document.querySelectorAll('#ytViewFilters [data-yt-view]').forEach(function(button) { button.classList.toggle('active', button.getAttribute('data-yt-view') === ytView && !ytSearchMode); });
      if (ytItems.length) ytRender(ytItems);
      else if (ytSearchMode) ytSetStatus(t('Sonuç bulunamadı.', 'No results found.'));
      else ytLoadView();
      if (currentTab === 'youtube') updateContextSearchDock();
    }

    function ytAddCurrentWatchLater() {
      if (ytPlayingIndex >= 0) ytAddWatchLater(ytPlayingIndex);
    }

    function ytFollowCurrentChannel() {
      if (ytPlayingIndex >= 0) ytFollowFromVideo(ytPlayingIndex);
    }

    function ytStartPlayback(player, status, requestId) {
      var playPromise = player.play();
      if (playPromise && typeof playPromise.catch === 'function') {
        playPromise.catch(function(error) {
          if (requestId !== ytStreamRequest) return;
          status.hidden = false;
          if (error && error.name === 'NotAllowedError') {
            status.textContent = t('Tarayıcı otomatik oynatmayı engelledi. Başlatmak için video üzerindeki oynat düğmesine dokunun.', 'Autoplay was blocked by the browser. Press the play button on the video to start.');
          } else {
            status.textContent = t('Video başlatılamadı: ', 'Could not start video: ') + ((error && error.message) || 'unknown playback error');
          }
        });
      }
    }

    function ytPlay(index) {
      var video = ytItems[index];
      if (!video) return;
      ytPlayingIndex = index;
      if (document.getElementById('ytWatchPage').hidden) {
        ytPlaybackFromChannel = !document.getElementById('ytChannelPage').hidden;
      }
      var playingChannel = video.channel || 'YouTube';
      document.getElementById('ytPlayingChannel').textContent = playingChannel;
      document.getElementById('ytPlayingChannelAvatar').outerHTML = ytChannelAvatarMarkup(playingChannel, video.channel_thumbnail, 'ytPlayingChannelAvatar', 'ytOpenChannelFromVideo(ytPlayingIndex)');
      var subscribeButton = document.getElementById('ytSubscribeCurrent');
      subscribeButton.hidden = !video.channel_id;
      subscribeButton.disabled = !!video.channel_id && ytFollowedChannelIDs.has(video.channel_id);
      subscribeButton.textContent = subscribeButton.disabled ? t('Abone olundu', 'Subscribed') : t('Abone ol', 'Subscribe');
      ytRenderUpNext(index);
      var requestId = ++ytStreamRequest;
      var player = document.getElementById('ytPlayerVideo');
      var status = document.getElementById('ytPlayerStatus');
      if (ytHlsPlayer) { ytHlsPlayer.destroy(); ytHlsPlayer = null; }
      player.pause();
      player.removeAttribute('src');
      player.load();
      player.onerror = function() {
        if (requestId !== ytStreamRequest) return;
        var code = player.error ? player.error.code : 0;
        var reason = code === 2 ? 'network error' : code === 3 ? 'decode error' : code === 4 ? 'unsupported media source' : 'media error';
        status.hidden = false;
        status.textContent = t('Akış oynatılamadı: ', 'Playback failed: ') + reason + (code ? ' (' + code + ')' : '');
      };
      player.onplaying = function() {
        if (requestId === ytStreamRequest) status.hidden = true;
      };
      status.hidden = false;
      status.textContent = t('YouTube akışı hazırlanıyor…', 'Resolving YouTube stream…');
      document.getElementById('ytPlayingTitle').textContent = video.title || 'YouTube';
      document.getElementById('ytWatchPage').hidden = false;
      document.getElementById('ytChannelPage').hidden = true;
      document.getElementById('ytResults').hidden = true;
      document.getElementById('ytEmpty').hidden = true;
      document.querySelector('.atlas-yt-toolbar').hidden = true;
      ytApi('stream?id=' + encodeURIComponent(video.id)).then(function(stream) {
        if (requestId !== ytStreamRequest) return;
        if (!stream.url) throw new Error(t('Bu video için oynatılabilir akış bulunamadı.', 'No playable stream was found for this video.'));
        player.dataset.atlasPreviewSource = stream.url;
        player.dataset.atlasPreviewFormat = stream.format || 'direct';
        delete player.dataset.atlasLive;
        status.hidden = true;
        if (stream.format === 'hls' && window.Hls && Hls.isSupported()) {
          ytHlsPlayer = new Hls({ enableWorker: true });
          ytHlsPlayer.loadSource(stream.url);
          ytHlsPlayer.attachMedia(player);
          ytHlsPlayer.on(Hls.Events.ERROR, function(event, data) {
            if (data.fatal && requestId === ytStreamRequest) {
              status.hidden = false;
              status.textContent = t('Akış oynatılamadı. Video kısıtlı olabilir; YouTube’da açmayı deneyin.', 'Playback failed. The video may be restricted; try opening it on YouTube.');
              ytHlsPlayer.destroy();
              ytHlsPlayer = null;
            }
          });
          ytHlsPlayer.on(Hls.Events.MANIFEST_PARSED, function() { ytStartPlayback(player, status, requestId); });
        } else if (stream.format !== 'hls' || player.canPlayType('application/vnd.apple.mpegurl')) {
          // Assigning src starts the native load; calling load() again here can
          // abort the play() request before the browser has begun playback.
          player.src = stream.url;
          ytStartPlayback(player, status, requestId);
        } else {
          status.hidden = false;
          status.textContent = t('Bu tarayıcı HLS akışını desteklemiyor.', 'This browser does not support HLS playback.');
        }
      }).catch(function(error) {
        if (requestId !== ytStreamRequest) return;
        status.hidden = false;
        status.textContent = error.message || t('Akış başlatılamadı.', 'Could not start the stream.');
      });
      ytApi('history', { method: 'POST', body: JSON.stringify({ profile_id: ytProfileId, video: video }) }).catch(function() {});
    }

    function ytClosePlayer() {
      var returnToChannel = ytPlaybackFromChannel;
      ytPlaybackFromChannel = false;
      document.getElementById('ytWatchPage').hidden = true;
      document.getElementById('ytChannelPage').hidden = !returnToChannel;
      document.getElementById('ytResults').hidden = returnToChannel;
      document.getElementById('ytEmpty').hidden = returnToChannel || ytItems.length > 0;
      if (currentTab === 'youtube') updateContextSearchDock();
      document.querySelector('.atlas-yt-toolbar').hidden = returnToChannel;
      ytStreamRequest++;
      var player = document.getElementById('ytPlayerVideo');
      player.pause();
      if (ytHlsPlayer) { ytHlsPlayer.destroy(); ytHlsPlayer = null; }
      player.removeAttribute('src');
      player.load();
      if (ytView === 'history' && !ytSearchMode) window.setTimeout(ytLoadView, 260);
    }

    function ytAddWatchLater(index) {
      var video = ytItems[index];
      if (!video) return;
      ytApi('watch-later', { method: 'POST', body: JSON.stringify({ profile_id: ytProfileId, video: video }) }).then(function() {
        showToast(t('Daha sonra izlenecekler listesine eklendi.', 'Added to Watch later.'), 'check');
      }).catch(function(error) { showToast(error.message, 'warn'); });
    }

    function ytRemoveWatchLater(index) {
      var video = ytItems[index];
      if (!video) return;
      ytApi('watch-later/' + encodeURIComponent(video.id) + '?profile=' + encodeURIComponent(ytProfileId), { method: 'DELETE' }).then(ytLoadView).catch(function(error) { showToast(error.message, 'warn'); });
    }

    function ytFollowFromVideo(index) {
      var video = ytItems[index];
      if (!video || !video.channel_id) return;
      ytApi('subscriptions', { method: 'POST', body: JSON.stringify({ profile_id: ytProfileId, channel_id: video.channel_id, channel_name: video.channel || video.channel_id, channel_thumbnail: video.channel_thumbnail || '' }) }).then(function() {
        ytFollowedChannelIDs.add(video.channel_id);
        if (index === ytPlayingIndex) {
          var subscribeButton = document.getElementById('ytSubscribeCurrent');
          subscribeButton.disabled = true;
          subscribeButton.textContent = t('Abone olundu', 'Subscribed');
        }
        if (!document.getElementById('ytChannelPage').hidden) ytRenderChannelPage(); else ytRender(ytItems);
        showToast(t('Kanal takip edildi.', 'Channel followed.'), 'check');
      }).catch(function(error) { showToast(error.message, 'warn'); });
    }

    function ytUnfollow(index) {
      var channel = ytItems[index];
      if (!channel) return;
      ytApi('subscriptions/' + encodeURIComponent(channel.id) + '?profile=' + encodeURIComponent(ytProfileId), { method: 'DELETE' }).then(function() {
        ytFollowedChannelIDs.delete(channel.id);
        return ytLoadView();
      }).catch(function(error) { showToast(error.message, 'warn'); });
    }

    function ytAddProfile() {
      ytCloseProfileMenu();
      var name = window.prompt(t('Yeni Atlas YouTube profili adı:', 'Name for the new Atlas YouTube profile:'));
      if (!name) return;
      ytApi('profiles', { method: 'POST', body: JSON.stringify({ name: name }) }).then(function(profile) {
        ytProfileId = profile.id;
        localStorage.setItem(ytUserProfileKey(), ytProfileId);
        return ytLoadProfiles();
      }).catch(function(error) { showToast(error.message, 'warn'); });
    }

    function updateLibraryBadges(count) {
      const str = String(count || 0);
      const railBadge = document.getElementById('railLibCountBadge');
      const bottomBadge = document.getElementById('bottomLibCountBadge');
      const ovBadge = document.getElementById('ovLibCount');
      if (railBadge) railBadge.textContent = str;
      if (bottomBadge) bottomBadge.textContent = str;
      if (ovBadge) ovBadge.textContent = str;
    }

    async function loadLibrary() {
      if (isMultiUser && !currentUser) {
        libraryItems = [];
        updateLibraryBadges(0);
        renderLibrary();
        updateDetailLibraryButton();
        return;
      }
      try {
        const res = await fetch('/api/library', { headers: authHeaders() });
        if (res.status === 401) {
          if (isMultiUser) openAuthModal('login', true);
          return;
        }
        libraryItems = await res.json() || [];
        updateLibraryBadges(libraryItems.length);
        renderLibrary();
        updateDetailLibraryButton();
      } catch (e) {
        console.error(e);
      }
    }

    function filterLibrary(type, btn) {
      activeFilter = type;
      btn.parentElement.querySelectorAll('.m3-filter-chip').forEach(p => p.classList.remove('active'));
      btn.classList.add('active');
      renderLibrary();
    }

    function renderLibrary() {
      const grid = document.getElementById('libraryGrid');
      let filtered = libraryItems;
      if (activeFilter !== 'all') {
        filtered = filtered.filter(it => it.type === activeFilter);
      }
      var libraryQuery = ((document.getElementById('librarySearchInput') || {}).value || '').trim().toLocaleLowerCase();
      if (libraryQuery) {
        filtered = filtered.filter(function(item) {
          return [item.title, item.original_title, item.year].some(function(value) {
            return String(value || '').toLocaleLowerCase().indexOf(libraryQuery) >= 0;
          });
        });
      }

      if (filtered.length === 0) {
        grid.innerHTML = '<div class="m3-empty-state" style="grid-column: 1/-1;">' +
          '<svg class="m3-empty-icon" viewBox="0 0 24 24"><path d="M4 6H2v14c0 1.1.9 2 2 2h14v-2H4V6zm16-4H8c-1.1 0-2 .9-2 2v12c0 1.1.9 2 2 2h12c1.1 0 2-.9 2-2V4c0-1.1-.9-2-2-2zm-8 12.5v-9l6 4.5-6 4.5z"/></svg>' +
          '<h3 style="font-size:17px; color:var(--md-sys-color-on-surface);">' + (libraryQuery ? t('Aramanızla eşleşen içerik yok.', 'No matching library items.') : t('Kütüphanenizde henüz içerik yok.', 'Your library is empty.')) + '</h3>' +
          '<p style="font-size:13px;">' + t('Keşfet sekmesinden arama yaparak film, dizi ve anime ekleyebilirsiniz.', 'Browse or search from Discover to add movies, series, and anime.') + '</p>' +
        '</div>';
        return;
      }

      grid.innerHTML = filtered.map(it => {
        const badgeClass = it.type === 'anime' ? 'm3-badge-anime' : (it.type === 'series' ? 'm3-badge-series' : 'm3-badge-movie');
        const badgeLabel = mediaTypeBadgeHtml(it.type);
        const poster = it.poster_url || POSTER_FALLBACK;
        const workingSet = new Set(it.working_providers || []);

        let relevantProvs = [...providerList];
        if (workingSet.size > 0) {
          relevantProvs.sort((a, b) => (workingSet.has(b.id) ? 1 : 0) - (workingSet.has(a.id) ? 1 : 0));
        }

        let provOptions = '<option value="auto">' + t('Otomatik (En Yüksek Kalite)', 'Auto (Best Quality)') + '</option>';
        relevantProvs.forEach(p => {
          const selected = (it.selected_provider === p.id) ? 'selected' : '';
          const suffix = workingSet.has(p.id) ? t(' — Doğrulandı', ' — Verified') : '';
          provOptions += '<option value="' + escapeHtml(p.id) + '" ' + selected + '>' + escapeHtml(p.title || p.name) + suffix + '</option>';
        });

        const workInfo = workingSet.size > 0 ? (workingSet.size + t(' kaynak doğrulandı', ' verified')) : t('Yayına Hazır', 'Ready');
        const vlcBtn = (it.type === 'movie')
          ? '<button class="m3-card-btn vlc m3-ripple-container" onclick="playMovieInVLC(\'' + escapeHtml(it.id) + '\')">' + atlasIcon('play', 16) + '<span>' + t("VLC'de Oynat", 'Play in VLC') + '</span></button>'
          : '<button class="m3-card-btn vlc m3-ripple-container" onclick="openSourceFinder(\'' + escapeHtml(it.id) + '\')">' + atlasIcon('play', 16) + '<span>' + t('Bölüm Seç & Oynat', 'Select Episode') + '</span></button>';
        const browserBtn = '<button class="m3-card-btn primary m3-ripple-container" onclick="playLibraryItemInBrowser(' + JSON.stringify(it.id).replace(/"/g, '&quot;') + ')">' + atlasIcon('play', 16) + '<span>' + t('Tarayıcıda Oynat', 'Play in Browser') + '</span></button>';

        return '<div class="m3-media-card">' +
          '<div class="m3-poster-box">' +
            '<img class="m3-poster-img" src="' + escapeHtml(poster) + '" loading="lazy" alt="' + escapeHtml(it.title) + '" role="button" tabindex="0" onclick="openMediaDetailById(' + Number(it.tmdb_id) + ',\'' + escapeHtml(it.type || 'movie') + '\')" onkeydown="if(event.key===\'Enter\'||event.key===\' \'){openMediaDetailById(' + Number(it.tmdb_id) + ',\'' + escapeHtml(it.type || 'movie') + '\')}" onerror="this.onerror=null;this.src=POSTER_FALLBACK;">' +
            '<div class="m3-poster-scrim"></div>' +
            '<span class="m3-badge-type ' + badgeClass + '">' + badgeLabel + '</span>' +
          '</div>' +
          '<div class="m3-card-body">' +
            '<div>' +
              '<div class="m3-card-title" role="button" tabindex="0" onclick="openMediaDetailById(' + Number(it.tmdb_id) + ',\'' + escapeHtml(it.type || 'movie') + '\')" title="' + escapeHtml(it.title) + '">' + escapeHtml(it.title) + '</div>' +
              '<div class="m3-card-meta"><span>' + escapeHtml(it.year || 'N/A') + '</span> • <span style="color:var(--atlas-success-soft); font-weight:600;">' + workInfo + '</span></div>' +
            '</div>' +
            '<div>' +
              '<label style="font-size:10.5px; color:var(--md-sys-color-on-surface-variant); display:block; margin-bottom:4px;">' + t('Oynatma Kaynağı:', 'Playback Source:') + '</label>' +
              '<select class="m3-card-select" onchange="changeProvider(\'' + escapeHtml(it.id) + '\', this.value)">' +
                provOptions +
              '</select>' +
            '</div>' +
            vlcBtn +
            browserBtn +
            '<button class="m3-card-btn m3-ripple-container" onclick="openSourceFinder(\'' + escapeHtml(it.id) + '\')">' +
              '<svg class="m3-icon" style="width:16px;height:16px;" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>' +
              '<span>' + t('Kaynakları Bul', 'Find Sources') + '</span>' +
            '</button>' +
            '<button class="m3-card-btn danger m3-ripple-container" onclick="removeFromLibrary(\'' + escapeHtml(it.id) + '\', \'' + escapeHtml(it.title).replace(/'/g, "\\'") + '\')">' +
              atlasIcon('trash', 16) +
              '<span>' + t('Kütüphaneden Çıkar', 'Remove') + '</span>' +
            '</button>' +
          '</div>' +
        '</div>';
      }).join('');
    }

    function openSourceFinder(itemId) {
      const it = libraryItems.find(x => x.id === itemId);
      if (!it) return;
      activeModalItem = it;
      document.getElementById('modalItemTitle').textContent = it.title + (it.year ? ' (' + it.year + ')' : '');
      const isMovie = (it.type === 'movie');
      document.getElementById('lblSeason').style.display = isMovie ? 'none' : 'inline';
      document.getElementById('modalSeason').style.display = isMovie ? 'none' : 'inline-block';
      document.getElementById('lblEpisode').style.display = isMovie ? 'none' : 'inline';
      document.getElementById('modalEpisode').style.display = isMovie ? 'none' : 'inline-block';
      document.getElementById('modalSeason').value = 1;
      document.getElementById('modalEpisode').value = 1;
      document.getElementById('sourceModal').classList.add('open');
      scanSourcesForModal();
    }

    function closeSourceModal() {
      document.getElementById('sourceModal').classList.remove('open');
      activeModalItem = null;
    }

    async function scanSourcesForModal() {
      if (!activeModalItem) return;
      const it = activeModalItem;
      const s = parseInt(document.getElementById('modalSeason').value || '1', 10);
      const e = parseInt(document.getElementById('modalEpisode').value || '1', 10);
      const listEl = document.getElementById('modalSourceList');
      listEl.innerHTML = '<div class="m3-empty-state" style="gap:10px;">' + atlasSpinner(true) + '<div>' + t('Sağlayıcılar eşzamanlı taranıyor ve doğrulanıyor...', 'Scanning and verifying providers...') + '</div><div style="font-size:12px; color:var(--md-sys-color-on-surface-variant);">' + t("Beklemek istemiyorsanız üstteki Tarayıcıda Oynat veya VLC'de Aç seçeneğini kullanabilirsiniz.", 'Or use Play in Browser or Open in VLC above to start immediately.') + '</div></div>';

      try {
        const u = '/api/sources?type=' + encodeURIComponent(it.type) +
          '&tmdb_id=' + encodeURIComponent(it.tmdb_id) +
          '&title=' + encodeURIComponent(it.title) +
          '&original_title=' + encodeURIComponent(it.original_title || '') +
          '&year=' + encodeURIComponent(it.year || '') +
          '&season=' + s + '&episode=' + e;

        const res = await fetch(u, { headers: authHeaders() });
        const data = await res.json();
        const sources = (data && data.sources) ? data.sources : [];

        if (sources.length === 0) {
          listEl.innerHTML = '<div class="m3-empty-state" style="gap:8px;">' + atlasIcon('warn', 28, 'color:var(--md-sys-color-error);') + '<div style="color:var(--md-sys-color-error);">' + t('Bu bölüm için şu an aktif bir yayın kaynağı bulunamadı.', 'No active stream sources found for this title.') + '</div></div>';
          return;
        }

        await loadLibrary();

        const bestQual = sources[0].quality || '1080p';
        let html = '<div class="m3-source-row" style="border-color: rgba(52, 211, 153, 0.4); background: rgba(52, 211, 153, 0.08);">' +
          '<div class="m3-source-row-info">' +
            '<div class="m3-source-row-name" style="display:flex;align-items:center;gap:6px;">' + atlasIcon('bolt', 16, 'color:var(--atlas-success);') + '<span>' + t('Otomatik En İyi (Akıllı Öncelik)', 'Auto Best (Smart Priority)') + '</span> <span class="m3-status-chip" style="font-size:10px; padding:2px 8px;">' + escapeHtml(bestQual) + '</span></div>' +
            '<div class="m3-source-row-sub">' + t('Orijinal ses ve altyazı öncelikli olarak tüm kaynaklar arasından otomatik seçer', 'Automatically selects the best verified stream across all providers') + '</div>' +
          '</div>' +
          '<div class="m3-source-row-actions" style="display:flex; flex-wrap:wrap; gap:8px;">' +
            '<button class="m3-pill-btn vlc m3-ripple-container" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="playModalCurrentInVLC(\'auto\', \'sub\')">' + atlasIcon('play', 14) + '<span>' + t('Altyazılı', 'Subtitled') + '</span></button>' +
            '<button class="m3-pill-btn vlc m3-ripple-container" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="playModalCurrentInVLC(\'auto\', \'dub\')">' + atlasIcon('play', 14) + '<span>' + t('Dublaj', 'Dubbed') + '</span></button>' +
            '<button class="m3-pill-btn primary m3-ripple-container" style="height:32px; padding:0 12px; font-size:11.5px;" onclick="selectWorkingProvider(\'' + escapeHtml(it.id) + '\', \'auto\')">' + t('Varsayılan Yap', 'Set Default') + '</button>' +
          '</div>' +
        '</div>';

        const grouped = [];
        const groupMap = {};
        sources.forEach(src => {
          if (!groupMap[src.provider_id]) {
            groupMap[src.provider_id] = {
              provider_id: src.provider_id,
              provider_name: src.provider_name,
              variants: []
            };
            grouped.push(groupMap[src.provider_id]);
          }
          groupMap[src.provider_id].variants.push(src);
        });

        grouped.forEach((grp, idx) => {
          const isCurrent = (it.selected_provider === grp.provider_id);
          html += '<div class="m3-source-row" style="flex-direction:column; align-items:stretch; gap:10px;">' +
            '<div style="display:flex; align-items:center; justify-content:space-between; flex-wrap:wrap; gap:8px;">' +
              '<div class="m3-source-row-info">' +
                '<div class="m3-source-row-name">' + (idx + 1) + '. ' + escapeHtml(grp.provider_name) + '</div>' +
              '</div>' +
              '<div style="display:flex; align-items:center; gap:8px;">' +
                '<button class="m3-pill-btn ' + (isCurrent ? '' : 'primary') + ' m3-ripple-container" style="height:30px; padding:0 12px; font-size:11px;" onclick="selectWorkingProvider(\'' + escapeHtml(it.id) + '\', \'' + escapeHtml(grp.provider_id) + '\')">' +
                  (isCurrent ? (atlasIcon('check', 13) + '<span>' + t('Seçili Sağlayıcı', 'Selected') + '</span>') : t('Sağlayıcıyı Seç', 'Select')) +
                '</button>' +
              '</div>' +
            '</div>' +
            '<div style="display:flex; flex-direction:column; gap:6px; padding-left:12px; border-left:2px solid var(--md-sys-color-outline-variant);">' +
              grp.variants.map(v => {
                const aIcon = v.audio_type === 'dub' ? atlasIcon('mic', 14, 'color:var(--atlas-gold);') : atlasIcon('subtitles', 14, 'color:var(--atlas-sky);');
                const aLbl = stripEmoji(v.audio_label) || (v.audio_type === 'dub' ? t('Türkçe Dublaj', 'Turkish Dub') : t('Türkçe Altyazı', 'Turkish Sub'));
                const qList = (v.available_qualities && v.available_qualities.length > 0) ? v.available_qualities : [v.quality];
                const qChips = qList.map(q => {
                  return '<button class="m3-chip m3-ripple-container" style="height:22px; font-size:10px; padding:0 8px; cursor:pointer; background:rgba(245,152,121,0.14); border:1px solid rgba(245,152,121,0.35); color:var(--md-sys-color-primary);" onclick="playModalCurrentInVLC(\'' + escapeHtml(grp.provider_id) + '\', \'' + escapeHtml(v.audio_type) + '\', \'' + escapeHtml(q) + '\')" title="' + escapeHtml(q) + ' VLC">' +
                    escapeHtml(q) +
                  '</button>';
                }).join('');

                return '<div style="display:flex; flex-direction:column; gap:6px; background:var(--md-sys-color-surface-container-high); padding:8px 10px; border-radius:8px;">' +
                  '<div style="display:flex; align-items:center; justify-content:space-between; flex-wrap:wrap; gap:6px;">' +
                    '<div style="display:flex; align-items:center; gap:7px;">' +
                      aIcon +
                      '<span style="font-size:12.5px; font-weight:600; color:var(--md-sys-color-on-surface);">' + escapeHtml(aLbl) + '</span>' +
                      '<span class="m3-status-chip" style="font-size:10px; padding:2px 8px;">' + escapeHtml(v.quality) + ' • ' + escapeHtml(v.format) + '</span>' +
                    '</div>' +
                    '<div style="display:flex; align-items:center; gap:6px;">' +
                      '<button class="m3-pill-btn primary m3-ripple-container" style="height:28px; padding:0 10px; font-size:11px;" onclick="playModalCurrentInBrowser(\'' + escapeHtml(grp.provider_id) + '\', \'' + escapeHtml(v.audio_type) + '\')">' + atlasIcon('play', 13) + '<span>' + t('Tarayıcıda Oynat', 'Browser') + '</span></button>' +
                      '<button class="m3-pill-btn vlc m3-ripple-container" style="height:28px; padding:0 10px; font-size:11px;" onclick="playModalCurrentInVLC(\'' + escapeHtml(grp.provider_id) + '\', \'' + escapeHtml(v.audio_type) + '\')">' + atlasIcon('play', 13) + '<span>' + t("VLC'de Aç", 'VLC') + '</span></button>' +
                      '<button class="m3-pill-btn m3-ripple-container" style="height:28px; padding:0 10px; font-size:11px;" onclick="copyWorkingStreamURL(\'' + escapeHtml(grp.provider_id) + '\', ' + s + ', ' + e + ', \'' + escapeHtml(v.audio_type) + '\')">' + atlasIcon('copy', 12) + '<span>' + t('Kopyala', 'Copy') + '</span></button>' +
                    '</div>' +
                  '</div>' +
                  (qList.length > 1 ? '<div style="display:flex; align-items:center; flex-wrap:wrap; gap:5px; margin-top:2px;"><span style="font-size:10.5px; color:var(--md-sys-color-on-surface-variant); margin-right:4px;">' + t('Çözünürlükler:', 'Qualities:') + '</span>' + qChips + '</div>' : '') +
                '</div>';
              }).join('') +
            '</div>' +
          '</div>';
        });

        listEl.innerHTML = html;
      } catch (err) {
        listEl.innerHTML = '<div class="m3-empty-state"><div style="color:var(--md-sys-color-error);">Tarama sırasında hata oluştu.</div></div>';
      }
    }

    async function selectWorkingProvider(itemId, provId) {
      await changeProvider(itemId, provId);
      await loadLibrary();
      closeSourceModal();
    }

    function copyWorkingStreamURL(provId, s, e, audioType, quality) {
      if (!activeModalItem) return;
      const it = activeModalItem;
      const audio = audioType || 'auto';
      const qual = quality || 'auto';
      const url = getReachableBaseOrigin() + '/stream/resolve?type=' + encodeURIComponent(it.type) +
        '&tmdb_id=' + encodeURIComponent(it.tmdb_id) +
        '&title=' + encodeURIComponent(it.title) +
        '&original_title=' + encodeURIComponent(it.original_title || '') +
        '&year=' + encodeURIComponent(it.year || '') +
        '&season=' + s + '&episode=' + e +
        '&provider=' + encodeURIComponent(provId) +
        '&audio=' + encodeURIComponent(audio) +
        '&quality=' + encodeURIComponent(qual);
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(url).then(() => {
          showToast(t('Doğrulanmış yayın linki kopyalandı!', 'Verified stream URL copied!'), 'copy');
        });
      } else {
        prompt('Stream URL:', url);
      }
    }

    var discoverHomeData = null;
    var activeDiscoverFeed = 'trending';

    async function loadDiscoverHome() {
      var resultsEl = document.getElementById('searchResults');
      if (!searchInputEl || searchInputEl.value.trim()) return;
      if (discoverHomeData) {
        renderDiscoverHome();
        return;
      }
      if (resultsEl) resultsEl.innerHTML = renderMediaSkeletons(8);
      try {
        var res = await fetch('/api/tmdb/home', { headers: authHeaders() });
        if (!res.ok) throw new Error('status ' + res.status);
        discoverHomeData = await res.json();
        renderDiscoverHome();
      } catch (e) {
        discoverHomeData = null;
        renderDiscoverOfflineFallback();
      }
    }

    function selectDiscoverFeed(feedKey, btn) {
      activeDiscoverFeed = feedKey;
      var wrap = document.getElementById('discoverFeedTabs');
      if (wrap) wrap.querySelectorAll('.m3-filter-chip').forEach(function(c) { c.classList.remove('active'); });
      if (btn) btn.classList.add('active');
      renderDiscoverHome();
    }

    function quickSearchTerm(term) {
      if (!searchInputEl) return;
      searchInputEl.value = term;
      searchClearBtn.style.display = 'flex';
      doSearch(term);
    }

    function renderDiscoverOfflineFallback() {
      if (searchInputEl && searchInputEl.value.trim()) return;
      var heroEl = document.getElementById('discoverHeroContainer');
      if (heroEl) heroEl.innerHTML = '';
      var tabsEl = document.getElementById('discoverFeedTabs');
      if (tabsEl) tabsEl.style.display = 'none';
      var cntEl = document.getElementById('searchResultCount');
      if (cntEl) cntEl.textContent = '';
      var samples = ['Inception', 'Breaking Bad', 'Solo Leveling', 'Dune', 'Attack on Titan'];
      var resultsEl = document.getElementById('searchResults');
      if (resultsEl) {
        resultsEl.innerHTML = '<div class="m3-empty-state" style="grid-column:1/-1; padding:38px 18px;">' +
          atlasIcon('film', 36, 'color:var(--md-sys-color-primary);opacity:0.85;') +
          '<h3 style="font-size:17px; color:var(--md-sys-color-on-surface); margin-top:6px;">' + t('Film, dizi veya anime arayın', 'Search movies, series, or anime') + '</h3>' +
          '<p style="font-size:13px;">' + t('Yukarıdaki arama çubuğunu kullanın veya aşağıdaki popüler başlıkları deneyin.', 'Use the search bar above or try a quick query below.') + '</p>' +
          '<div class="atlas-quick-pills">' +
            samples.map(function(s) {
              return '<button class="m3-pill-btn m3-ripple-container" style="height:32px;padding:0 13px;font-size:12px;" onclick="quickSearchTerm(\'' + s + '\')">' + s + '</button>';
            }).join('') +
          '</div>' +
        '</div>';
      }
    }

    function renderMediaCardItem(it) {
      var badgeClass = it.type === 'anime' ? 'm3-badge-anime' : (it.type === 'series' ? 'm3-badge-series' : 'm3-badge-movie');
      var badgeLabel = mediaTypeBadgeHtml(it.type);
      var poster = it.poster_url || POSTER_FALLBACK;
      var rating = it.rating ? (atlasIcon('star', 11, 'color:var(--atlas-gold);') + '<span>' + Number(it.rating).toFixed(1) + '</span>') : '';

      return '<div class="m3-media-card">' +
        '<div class="m3-poster-box">' +
          '<img class="m3-poster-img" src="' + escapeHtml(poster) + '" loading="lazy" alt="' + escapeHtml(it.title) + '" role="button" tabindex="0" data-type="' + escapeHtml(it.type || 'movie') + '" onclick="openMediaDetailById(' + Number(it.id) + ',this.dataset.type)" onkeydown="if(event.key===\'Enter\'||event.key===\' \')this.click()" onerror="this.onerror=null;this.src=POSTER_FALLBACK;">' +
          '<div class="m3-poster-scrim"></div>' +
          '<span class="m3-badge-type ' + badgeClass + '">' + badgeLabel + '</span>' +
          (rating ? '<span class="m3-rating-badge">' + rating + '</span>' : '') +
        '</div>' +
        '<div class="m3-card-body">' +
          '<div>' +
            '<div class="m3-card-title" role="button" tabindex="0" data-type="' + escapeHtml(it.type || 'movie') + '" onclick="openMediaDetailById(' + Number(it.id) + ',this.dataset.type)" onkeydown="if(event.key===\'Enter\'||event.key===\' \')openMediaDetailById(' + Number(it.id) + ',this.dataset.type)" title="' + escapeHtml(it.title) + '">' + escapeHtml(it.title) + '</div>' +
            '<div class="m3-card-meta"><span>' + escapeHtml(it.year || 'N/A') + '</span></div>' +
          '</div>' +
        '</div>' +
      '</div>';
    }

    function renderDiscoverHome() {
      if (searchInputEl && searchInputEl.value.trim()) return;
      var heroEl = document.getElementById('discoverHeroContainer');
      var tabsEl = document.getElementById('discoverFeedTabs');
      var headerEl = document.getElementById('searchHeader');
      var cntEl = document.getElementById('searchResultCount');
      var resultsEl = document.getElementById('searchResults');
      renderWatchProgress();
      if (!discoverHomeData) { renderDiscoverOfflineFallback(); return; }

      if (tabsEl) tabsEl.style.display = 'flex';
      if (headerEl) headerEl.textContent = t('Öne Çıkanlar', 'Discover');

      var hero = discoverHomeData.hero || (discoverHomeData.trending && discoverHomeData.trending[0]) || null;
      if (heroEl && hero && (hero.backdrop_url || hero.poster_url)) {
        var isAddedHero = libraryItems.some(function(lib) { return lib.tmdb_id === hero.id; });
        var heroBtn = isAddedHero
          ? '<button class="m3-pill-btn" onclick="switchTab(\'library\')" style="background:rgba(52,211,153,0.18);border-color:rgba(52,211,153,0.45);color:#A7F3D0;">' + atlasIcon('check', 15) + '<span>' + t('Kütüphanede', 'In Library') + '</span></button>'
          : '<button class="m3-pill-btn primary m3-ripple-container" onclick="addToLibrary(' + JSON.stringify(hero).replace(/"/g, '&quot;') + ')">' + atlasIcon('plus', 16) + '<span>' + t('Kütüphaneme Ekle', 'Add to Library') + '</span></button>';
        heroEl.innerHTML = '<div class="atlas-hero">' +
          '<img class="atlas-hero-bg" src="' + escapeHtml(hero.backdrop_url || hero.poster_url) + '" alt="' + escapeHtml(hero.title) + '" loading="eager">' +
          '<div class="atlas-hero-scrim"></div>' +
          '<div class="atlas-hero-body">' +
            '<div class="atlas-hero-kicker">' + atlasIcon('bolt', 13) + '<span>' + t('Haftanın Öne Çıkanı', 'Featured This Week') + '</span></div>' +
            '<div class="atlas-hero-title">' + escapeHtml(hero.title) + '</div>' +
            '<div class="atlas-hero-meta">' +
              (hero.year ? '<span>' + escapeHtml(hero.year) + '</span>' : '') +
              (hero.rating ? '<span style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('star', 13, 'color:#F8B477;') + Number(hero.rating).toFixed(1) + '</span>' : '') +
              (hero.genres && hero.genres.length ? '<span>' + escapeHtml(hero.genres.slice(0, 3).join(' · ')) + '</span>' : '') +
            '</div>' +
            (hero.overview ? '<div class="atlas-hero-overview">' + escapeHtml(hero.overview) + '</div>' : '') +
            '<div class="atlas-title-actions">' + heroBtn + '<button class="m3-pill-btn" onclick="openMediaDetailById(' + Number(hero.id) + ',\'' + escapeHtml(hero.type || 'movie') + '\')">' + atlasIcon('info', 15) + '<span>' + t('Detaylar', 'Details') + '</span></button></div>' +
          '</div>' +
        '</div>';
      } else if (heroEl) {
        heroEl.innerHTML = '';
      }

      var list = (discoverHomeData[activeDiscoverFeed] || discoverHomeData.trending || []).slice();
      if (activeSearchFilter !== 'all') {
        list = list.filter(function(it) { return it.type === activeSearchFilter; });
      }
      if (cntEl) cntEl.textContent = list.length ? (list.length + t(' içerik', ' titles')) : '';
      if (!list.length) {
        renderDiscoverOfflineFallback();
        return;
      }
      if (resultsEl) resultsEl.innerHTML = list.slice(0, 24).map(renderMediaCardItem).join('');
    }

    const searchInputEl = document.getElementById('searchInput');
    const searchClearBtn = document.getElementById('searchClearBtn');

    searchInputEl.addEventListener('input', (e) => {
      clearTimeout(searchTimeout);
      const q = e.target.value.trim();
      searchClearBtn.style.display = q ? 'flex' : 'none';
      if (!q) {
        lastSearchResults = [];
        renderDiscoverHome();
        return;
      }
      searchTimeout = setTimeout(() => doSearch(q), 280);
    });

    function clearSearch() {
      searchInputEl.value = '';
      searchClearBtn.style.display = 'none';
      lastSearchResults = [];
      renderDiscoverHome();
      searchInputEl.focus();
    }

    function filterSearchResults(type, btn) {
      activeSearchFilter = type;
      btn.parentElement.querySelectorAll('.m3-filter-chip').forEach(p => p.classList.remove('active'));
      btn.classList.add('active');
      if (searchInputEl && searchInputEl.value.trim()) {
        renderSearchResults();
      } else {
        renderDiscoverHome();
      }
    }

    async function doSearch(query) {
      const heroEl = document.getElementById('discoverHeroContainer');
      const tabsEl = document.getElementById('discoverFeedTabs');
      const headerEl = document.getElementById('searchHeader');
      if (heroEl) heroEl.innerHTML = '';
      if (tabsEl) tabsEl.style.display = 'none';
      if (headerEl) headerEl.textContent = t('Arama Sonuçları', 'Search Results');
      const resultsContainer = document.getElementById('searchResults');
      resultsContainer.innerHTML = renderMediaSkeletons(8);
      try {
        const res = await fetch('/api/search?q=' + encodeURIComponent(query));
        lastSearchResults = await res.json() || [];
        renderSearchResults();
      } catch (e) {
        resultsContainer.innerHTML = '<div class="m3-empty-state" style="grid-column:1/-1;color:var(--md-sys-color-error);">' + atlasIcon('warn', 26) + '<div>' + t('Arama sırasında hata oluştu.', 'Search failed.') + '</div></div>';
      }
    }

    function renderSearchResults() {
      if (!searchInputEl || !searchInputEl.value.trim()) {
        renderDiscoverHome();
        return;
      }
      const resultsContainer = document.getElementById('searchResults');
      let filtered = lastSearchResults;
      if (activeSearchFilter !== 'all') {
        filtered = lastSearchResults.filter(it => it.type === activeSearchFilter);
      }

      document.getElementById('searchResultCount').textContent = filtered.length + t(' sonuç bulundu', ' results');

      if (filtered.length === 0) {
        resultsContainer.innerHTML = '<div class="m3-empty-state" style="grid-column: 1/-1;">' +
          '<svg class="m3-empty-icon" viewBox="0 0 24 24"><path d="M15.5 14h-.79l-.28-.27A6.471 6.471 0 0 0 16 9.5 6.5 6.5 0 1 0 9.5 16c1.61 0 3.09-.59 4.23-1.57l.27.28v.79l5 4.99L20.49 19l-4.99-5zm-6 0C7.01 14 5 11.99 5 9.5S7.01 5 9.5 5 14 7.01 14 9.5 11.99 14 9.5 14z"/></svg>' +
          '<h3 style="font-size:16px; color:var(--md-sys-color-on-surface);">' + t('Sonuç bulunamadı', 'No results found') + '</h3>' +
          '<p style="font-size:12.5px;">' + t('Arama terimini değiştirerek veya filtreyi "Tümü" yaparak tekrar deneyebilirsiniz.', 'Try a different query or switch the filter to All.') + '</p>' +
        '</div>';
        return;
      }

      resultsContainer.innerHTML = filtered.map(renderMediaCardItem).join('');
    }

    async function addToLibrary(it) {
      if (isMultiUser && !currentUser) {
        openAuthModal('login', true);
        return;
      }
      try {
        const payload = {
          tmdb_id: it.id,
          title: it.title,
          original_title: it.original_title,
          year: it.year,
          type: it.type,
          poster_url: it.poster_url,
          backdrop_url: it.backdrop_url,
          overview: it.overview,
          selected_provider: 'auto'
        };
        const res = await fetch('/api/library/add', {
          method: 'POST',
          headers: authHeaders(),
          body: JSON.stringify(payload)
        });
        if (res.status === 401) {
          openAuthModal('login', true);
          return;
        }
        if (res.ok) {
          showToast(it.title + t(' kütüphanenize eklendi!', ' added to library!'), 'check');
          await loadLibrary();
          renderSearchResults();
        }
      } catch (e) {
        showToast(t('Ekleme başarısız!', 'Failed to add item!'), 'error');
      }
    }

    async function removeFromLibrary(id, title) {
      if (isMultiUser && !currentUser) {
        openAuthModal('login', true);
        return;
      }
      try {
        const res = await fetch('/api/library/remove', {
          method: 'POST',
          headers: authHeaders(),
          body: JSON.stringify({ id: id })
        });
        if (res.status === 401) {
          openAuthModal('login', true);
          return;
        }
        if (res.ok) {
          showToast(title + t(' kütüphaneden çıkarıldı.', ' removed from library.'), 'check');
          await loadLibrary();
          if (currentTab === 'search') renderSearchResults();
        }
      } catch (e) {
        showToast(t('Silme başarısız!', 'Failed to remove item!'), 'error');
      }
    }

    async function changeProvider(id, prov) {
      if (isMultiUser && !currentUser) {
        openAuthModal('login', true);
        return;
      }
      try {
        const res = await fetch('/api/library/provider', {
          method: 'POST',
          headers: authHeaders(),
          body: JSON.stringify({ id: id, provider: prov })
        });
        if (res.status === 401) {
          openAuthModal('login', true);
          return;
        }
        showToast(t('Varsayılan oynatma kaynağı güncellendi: ', 'Default source updated: ') + prov, 'bolt');
      } catch (e) {
        console.error(e);
      }
    }

    var activeProviderCat = 'all';
    var streamingWatchProviders = [];
    var selectedStreamingProvider = null;
    var streamingProviderRequest = 0;
    var streamingProviderMovies = [];
    var streamingMovieCursor = '';
    var streamingProviderLoading = false;
    var streamingMoviesLoadingMore = false;
    var streamingMoviesHasMore = false;
    var streamingWatchProvidersLoaded = false;
    var streamingWatchProvidersLoading = false;
    var streamingWatchProvidersError = false;

    function setStreamingSubpage(page) {
      document.getElementById('discoverHomeView').hidden = page !== 'home';
      document.getElementById('streamingServicesPage').hidden = page !== 'services';
      document.getElementById('streamingMoviesPage').hidden = page !== 'movies';
      if (currentTab === 'search') updateContextSearchDock();
    }

    function openStreamingServicesPage() {
      setStreamingSubpage('services');
      if (streamingWatchProvidersLoaded) renderStreamingServiceList();
      else loadStreamingWatchProviders();
    }

    function backToDiscoverHome() {
      streamingProviderRequest++;
      streamingProviderLoading = false;
      selectedStreamingProvider = null;
      setStreamingSubpage('home');
    }

    function backToStreamingServices() {
      streamingProviderRequest++;
      streamingProviderLoading = false;
      selectedStreamingProvider = null;
      setStreamingSubpage('services');
      renderStreamingServiceList();
    }

    function renderStreamingServiceList() {
      var wrap = document.getElementById('streamingServiceList');
      if (!wrap) return;
      var query = ((document.getElementById('streamingProviderSearch') || {}).value || '').trim().toLowerCase();
      var list = streamingWatchProviders.filter(function(provider) {
        return !query || String(provider.name || '').toLowerCase().indexOf(query) >= 0;
      });
      if (!streamingWatchProvidersLoaded && streamingWatchProvidersLoading) {
        wrap.innerHTML = renderMediaSkeletons(8);
        return;
      }
      if (!list.length) {
        var emptyMessage = streamingWatchProvidersError
          ? t('Servis kataloğu yüklenemedi. Movie of the Night API anahtarını Görünüm menüsünden ekleyin.', 'Could not load services. Add your Movie of the Night API key in the Appearance menu.')
          : t('Eşleşen servis bulunamadı.', 'No matching services.');
        wrap.innerHTML = '<div class="m3-empty-state" style="grid-column:1/-1;">' + emptyMessage + '</div>';
        return;
      }
      wrap.innerHTML = list.map(function(provider) {
        var logo = provider.logo_url || '';
        return '<button type="button" class="m3-provider-card atlas-streaming-service-card m3-ripple-container" onclick="selectStreamingProvider(\'' + escapeHtml(provider.id) + '\')">' +
          '<div class="m3-provider-logo-box">' + (logo ? '<img class="m3-provider-logo-img" src="' + escapeHtml(logo) + '" alt="" loading="lazy">' : atlasIcon('play', 18)) + '</div>' +
          '<div class="m3-provider-info"><div class="m3-provider-name">' + escapeHtml(provider.name || '') + '</div><div class="m3-provider-meta">' + t('Abonelik filmleri', 'Subscription movies') + '</div></div>' +
          '<span aria-hidden="true" style="font-size:22px;color:var(--md-sys-color-on-surface-variant);">›</span>' +
        '</button>';
      }).join('');
    }

    async function loadStreamingWatchProviders() {
      if (streamingWatchProvidersLoaded || streamingWatchProvidersLoading) return;
      streamingWatchProvidersLoading = true;
      renderStreamingServiceList();
      try {
        var response = await fetch('/api/movieofthenight/services?country=tr', { headers: authHeaders() });
        if (!response.ok) throw new Error('status ' + response.status);
        var data = await response.json();
        streamingWatchProviders = Array.isArray(data.items) ? data.items : [];
        streamingWatchProvidersLoaded = true;
        streamingWatchProvidersError = false;
        renderStreamingServiceList();
      } catch (e) {
        streamingWatchProvidersError = true;
        console.error('Movie of the Night services failed:', e);
      } finally {
        streamingWatchProvidersLoading = false;
        if (!streamingWatchProvidersLoaded) renderStreamingServiceList();
      }
    }

    function selectStreamingProvider(providerID) {
      selectedStreamingProvider = streamingWatchProviders.find(function(provider) { return String(provider.id) === String(providerID); }) || null;
      if (!selectedStreamingProvider) return;
      var nameEl = document.getElementById('streamingSelectedName');
      var subtitleEl = document.getElementById('streamingSelectedSubtitle');
      var logoEl = document.getElementById('streamingSelectedLogo');
      var logo = selectedStreamingProvider.logo_url || '';
      if (nameEl) nameEl.textContent = selectedStreamingProvider.name || '';
      if (subtitleEl) subtitleEl.textContent = selectedStreamingProvider.id === 'tabii'
        ? t('Tabii abonelik ve ücretsiz kataloğu • Türkçe içerikler', 'Tabii subscription and free catalog • Turkish-language titles')
        : t('Yalnızca ücretli abonelikte bulunan filmler', 'Movies included with the paid subscription only');
      if (logoEl) {
        logoEl.src = logo;
        logoEl.style.display = logo ? 'block' : 'none';
      }
      streamingProviderRequest++;
      streamingProviderMovies = [];
      var streamingMovieSearchInput = document.getElementById('streamingMoviesSearch');
      if (streamingMovieSearchInput) streamingMovieSearchInput.value = '';
      streamingMovieCursor = '';
      streamingProviderLoading = true;
      streamingMoviesLoadingMore = false;
      streamingMoviesHasMore = false;
      setStreamingSubpage('movies');
      renderStreamingProviderMovies();
      renderStreamingProviderResults();
    }

    function renderStreamingProviderMovies() {
      var results = document.getElementById('streamingMovieResults');
      var moreWrap = document.getElementById('streamingMoviesMoreWrap');
      var moreButton = document.getElementById('streamingMoviesMore');
      if (!results) return;
      var movieQuery = ((document.getElementById('streamingMoviesSearch') || {}).value || '').trim().toLocaleLowerCase();
      var visibleMovies = streamingProviderMovies.filter(function(item) {
        return !movieQuery || [item.title, item.original_title].some(function(value) {
          return String(value || '').toLocaleLowerCase().indexOf(movieQuery) >= 0;
        });
      });
      if (streamingProviderLoading && !streamingMoviesLoadingMore) {
        results.innerHTML = renderMediaSkeletons(8);
      } else if (!visibleMovies.length) {
        var emptyText = streamingProviderMovies.length && movieQuery
          ? t('Aramanızla eşleşen içerik bulunamadı.', 'No matching titles found.')
          : (streamingMoviesHasMore
            ? t('Bu sayfada gösterilecek içerik yok; devam etmek için daha fazla yükleyin.', 'No eligible titles on this page; load more to continue.')
            : (selectedStreamingProvider && selectedStreamingProvider.id === 'tabii'
              ? t('Tabii kataloğunda içerik bulunamadı.', 'No titles found in the Tabii catalog.')
              : t('Bu servisin abonelik kataloğunda film bulunamadı.', 'No movies found in this service subscription catalog.')));
        results.innerHTML = '<div class="m3-empty-state" style="grid-column:1/-1;">' + emptyText + '</div>';
      } else {
        results.innerHTML = visibleMovies.map(function(item) {
          return item.id > 0 ? renderMediaCardItem(item) : renderMovieOfTheNightCard(item);
        }).join('');
      }
      if (moreWrap) moreWrap.style.display = streamingMoviesHasMore ? 'flex' : 'none';
      if (moreButton) {
        moreButton.disabled = streamingMoviesLoadingMore;
        var moreLabel = selectedStreamingProvider && selectedStreamingProvider.id === 'tabii'
          ? t('Daha fazla içerik yükle', 'Load more titles')
          : t('Daha fazla film yükle', 'Load more movies');
        moreButton.innerHTML = streamingMoviesLoadingMore ? t('Yükleniyor…', 'Loading…') : '<span>' + moreLabel + '</span>';
      }
    }

    function renderMovieOfTheNightCard(item) {
      var poster = item.poster_url || POSTER_FALLBACK;
      var title = item.title || t('Başlıksız', 'Untitled');
      var typeLabel = item.type === 'series' ? t('Dizi', 'Series') : 'Movie of the Night';
      return '<div class="m3-media-card"><div class="m3-poster-box"><img class="m3-poster-img" src="' + escapeHtml(poster) + '" loading="lazy" alt="' + escapeHtml(title) + '" onerror="this.onerror=null;this.src=POSTER_FALLBACK;"><div class="m3-poster-scrim"></div><span class="m3-badge-type m3-badge-movie">' + escapeHtml(typeLabel) + '</span></div><div class="m3-card-body"><div><div class="m3-card-title" title="' + escapeHtml(title) + '">' + escapeHtml(title) + '</div><div class="m3-card-meta"><span>' + escapeHtml(item.year || 'N/A') + '</span></div></div></div></div>';
    }

    async function renderStreamingProviderResults() {
      var requestID = ++streamingProviderRequest;
      if (!selectedStreamingProvider) return;
      streamingProviderLoading = true;
      renderStreamingProviderMovies();
      try {
        var catalogURL = '/api/movieofthenight/movies?country=tr&catalog=' + encodeURIComponent(selectedStreamingProvider.id);
        var response = await fetch(catalogURL, { headers: authHeaders() });
        if (!response.ok) throw new Error('status ' + response.status);
        var data = await response.json();
        if (requestID !== streamingProviderRequest) return;
        streamingProviderMovies = Array.isArray(data.items) ? data.items : [];
        streamingMoviesHasMore = !!data.hasMore && !!data.nextCursor;
        streamingMovieCursor = data.nextCursor || '';
        streamingProviderLoading = false;
        renderStreamingProviderMovies();
      } catch (e) {
        if (requestID !== streamingProviderRequest) return;
        streamingProviderLoading = false;
        var results = document.getElementById('streamingMovieResults');
        if (results) results.innerHTML = '<div class="m3-empty-state" style="grid-column:1/-1;">' + t('Filmler yüklenemedi. API anahtarını ve bağlantıyı kontrol edin.', 'Could not load movies. Check the API key and connection.') + '</div>';
      }
    }

    async function loadMoreStreamingProviderMovies() {
      if (!selectedStreamingProvider || !streamingMovieCursor || streamingMoviesLoadingMore || streamingProviderLoading) return;
      var requestID = streamingProviderRequest;
      var providerID = selectedStreamingProvider.id;
      var cursor = streamingMovieCursor;
      streamingMoviesLoadingMore = true;
      renderStreamingProviderMovies();
      try {
        var url = '/api/movieofthenight/movies?country=tr&catalog=' + encodeURIComponent(providerID) + '&cursor=' + encodeURIComponent(cursor);
        var response = await fetch(url, { headers: authHeaders() });
        if (!response.ok) throw new Error('status ' + response.status);
        var data = await response.json();
        if (requestID !== streamingProviderRequest || !selectedStreamingProvider || selectedStreamingProvider.id !== providerID) return;
        var nextItems = Array.isArray(data.items) ? data.items : [];
        streamingProviderMovies = streamingProviderMovies.concat(nextItems);
        streamingMovieCursor = data.nextCursor || '';
        streamingMoviesHasMore = !!data.hasMore && !!streamingMovieCursor;
      } catch (e) {
        if (requestID === streamingProviderRequest) showToast(t('Daha fazla film yüklenemedi.', 'Could not load more movies.'), 'error');
      } finally {
        if (requestID === streamingProviderRequest) {
          streamingMoviesLoadingMore = false;
          renderStreamingProviderMovies();
        }
      }
    }

    function renderProviderCatChips() {
      var wrap = document.getElementById('providerCatChips');
      if (!wrap) return;
      var counts = {};
      var order = [];
      providerList.forEach(function(p) {
        var c = p.category || 'Diğer';
        if (!counts[c]) { counts[c] = 0; order.push(c); }
        counts[c]++;
      });
      var labelMap = { 'Film': t('Film', 'Movies'), 'Dizi': t('Dizi', 'Series'), 'Anime': 'Anime', 'Diğer': t('Diğer', 'Other'), 'Genel': t('Genel', 'General') };
      var html = '<button class="m3-filter-chip ' + (activeProviderCat === 'all' ? 'active' : '') + '" onclick="setProviderCat(\'all\')"><span>' + t('Tümü', 'All') + ' (' + providerList.length + ')</span></button>';
      order.forEach(function(c) {
        html += '<button class="m3-filter-chip ' + (activeProviderCat === c ? 'active' : '') + '" onclick="setProviderCat(\'' + escapeHtml(c) + '\')"><span>' + escapeHtml(labelMap[c] || c) + ' (' + counts[c] + ')</span></button>';
      });
      wrap.innerHTML = html;
    }

    function setProviderCat(cat) {
      activeProviderCat = cat;
      renderProviderCatChips();
      renderProvidersGrid();
    }

    function renderProvidersGrid() {
      var grid = document.getElementById('providersGrid');
      if (!grid) return;
      var heading = document.getElementById('providersHeading');
      if (heading) {
        heading.textContent = isEn()
          ? ('Registered Provider Engines (' + providerList.length + ')')
          : ('Kayıtlı ' + providerList.length + ' Sağlayıcı Motoru');
      }
      var q = ((document.getElementById('providerSearchInput') && document.getElementById('providerSearchInput').value) || '').trim().toLowerCase();
      var list = providerList.filter(function(p) {
        if (activeProviderCat !== 'all' && (p.category || 'Diğer') !== activeProviderCat) return false;
        if (q) {
          var hay = ((p.title || '') + ' ' + (p.name || '') + ' ' + (p.domain || '') + ' ' + (p.id || '')).toLowerCase();
          if (hay.indexOf(q) < 0) return false;
        }
        return true;
      });
      if (!list.length) {
        grid.innerHTML = '<div class="m3-empty-state" style="grid-column:1/-1;">' + t('Eşleşen sağlayıcı bulunamadı.', 'No matching providers.') + '</div>';
        return;
      }
      grid.innerHTML = list.map(function(p) {
        var title = p.title || p.name;
        var icoKey = resolveProviderIconKey(p.icon);
        var fallbackSvg = '<div class="atlas-prov-ico-fallback">' + atlasIcon(icoKey, 20) + '</div>';
        var domain = p.domain || '';
        var hasFavicon = domain && !domain.includes('github.com');
        var faviconUrl = hasFavicon ? 'https://www.google.com/s2/favicons?domain=' + encodeURIComponent(domain) + '&sz=64' : '';

        var logoHtml = hasFavicon
          ? '<div class="m3-provider-logo-box">' +
              '<img class="m3-provider-logo-img" src="' + faviconUrl + '" alt="' + escapeHtml(title) + '" ' +
                'onload="this.style.display=\'block\'; if(this.nextElementSibling) this.nextElementSibling.style.display=\'none\';" ' +
                'onerror="this.style.display=\'none\'; if(this.nextElementSibling) this.nextElementSibling.style.display=\'flex\';">' +
              '<div class="atlas-prov-ico-fallback" style="display:none;">' + atlasIcon(icoKey, 20) + '</div>' +
            '</div>'
          : '<div class="m3-provider-logo-box">' + fallbackSvg + '</div>';

        var domainText = domain ? domain : p.id;

        return '<div class="m3-provider-card">' +
          logoHtml +
          '<div class="m3-provider-info">' +
            '<div class="m3-provider-name" title="' + escapeHtml(title) + '">' + escapeHtml(title) + '</div>' +
            '<div class="m3-provider-meta">' +
              '<span class="m3-provider-cat-tag">' + escapeHtml(p.category || '') + '</span>' +
              '<span>•</span>' +
              '<span title="' + escapeHtml(domainText) + '">' + escapeHtml(domainText) + '</span>' +
            '</div>' +
          '</div>' +
          '<span class="m3-status-chip" style="font-size:10px; padding:2px 8px;">' + t('AKTİF', 'ACTIVE') + '</span>' +
        '</div>';
      }).join('');
    }

    async function loadProviders() {
      const grid = document.getElementById('providersGrid');
      if (!providerList.length) {
        grid.innerHTML = renderLiveSkeletons(9);
      }
      try {
        const res = await fetch('/api/providers');
        providerList = await res.json() || [];
        var ovP = document.getElementById('ovProvCount');
        if (ovP) ovP.textContent = String(providerList.length);
        renderProviderCatChips();
        renderProvidersGrid();
      } catch (e) {
        grid.innerHTML = '<div style="color:var(--md-sys-color-error); padding:24px; text-align:center;">' + t('Sağlayıcılar yüklenemedi.', 'Failed to load providers.') + '</div>';
      }
    }

    let liveChannels = [];
    let liveGroups = [];
    let activeLiveGroup = 'all';
    let showHiddenLive = false;
    let livePrefsMeta = { hidden_count: 0, favorite_count: 0, renamed_count: 0 };
    let editingChannelId = '';
    let liveHlsInstance = null;
    let extraSourcesState = { config: null, stats: null, presets: [], epg_regions: [], epg_status: null, scheduler: null, prefs: null };
    let extraSourcesBusy = false;
    let liveHealthSummary = null;
    let liveChannelHealth = {};
    let liveHealthPollTimer = null;

    // Country presets are not listed as rows here: there are ~200 of them and the
    // app has a picker of its own. They stay in enabled_builtins, so this only
    // supplies a readable name for anything that renders one.
    function presetMeta(p) {
      const id = p.id || '';
      if (id.indexOf('iptv_') === 0 && id.length === 7) {
        const code = id.slice(5);
        return {
          title: 'Uluslararası · ' + code.toUpperCase(),
          sub: 'iptv-org streams/' + code + '.m3u'
        };
      }
      return PRESET_META[id] || { title: p.name || id, sub: p.url || '' };
    }

    const PRESET_META = {
      iptv_org_tr: { title: 'iptv-org · Turkey', sub: 'streams/tr.m3u — açık Türkçe FTA yayınları ve yedekler' },
      freetv_tr: { title: 'Free-TV · Turkey', sub: 'playlist_turkey.m3u8 — resmi TRT yayınları' },
      freetv_az: { title: 'Free-TV · Azerbaijan', sub: 'playlist_azerbaijan.m3u8 — CBC Sport, AZTV, İctimai TV' },
      iptv_org_az: { title: 'iptv-org · Azerbaijan', sub: 'streams/az.m3u — ek Azerbaycan FTA yayınları' },
      bgtv_seirsanduk: { title: 'BG Live TV · Seirsanduk', sub: 'Seir Sanduk (.us) — ~65 BG channels, signed HLS links renewed on demand' }
    };

    var liveEpgMap = {};
    var liveOnlyWorking = false;
    var liveDisplayLimit = 120;
    var activeLiveFiltered = [];
    var currentLivePlayerChannelId = '';

    function formatEpgClock(unixSec) {
      if (!unixSec) return '';
      var d = new Date(unixSec * 1000);
      var hh = String(d.getHours()).padStart(2, '0');
      var mm = String(d.getMinutes()).padStart(2, '0');
      return hh + ':' + mm;
    }

    function computeEpgPct(prog) {
      if (!prog || !prog.start_unix || !prog.stop_unix || prog.stop_unix <= prog.start_unix) return 0;
      var now = Math.floor(Date.now() / 1000);
      var pct = ((now - prog.start_unix) / (prog.stop_unix - prog.start_unix)) * 100;
      return Math.max(2, Math.min(100, Math.round(pct)));
    }

    async function loadLiveEpg() {
      try {
        var res = await fetch('/api/live/epg', { headers: authHeaders() });
        if (!res.ok) return;
        var data = await res.json();
        var items = (data && data.items) ? data.items : [];
        var map = {};
        for (var i = 0; i < items.length; i++) {
          var it = items[i];
          if (it && it.channel_id) map[it.channel_id] = it;
        }
        liveEpgMap = map;
        if (liveChannels.length > 0 && currentTab === 'live') renderLiveChannels();
        if (currentLivePlayerChannelId) updateLivePlayerEpgStrip(currentLivePlayerChannelId);
      } catch (e) {}
    }

    function onLiveSearchInput() {
      var inp = document.getElementById('liveSearchInput');
      var clr = document.getElementById('liveSearchClearBtn');
      if (clr) clr.style.display = (inp && inp.value.trim()) ? 'flex' : 'none';
      liveDisplayLimit = 120;
      renderLiveChannels();
    }

    function clearLiveSearch() {
      var inp = document.getElementById('liveSearchInput');
      var clr = document.getElementById('liveSearchClearBtn');
      if (inp) { inp.value = ''; inp.focus(); }
      if (clr) clr.style.display = 'none';
      liveDisplayLimit = 120;
      renderLiveChannels();
    }

    function toggleLiveOnlyWorking() {
      liveOnlyWorking = !liveOnlyWorking;
      liveDisplayLimit = 120;
      renderLiveGroupChips();
      renderLiveChannels();
    }

    function loadMoreLiveChannels() {
      liveDisplayLimit += 120;
      renderLiveChannels();
    }

    async function loadLiveChannels(forceReload = false) {
      const grid = document.getElementById('liveChannelsGrid');
      if (!forceReload && liveChannels.length > 0) {
        renderLiveChannels();
        return;
      }
      liveDisplayLimit = 120;
      grid.innerHTML = renderLiveSkeletons(9);
      try {
        const res = await fetch('/api/live/channels' + (showHiddenLive ? '?include_hidden=1' : ''), { headers: authHeaders() });
        const data = await res.json();
        liveChannels = (data && data.channels) ? data.channels : [];
        liveGroups = (data && data.groups) ? data.groups : [];
        livePrefsMeta = {
          hidden_count: (data && data.hidden_count) || 0,
          favorite_count: (data && data.favorite_count) || 0,
          renamed_count: (data && data.renamed_count) || 0
        };
        var ovLive = document.getElementById('ovLiveCount');
        if (ovLive) ovLive.textContent = String(liveChannels.length);
        if (activeLiveGroup !== 'all' && activeLiveGroup !== '__fav__' && !liveGroups.some(g => g.name === activeLiveGroup)) {
          activeLiveGroup = 'all';
        }
        renderLiveGroupChips();
        renderLiveChannels();
        refreshLiveSummaryData();
        loadLiveEpg();
      } catch (e) {
        grid.innerHTML = '<div style="grid-column:1/-1; color:var(--md-sys-color-error); padding:24px; text-align:center;">' + t('Canlı TV listesi yüklenemedi.', 'Failed to load live channels.') + '</div>';
      }
    }

    async function refreshLiveSummaryData() {
      try {
        const [esRes, hRes] = await Promise.all([
          fetch('/api/live/extra-sources', { headers: authHeaders() }),
          fetch('/api/live/health', { headers: authHeaders() })
        ]);
        if (esRes.ok) {
          const esData = await esRes.json();
          extraSourcesState = {
            config: esData.config || null,
            stats: esData.stats || null,
            presets: esData.presets || [],
            epg_regions: esData.epg_regions || [],
            epg_status: esData.epg_status || null,
            scheduler: esData.scheduler || null,
            prefs: esData.prefs || null
          };
        }
        if (hRes.ok) {
          const hData = await hRes.json();
          liveHealthSummary = hData.summary || null;
          liveChannelHealth = hData.channel_health || {};
          if (liveHealthSummary && liveHealthSummary.running) {
            scheduleLiveHealthPoll();
          }
        }
        renderLiveSummaryBar();
        if (liveChannels.length > 0) renderLiveChannels();
      } catch (e) {}
    }

    function renderLiveSummaryBar() {
      const bar = document.getElementById('liveSummaryBar');
      const btn = document.getElementById('liveHealthCheckBtn');
      if (!bar) return;
      const parts = [];
      const st = extraSourcesState.stats;
      if (st && (st.extra_backups > 0 || st.extra_channels > 0 || st.active_sources > 0)) {
        parts.push('<span class="atlas-tag accent" style="cursor:pointer;" onclick="openExtraSourcesModal()">+' + (st.extra_backups || 0) + ' yedek • +' + (st.extra_channels || 0) + ' kanal</span>');
      }
      const hs = liveHealthSummary;
      if (hs && hs.running) {
        const prog = hs.total > 0 ? (hs.checked + '/' + hs.total) : t('hazırlanıyor...', 'preparing...');
        parts.push('<span class="atlas-tag accent" style="display:inline-flex;align-items:center;gap:6px;">' + atlasSpinner(false) + '<span>' + t('Akışlar kontrol ediliyor: ', 'Checking streams: ') + prog + '</span></span>');
        if (btn) {
          btn.disabled = true;
          btn.innerHTML = atlasSpinner(false) + '<span>' + t('Taranıyor', 'Scanning') + ' (' + prog + ')</span>';
        }
      } else {
        if (btn) {
          btn.disabled = false;
          btn.innerHTML = atlasIcon('health', 16) + '<span data-tr="Sağlık Kontrolü" data-en="Health Check">' + t('Sağlık Kontrolü', 'Health Check') + '</span>';
        }
        if (hs && (hs.ok_count > 0 || hs.geo_count > 0 || hs.dead_count > 0)) {
          parts.push('<span class="atlas-tag ok" style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('check', 12) + '<span>' + hs.ok_count + t(' aktif', ' online') + '</span></span>');
          if (hs.geo_count > 0) parts.push('<span class="atlas-tag geo" style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('globe', 12) + '<span>' + hs.geo_count + t(' bölge kısıtlı', ' geo-blocked') + '</span></span>');
          if (hs.dead_count > 0) parts.push('<span class="atlas-tag dead" style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('close', 12) + '<span>' + hs.dead_count + t(' çevrimdışı', ' offline') + '</span></span>');
        }
      }
      if (parts.length > 0) {
        bar.style.display = 'flex';
        bar.innerHTML = parts.join('');
      } else {
        bar.style.display = 'none';
      }
    }

    function scheduleLiveHealthPoll() {
      if (liveHealthPollTimer) return;
      liveHealthPollTimer = setInterval(async () => {
        try {
          const res = await fetch('/api/live/health', { headers: authHeaders() });
          if (!res.ok) return;
          const data = await res.json();
          liveHealthSummary = data.summary || null;
          liveChannelHealth = data.channel_health || {};
          renderLiveSummaryBar();
          if (liveChannels.length > 0) renderLiveChannels();
          if (!liveHealthSummary || !liveHealthSummary.running) {
            clearInterval(liveHealthPollTimer);
            liveHealthPollTimer = null;
            if (liveHealthSummary) {
              showToast('Sağlık kontrolü tamamlandı: ' + liveHealthSummary.ok_count + ' aktif, ' + liveHealthSummary.dead_count + ' çevrimdışı');
            }
          }
        } catch (e) {}
      }, 2500);
    }

    async function triggerLiveHealthCheck() {
      try {
        const res = await fetch('/api/live/health/check?force=1', { method: 'POST', headers: authHeaders() });
        const data = await res.json();
        liveHealthSummary = data.summary || null;
        renderLiveSummaryBar();
        scheduleLiveHealthPoll();
        showToast(t('Arka plan akış sağlık kontrolü başlatıldı', 'Background stream health check started'), 'health');
      } catch (e) {
        showToast(t('Sağlık kontrolü başlatılamadı', 'Could not start health check'), 'warn');
      }
    }

    async function openExtraSourcesModal() {
      document.getElementById('extraSourcesModal').classList.add('open');
      try {
        const res = await fetch('/api/live/extra-sources', { headers: authHeaders() });
        if (res.ok) {
          const data = await res.json();
          extraSourcesState = {
            config: data.config || { include_new_channels: true, enabled_builtins: [], custom_sources: [], enabled_epg_regions: [], custom_epg_urls: [], auto_refresh_hours: 12, auto_health_check: false },
            stats: data.stats || null,
            presets: data.presets || [],
            epg_regions: data.epg_regions || [],
            epg_status: data.epg_status || null,
            scheduler: data.scheduler || null,
            prefs: data.prefs || null
          };
          renderExtraSourcesModal();
          renderLiveSummaryBar();
        }
      } catch (e) {
        showToast('Akış listeleri yüklenemedi', 'warn');
      }
    }

    function closeExtraSourcesModal() {
      document.getElementById('extraSourcesModal').classList.remove('open');
    }

    function formatSourceResultBadge(r) {
      if (!r) return '';
      if (r.error) {
        return '<div style="margin-top:4px;"><span class="atlas-tag dead">Hata: ' + escapeHtml(r.error) + '</span></div>';
      }
      if (r.updated_at > 0) {
        let out = '<div style="margin-top:4px; display:flex; gap:6px; flex-wrap:wrap;">' +
          '<span class="atlas-tag ' + ((r.backups_added > 0 || r.channels_added > 0) ? 'ok' : '') + '">+' + (r.backups_added || 0) + ' yedek • +' + (r.channels_added || 0) + ' kanal</span>';
        if (r.from_cache) out += '<span class="atlas-tag geo">Önbellek</span>';
        out += '</div>';
        return out;
      }
      return '';
    }

    function renderExtraSourcesModal() {
      const cfg = extraSourcesState.config || { include_new_channels: true, enabled_builtins: [], custom_sources: [] };
      const st = extraSourcesState.stats;
      const presets = extraSourcesState.presets || [];
      const resultsById = {};
      if (st && Array.isArray(st.sources)) {
        st.sources.forEach(s => { resultsById[s.id] = s; });
      }

      document.getElementById('esKpiBase').textContent = (st && st.total_channels > 0) ? String(st.base_channels) : '—';
      document.getElementById('esKpiMirrors').textContent = (st && st.total_channels > 0) ? ('+' + st.extra_backups) : '—';
      document.getElementById('esKpiExtra').textContent = (st && st.total_channels > 0) ? ('+' + st.extra_channels) : '—';
      const incEl = document.getElementById('esIncludeNewToggle');
      if (incEl) {
        incEl.checked = !!cfg.include_new_channels;
        incEl.disabled = extraSourcesBusy;
      }
      const reloadBtn = document.getElementById('esReloadBtn');
      if (reloadBtn) {
        reloadBtn.disabled = extraSourcesBusy;
        reloadBtn.innerHTML = extraSourcesBusy
          ? (atlasSpinner(false) + '<span>' + t('Yenileniyor...', 'Reloading...') + '</span>')
          : (atlasIcon('refresh', 15) + '<span>' + t('Listeleri Yenile', 'Reload Playlists') + '</span>');
      }

      const enabledSet = new Set(cfg.enabled_builtins || []);
      const bEl = document.getElementById('esBuiltinsList');
      const visiblePresets = presets.filter(p => !(String(p.id || '').indexOf('iptv_') === 0 && String(p.id || '').length === 7));
      bEl.innerHTML = visiblePresets.map(p => {
        const meta = presetMeta(p);
        const on = enabledSet.has(p.id);
        const badge = on ? formatSourceResultBadge(resultsById[p.id]) : '';
        return '<div class="atlas-src-row">' +
          '<div class="atlas-src-meta">' +
            '<div class="atlas-src-name">' + escapeHtml(meta.title) + '</div>' +
            '<div class="atlas-src-sub" title="' + escapeHtml(meta.sub) + '">' + escapeHtml(meta.sub) + '</div>' +
            badge +
          '</div>' +
          '<label class="atlas-switch">' +
            '<input type="checkbox" ' + (on ? 'checked ' : '') + (extraSourcesBusy ? 'disabled ' : '') + 'data-pid="' + escapeHtml(p.id) + '" onchange="toggleBuiltinExtra(this.dataset.pid, this.checked)">' +
            '<span class="atlas-slider"></span>' +
          '</label>' +
        '</div>';
      }).join('');

      const custom = cfg.custom_sources || [];
      const cEl = document.getElementById('esCustomList');
      if (custom.length === 0) {
        cEl.innerHTML = '<div style="font-size:12px; color:var(--md-sys-color-on-surface-variant); padding:8px 2px;">Henüz özel liste eklenmedi.</div>';
      } else {
        cEl.innerHTML = custom.map(s => {
          const sub = s.kind === 'file' ? ('Yerel dosya • ' + (s.file_name || '')) : (s.url || '');
          const badge = s.enabled ? formatSourceResultBadge(resultsById[s.id]) : '';
          return '<div class="atlas-src-row">' +
            '<div class="atlas-src-meta">' +
              '<div class="atlas-src-name" style="display:flex;align-items:center;gap:6px;">' + (s.kind === 'file' ? atlasIcon('file', 14) : atlasIcon('link', 14)) + '<span>' + escapeHtml(s.name || s.id) + '</span></div>' +
              '<div class="atlas-src-sub" style="font-family:monospace;" title="' + escapeHtml(sub) + '">' + escapeHtml(sub) + '</div>' +
              badge +
            '</div>' +
            '<div style="display:flex; align-items:center; gap:8px;">' +
              '<label class="atlas-switch">' +
                '<input type="checkbox" ' + (s.enabled ? 'checked ' : '') + (extraSourcesBusy ? 'disabled ' : '') + 'data-cid="' + escapeHtml(s.id) + '" onchange="toggleCustomExtra(this.dataset.cid, this.checked)">' +
                '<span class="atlas-slider"></span>' +
              '</label>' +
              '<button class="m3-card-btn danger" style="padding:6px 8px; min-width:auto;" ' + (extraSourcesBusy ? 'disabled ' : '') + 'data-cid="' + escapeHtml(s.id) + '" data-cname="' + escapeHtml(s.name || s.id) + '" onclick="deleteCustomExtra(this.dataset.cid, this.dataset.cname)" title="' + t('Listeyi kaldır', 'Remove list') + '">' + atlasIcon('trash', 15) + '</button>' +
            '</div>' +
          '</div>';
        }).join('');
      }

      // Auto-refresh schedule controls
      const curHours = Number(cfg.auto_refresh_hours || 0);
      document.querySelectorAll('#esSchedChips button').forEach(btn => {
        btn.classList.toggle('active', Number(btn.dataset.hours) === curHours);
        btn.disabled = extraSourcesBusy;
      });
      const ahEl = document.getElementById('esAutoHealthToggle');
      if (ahEl) {
        ahEl.checked = !!cfg.auto_health_check;
        ahEl.disabled = extraSourcesBusy || curHours === 0;
      }
      const schedInfo = document.getElementById('esSchedInfo');
      const sc = extraSourcesState.scheduler;
      if (schedInfo) {
        if (curHours === 0) {
          schedInfo.textContent = 'Otomatik yenileme kapalı.';
        } else if (sc && sc.next_run_at > 0) {
          schedInfo.textContent = 'Sonraki yenileme: ' + new Date(sc.next_run_at * 1000).toLocaleString();
        } else {
          schedInfo.textContent = 'Her ' + curHours + ' saatte bir listeler ve EPG otomatik güncellenir.';
        }
      }

      // Regional EPG (TR + AZ/BG/CY + custom XMLTV URLs)
      const epgSt = extraSourcesState.epg_status;
      const epgTag = document.getElementById('esEpgStatusTag');
      if (epgTag) {
        if (epgSt && epgSt.channels_matched > 0) {
          epgTag.innerHTML = '<span style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('check', 12) + epgSt.channels_matched + t(' kanal • ', ' channels • ') + (epgSt.total_programmes || 0) + t(' program', ' programmes') + '</span>';
        } else {
          epgTag.textContent = t('EPG henüz yüklenmedi', 'EPG not loaded yet');
        }
      }
      const manualRegions = new Set(cfg.enabled_epg_regions || []);
      const autoRegions = new Set();
      if (enabledSet.has('freetv_az') || enabledSet.has('iptv_org_az')) autoRegions.add('az');
      if (enabledSet.has('bgtv_seirsanduk')) autoRegions.add('bg');
      const regRow = document.getElementById('esEpgRegionsRow');
      if (regRow) {
        let rHtml = '<span class="atlas-tag ok">TR (Her zaman açık)</span>';
        const regionDefs = [
          { code: 'az', label: 'AZ · Azerbaycan' },
          { code: 'bg', label: 'BG · Bulgaristan' },
          { code: 'cy', label: 'CY · Kıbrıs' }
        ];
        regionDefs.forEach(rd => {
          const isAuto = autoRegions.has(rd.code);
          const isOn = isAuto || manualRegions.has(rd.code);
          rHtml += '<button class="m3-filter-chip ' + (isOn ? 'active' : '') + '" ' + (extraSourcesBusy ? 'disabled ' : '') + 'data-reg="' + rd.code + '" onclick="toggleEpgRegionFromWeb(this.dataset.reg)"><span>' + escapeHtml(rd.label) + (isAuto ? ' (Oto)' : '') + '</span></button>';
        });
        regRow.innerHTML = rHtml;
      }
      const cEpgEl = document.getElementById('esCustomEpgList');
      const cEpgUrls = cfg.custom_epg_urls || [];
      if (cEpgEl) {
        cEpgEl.innerHTML = cEpgUrls.map((u, idx) =>
          '<div style="display:flex; align-items:center; justify-content:space-between; gap:8px; padding:4px 0;">' +
            '<span class="atlas-src-sub" style="font-family:monospace; flex:1; display:inline-flex; align-items:center; gap:6px;" title="' + escapeHtml(u) + '">' + atlasIcon('tv', 13) + '<span>' + escapeHtml(u) + '</span></span>' +
            '<button class="m3-card-btn danger" style="padding:4px 7px; min-width:auto;" ' + (extraSourcesBusy ? 'disabled ' : '') + 'onclick="removeCustomEpgUrlFromWeb(' + idx + ')">' + atlasIcon('close', 13) + '</button>' +
          '</div>'
        ).join('');
      }

      // Channel prefs summary
      const pf = extraSourcesState.prefs || livePrefsMeta;
      const pfEl = document.getElementById('esPrefsSummary');
      if (pfEl) {
        pfEl.innerHTML = '<span style="display:inline-flex;align-items:center;gap:10px;flex-wrap:wrap;">' +
          '<span style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('star', 13, 'color:var(--atlas-gold);') + (pf.favorite_count || 0) + t(' favori', ' favorites') + '</span>' +
          '<span style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('eyeOff', 13) + (pf.hidden_count || 0) + t(' gizli', ' hidden') + '</span>' +
          '<span style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('edit', 13) + (pf.renamed_count || 0) + t(' yeniden adlandırılmış', ' renamed') + '</span>' +
        '</span>';
      }
    }

    async function saveExtraSourcesConfig(nextCfg, toastMsg) {
      extraSourcesBusy = true;
      renderExtraSourcesModal();
      try {
        const res = await fetch('/api/live/extra-sources', {
          method: 'PUT',
          headers: Object.assign({ 'Content-Type': 'application/json' }, authHeaders()),
          body: JSON.stringify(nextCfg)
        });
        const data = await res.json();
        if (!res.ok) {
          showToast(data.error || 'Ayarlar kaydedilemedi', 'warn');
          return;
        }
        extraSourcesState = {
          config: data.config || nextCfg,
          stats: data.stats || extraSourcesState.stats,
          presets: data.presets || extraSourcesState.presets,
          epg_regions: data.epg_regions || extraSourcesState.epg_regions,
          epg_status: data.epg_status || extraSourcesState.epg_status,
          scheduler: data.scheduler || extraSourcesState.scheduler,
          prefs: data.prefs || extraSourcesState.prefs
        };
        if (toastMsg) showToast(toastMsg);
        await loadLiveChannels(true);
      } catch (e) {
        showToast('Bağlantı hatası', 'warn');
      } finally {
        extraSourcesBusy = false;
        renderExtraSourcesModal();
        renderLiveSummaryBar();
      }
    }

    function cloneExtraCfg() {
      const c = extraSourcesState.config || { include_new_channels: true, enabled_builtins: [], custom_sources: [], enabled_epg_regions: [], custom_epg_urls: [], auto_refresh_hours: 12, auto_health_check: false };
      return {
        include_new_channels: !!c.include_new_channels,
        enabled_builtins: (c.enabled_builtins || []).slice(),
        custom_sources: (c.custom_sources || []).map(x => Object.assign({}, x)),
        enabled_epg_regions: (c.enabled_epg_regions || []).slice(),
        custom_epg_urls: (c.custom_epg_urls || []).slice(),
        auto_refresh_hours: Number(c.auto_refresh_hours || 0),
        auto_health_check: !!c.auto_health_check
      };
    }

    function setAutoRefreshHoursFromWeb(hours) {
      const cfg = cloneExtraCfg();
      cfg.auto_refresh_hours = hours;
      saveExtraSourcesConfig(cfg, hours > 0 ? ('Otomatik yenileme: ' + hours + ' saat') : 'Otomatik yenileme kapatıldı');
    }

    function setAutoHealthCheckFromWeb(checked) {
      const cfg = cloneExtraCfg();
      cfg.auto_health_check = !!checked;
      saveExtraSourcesConfig(cfg);
    }

    function toggleEpgRegionFromWeb(code) {
      const cfg = cloneExtraCfg();
      const set = new Set(cfg.enabled_epg_regions || []);
      if (set.has(code)) set.delete(code);
      else set.add(code);
      cfg.enabled_epg_regions = Array.from(set);
      saveExtraSourcesConfig(cfg, 'EPG bölgesi güncellendi: ' + code.toUpperCase());
    }

    function addCustomEpgUrlFromWeb() {
      const el = document.getElementById('esCustomEpgUrl');
      const raw = (el.value || '').trim();
      if (!/^https?:\/\/\S+$/i.test(raw)) {
        showToast('Geçerli bir http:// veya https:// XMLTV adresi girin', 'warn');
        return;
      }
      const cfg = cloneExtraCfg();
      if (cfg.custom_epg_urls.some(u => u.toLowerCase() === raw.toLowerCase())) {
        showToast('Bu EPG adresi zaten ekli', 'warn');
        return;
      }
      cfg.custom_epg_urls.push(raw);
      el.value = '';
      saveExtraSourcesConfig(cfg, 'Özel EPG kaynağı eklendi');
    }

    function removeCustomEpgUrlFromWeb(idx) {
      const cfg = cloneExtraCfg();
      cfg.custom_epg_urls.splice(idx, 1);
      saveExtraSourcesConfig(cfg, 'EPG kaynağı kaldırıldı');
    }

    async function refreshEpgFromWeb() {
      const btn = document.getElementById('esEpgRefreshBtn');
      if (btn) { btn.disabled = true; btn.innerHTML = atlasSpinner(false) + '<span>' + t('Güncelleniyor...', 'Refreshing...') + '</span>'; }
      try {
        const res = await fetch('/api/live/epg/refresh', { method: 'POST', headers: authHeaders() });
        const data = await res.json();
        if (res.ok && data.epg) {
          extraSourcesState.epg_status = data.epg;
          renderExtraSourcesModal();
          loadLiveEpg();
          showToast(t('EPG güncellendi: ', 'EPG refreshed: ') + data.epg.channels_matched + t(' kanal', ' channels'), 'check');
        }
      } catch (e) {
        showToast(t('EPG güncellenemedi', 'EPG refresh failed'), 'warn');
      } finally {
        if (btn) { btn.disabled = false; btn.innerHTML = atlasIcon('refresh', 14) + '<span data-tr="EPG Yenile" data-en="Refresh EPG">' + t('EPG Yenile', 'Refresh EPG') + '</span>'; }
      }
    }

    async function runBulkChannelPref(action) {
      try {
        const res = await fetch('/api/live/prefs/bulk', {
          method: 'POST',
          headers: Object.assign({ 'Content-Type': 'application/json' }, authHeaders()),
          body: JSON.stringify({ action: action })
        });
        const data = await res.json();
        if (res.ok) {
          extraSourcesState.prefs = data.summary || extraSourcesState.prefs;
          showToast((data.affected || 0) + ' kanal güncellendi');
          await loadLiveChannels(true);
          renderExtraSourcesModal();
        }
      } catch (e) {
        showToast('Toplu işlem başarısız', 'warn');
      }
    }

    async function restoreBackupFromWeb(input) {
      const file = input.files && input.files[0];
      input.value = '';
      if (!file) return;
      const text = await file.text();
      extraSourcesBusy = true;
      renderExtraSourcesModal();
      try {
        const res = await fetch('/api/backup/restore', {
          method: 'POST',
          headers: Object.assign({ 'Content-Type': 'application/json' }, authHeaders()),
          body: text
        });
        const data = await res.json();
        if (!res.ok) {
          showToast(data.error || 'Geri yükleme başarısız', 'warn');
          return;
        }
        extraSourcesState.config = data.config || extraSourcesState.config;
        extraSourcesState.stats = data.stats || extraSourcesState.stats;
        extraSourcesState.scheduler = data.scheduler || extraSourcesState.scheduler;
        extraSourcesState.prefs = data.prefs || extraSourcesState.prefs;
        showToast('Yedek başarıyla geri yüklendi');
        await loadLiveChannels(true);
        await loadLibrary();
      } catch (e) {
        showToast('Yedek dosyası okunamadı', 'warn');
      } finally {
        extraSourcesBusy = false;
        renderExtraSourcesModal();
      }
    }

    async function toggleShowHiddenLive() {
      showHiddenLive = !showHiddenLive;
      await loadLiveChannels(true);
    }

    async function quickToggleChannelPref(channelId, field) {
      const ch = liveChannels.find(c => c.id === channelId);
      if (!ch) return;
      const pref = {
        hidden: field === 'hidden' ? !ch.hidden : !!ch.hidden,
        favorite: field === 'favorite' ? !ch.favorite : !!ch.favorite,
        custom_name: ch.custom_name || '',
        custom_group: ch.custom_group || ''
      };
      try {
        const res = await fetch('/api/live/prefs/' + encodeURIComponent(channelId), {
          method: 'PUT',
          headers: Object.assign({ 'Content-Type': 'application/json' }, authHeaders()),
          body: JSON.stringify(pref)
        });
        if (res.ok) {
          await loadLiveChannels(true);
          showToast(field === 'favorite' ? (pref.favorite ? t('Favorilere eklendi', 'Added to favorites') : t('Favorilerden çıkarıldı', 'Removed from favorites')) : (pref.hidden ? t('Kanal gizlendi', 'Channel hidden') : t('Kanal görünür yapıldı', 'Channel unhidden')), field === 'favorite' && pref.favorite ? 'star' : 'check');
        }
      } catch (e) {
        showToast('Tercih kaydedilemedi', 'warn');
      }
    }

    function openEditChannelModal(channelId) {
      const ch = liveChannels.find(c => c.id === channelId);
      if (!ch) return;
      editingChannelId = channelId;
      const origName = ch.original_name || ch.name;
      const origGroup = ch.original_group || ch.clean_group;
      document.getElementById('ecOrigInfo').textContent = 'Orijinal: ' + origName + ' (' + origGroup + ') • ID: ' + ch.id;
      document.getElementById('ecCustomName').value = ch.custom_name || '';
      document.getElementById('ecCustomGroup').value = ch.custom_group || '';
      document.getElementById('ecFav').checked = !!ch.favorite;
      document.getElementById('ecHidden').checked = !!ch.hidden;
      document.getElementById('editChannelModal').classList.add('open');
    }

    function closeEditChannelModal() {
      document.getElementById('editChannelModal').classList.remove('open');
      editingChannelId = '';
    }

    async function saveEditingChannelPref() {
      if (!editingChannelId) return;
      const pref = {
        custom_name: (document.getElementById('ecCustomName').value || '').trim(),
        custom_group: (document.getElementById('ecCustomGroup').value || '').trim(),
        favorite: !!document.getElementById('ecFav').checked,
        hidden: !!document.getElementById('ecHidden').checked
      };
      try {
        const res = await fetch('/api/live/prefs/' + encodeURIComponent(editingChannelId), {
          method: 'PUT',
          headers: Object.assign({ 'Content-Type': 'application/json' }, authHeaders()),
          body: JSON.stringify(pref)
        });
        if (res.ok) {
          closeEditChannelModal();
          await loadLiveChannels(true);
          showToast('Kanal güncellendi');
        }
      } catch (e) {
        showToast('Kaydedilemedi', 'warn');
      }
    }

    async function resetEditingChannelPref() {
      if (!editingChannelId) return;
      try {
        const res = await fetch('/api/live/prefs/' + encodeURIComponent(editingChannelId), {
          method: 'DELETE',
          headers: authHeaders()
        });
        if (res.ok) {
          closeEditChannelModal();
          await loadLiveChannels(true);
          showToast('Kanal varsayılana sıfırlandı');
        }
      } catch (e) {
        showToast('Sıfırlanamadı', 'warn');
      }
    }

    function toggleIncludeNewExtra(checked) {
      const cfg = cloneExtraCfg();
      cfg.include_new_channels = !!checked;
      saveExtraSourcesConfig(cfg);
    }

    function toggleBuiltinExtra(id, checked) {
      const cfg = cloneExtraCfg();
      const list = cfg.enabled_builtins.filter(x => x !== id);
      if (checked) list.push(id);
      cfg.enabled_builtins = list;
      saveExtraSourcesConfig(cfg);
    }

    function deriveLabelFromUrl(rawUrl) {
      try {
        const u = new URL(rawUrl);
        const seg = (u.pathname || '').replace(/\/+$/, '').split('/').pop() || '';
        const clean = seg.replace(/\.m3u8?$/i, '');
        return clean || u.hostname || 'Özel M3U';
      } catch (e) {
        return 'Özel M3U';
      }
    }

    function addCustomExtraUrl() {
      const nameEl = document.getElementById('esCustomName');
      const urlEl = document.getElementById('esCustomUrl');
      const rawUrl = (urlEl.value || '').trim();
      if (!/^https?:\/\/\S+$/i.test(rawUrl)) {
        showToast('Geçerli bir http:// veya https:// liste adresi girin', 'warn');
        return;
      }
      const cfg = cloneExtraCfg();
      if (cfg.custom_sources.some(s => s.kind === 'url' && (s.url || '').toLowerCase() === rawUrl.toLowerCase())) {
        showToast('Bu liste adresi zaten ekli', 'warn');
        return;
      }
      const label = (nameEl.value || '').trim() || deriveLabelFromUrl(rawUrl);
      const id = 'url_' + Math.random().toString(16).slice(2, 12);
      cfg.custom_sources.push({ id: id, name: label, kind: 'url', url: rawUrl, file_name: '', enabled: true });
      nameEl.value = '';
      urlEl.value = '';
      saveExtraSourcesConfig(cfg, 'Liste eklendi: ' + label);
    }

    function toggleCustomExtra(id, checked) {
      const cfg = cloneExtraCfg();
      cfg.custom_sources = cfg.custom_sources.map(s => s.id === id ? Object.assign({}, s, { enabled: !!checked }) : s);
      saveExtraSourcesConfig(cfg);
    }

    async function deleteCustomExtra(id, name) {
      extraSourcesBusy = true;
      renderExtraSourcesModal();
      try {
        const res = await fetch('/api/live/extra-sources/' + encodeURIComponent(id), {
          method: 'DELETE',
          headers: authHeaders()
        });
        const data = await res.json();
        if (!res.ok) {
          showToast(data.error || 'Liste kaldırılamadı', 'warn');
          return;
        }
        extraSourcesState = {
          config: data.config || extraSourcesState.config,
          stats: data.stats || extraSourcesState.stats,
          presets: data.presets || extraSourcesState.presets
        };
        showToast('Liste kaldırıldı: ' + name);
        await loadLiveChannels(true);
      } catch (e) {
        showToast('Liste kaldırılamadı', 'warn');
      } finally {
        extraSourcesBusy = false;
        renderExtraSourcesModal();
        renderLiveSummaryBar();
      }
    }

    async function uploadCustomExtraFile(input) {
      const file = input.files && input.files[0];
      input.value = '';
      if (!file) return;
      if (file.size > 6 * 1024 * 1024) {
        showToast('Dosya 6 MB sınırından büyük', 'warn');
        return;
      }
      const text = await file.text();
      if (!/#EXTINF/i.test(text)) {
        showToast('Geçerli #EXTINF M3U kayıtları bulunamadı', 'warn');
        return;
      }
      const nameEl = document.getElementById('esCustomName');
      const label = (nameEl.value || '').trim() || file.name;
      extraSourcesBusy = true;
      renderExtraSourcesModal();
      try {
        const res = await fetch('/api/live/extra-sources/upload', {
          method: 'POST',
          headers: Object.assign({ 'Content-Type': 'application/json' }, authHeaders()),
          body: JSON.stringify({ name: label, content: text })
        });
        const data = await res.json();
        if (!res.ok) {
          showToast(data.error || 'Yükleme başarısız', 'warn');
          return;
        }
        nameEl.value = '';
        extraSourcesState = {
          config: data.config || extraSourcesState.config,
          stats: data.stats || extraSourcesState.stats,
          presets: data.presets || extraSourcesState.presets
        };
        showToast('Yüklendi: ' + (data.source ? data.source.name : label));
        await loadLiveChannels(true);
      } catch (e) {
        showToast('Dosya yüklenemedi', 'warn');
      } finally {
        extraSourcesBusy = false;
        renderExtraSourcesModal();
        renderLiveSummaryBar();
      }
    }

    async function reloadExtraPlaylistsFromWeb() {
      extraSourcesBusy = true;
      renderExtraSourcesModal();
      try {
        const res = await fetch('/api/live/reload', { method: 'POST', headers: authHeaders() });
        const data = await res.json();
        if (res.ok && data.stats) {
          extraSourcesState.stats = data.stats;
          showToast('Katalog yenilendi: +' + data.stats.extra_backups + ' yedek, +' + data.stats.extra_channels + ' kanal');
          await loadLiveChannels(true);
        }
      } catch (e) {
        showToast('Yenileme başarısız', 'warn');
      } finally {
        extraSourcesBusy = false;
        renderExtraSourcesModal();
        renderLiveSummaryBar();
      }
    }

    function renderLiveGroupChips() {
      const row = document.getElementById('liveGroupChips');
      if (!row) return;
      let html = '<button class="m3-filter-chip ' + (activeLiveGroup === 'all' ? 'active ' : '') + 'm3-ripple-container" data-group="all" onclick="filterLiveGroup(this.dataset.group, this)">' +
        '<svg class="m3-icon m3-chip-check" viewBox="0 0 24 24"><path d="M9 16.17L4.83 12l-1.42 1.41L9 19 21 7l-1.41-1.41z"/></svg>' +
        '<span>' + t('Tümü', 'All') + ' (' + liveChannels.length + ')</span></button>';
      if (livePrefsMeta.favorite_count > 0 || activeLiveGroup === '__fav__') {
        const favCount = liveChannels.filter(c => c.favorite).length;
        html += '<button class="m3-filter-chip ' + (activeLiveGroup === '__fav__' ? 'active ' : '') + 'm3-ripple-container" data-group="__fav__" onclick="filterLiveGroup(this.dataset.group, this)">' +
          atlasIcon('star', 13, 'color:var(--atlas-gold);') +
          '<span>' + t('Favoriler', 'Favorites') + ' (' + favCount + ')</span></button>';
      }
      if (liveHealthSummary && liveHealthSummary.ok_count > 0) {
        html += '<button class="m3-filter-chip ' + (liveOnlyWorking ? 'active ' : '') + 'm3-ripple-container" onclick="toggleLiveOnlyWorking()">' +
          atlasIcon('check', 13, 'color:var(--atlas-success);') +
          '<span>' + t('Yalnızca Aktif', 'Online Only') + ' (' + liveHealthSummary.ok_count + ')</span></button>';
      }
      if (livePrefsMeta.hidden_count > 0 || showHiddenLive) {
        html += '<button class="m3-filter-chip ' + (showHiddenLive ? 'active ' : '') + 'm3-ripple-container" onclick="toggleShowHiddenLive()">' +
          atlasIcon('eyeOff', 13) +
          '<span>' + t('Gizliler', 'Hidden') + ' (' + livePrefsMeta.hidden_count + ')</span></button>';
      }
      liveGroups.slice().sort((a, b) => stripEmoji(a.name).localeCompare(stripEmoji(b.name), undefined, { sensitivity: 'base' })).forEach(g => {
        const isActive = activeLiveGroup === g.name;
        const gLabel = stripEmoji(g.name) || g.name;
        html += '<button class="m3-filter-chip ' + (isActive ? 'active ' : '') + 'm3-ripple-container" data-group="' + escapeHtml(g.name) + '" onclick="filterLiveGroup(this.dataset.group, this)">' +
          '<svg class="m3-icon m3-chip-check" viewBox="0 0 24 24"><path d="M9 16.17L4.83 12l-1.42 1.41L9 19 21 7l-1.41-1.41z"/></svg>' +
          '<span>' + escapeHtml(gLabel) + ' (' + g.count + ')</span></button>';
      });
      row.innerHTML = html;
    }

    function filterLiveGroup(groupName, btn) {
      activeLiveGroup = groupName;
      liveDisplayLimit = 120;
      renderLiveGroupChips();
      renderLiveChannels();
    }

    function buildLiveStreamUrl(channelId, sourceName) {
      const base = getReachableBaseOrigin();
      let url = base + '/live/stream?id=' + encodeURIComponent(channelId);
      if (sourceName) url += '&source=' + encodeURIComponent(sourceName);
      return url;
    }

    function openLivePlaylistInVLC() {
      let url = getReachableBaseOrigin() + '/live.m3u';
      if (isMultiUser && authToken) url += '?token=' + encodeURIComponent(authToken);
      openInVLC(url, 'Atlas Live TV');
    }

    function playLiveInVLC(channelId, channelName, sourceName) {
      openInVLC(buildLiveStreamUrl(channelId, sourceName), channelName || t('Canlı TV', 'Live TV'));
    }

    function updateLivePlayerEpgStrip(channelId) {
      var box = document.getElementById('livePlayerEpg');
      if (!box) return;
      var epg = liveEpgMap[channelId];
      if (!epg || !epg.now || !epg.now.title) {
        box.style.display = 'none';
        box.innerHTML = '';
        return;
      }
      var pct = computeEpgPct(epg.now);
      var range = (epg.now.start_unix && epg.now.stop_unix)
        ? (formatEpgClock(epg.now.start_unix) + '–' + formatEpgClock(epg.now.stop_unix))
        : '';
      var nextHtml = (epg.next && epg.next.title)
        ? ('<div class="atlas-epg-next">' + t('Sonraki: ', 'Next: ') + escapeHtml(epg.next.title) + (epg.next.start_unix ? (' (' + formatEpgClock(epg.next.start_unix) + ')') : '') + '</div>')
        : '';
      box.style.display = '';
      box.innerHTML = '<div class="atlas-epg-row">' +
        '<span class="atlas-epg-now">' + escapeHtml(epg.now.title) + '</span>' +
        (range ? '<span class="atlas-epg-time">' + range + '</span>' : '') +
      '</div>' +
      '<div class="atlas-epg-track"><div class="atlas-epg-fill" style="width:' + pct + '%;"></div></div>' +
      nextHtml;
    }

    function zapLiveChannel(delta) {
      var list = activeLiveFiltered.length ? activeLiveFiltered : liveChannels;
      if (!list.length) return;
      var idx = list.findIndex(function(c) { return c.id === currentLivePlayerChannelId; });
      if (idx < 0) idx = 0;
      else idx = (idx + delta + list.length) % list.length;
      var nextCh = list[idx];
      if (nextCh) playLiveInBrowser(nextCh.id, nextCh.name);
    }

    function playLiveInBrowser(channelId, channelName, sourceName) {
      currentLivePlayerChannelId = channelId;
      const modal = document.getElementById('livePlayerModal');
      const titleEl = document.getElementById('livePlayerTitle');
      const statusEl = document.getElementById('livePlayerStatus');
      const videoEl = document.getElementById('liveVideoEl');
      const streamUrl = '/live/stream?id=' + encodeURIComponent(channelId) + (sourceName ? '&source=' + encodeURIComponent(sourceName) : '');
      const fullStreamUrl = buildLiveStreamUrl(channelId, sourceName);
      videoEl.dataset.atlasPreviewSource = streamUrl;
      videoEl.dataset.atlasPreviewFormat = 'hls';
      videoEl.dataset.atlasLive = '1';

      // Pause background mini-player audio so audio streams do not overlap
      var bgAudio = document.getElementById('mrAudioEl');
      if (bgAudio && !bgAudio.paused) bgAudio.pause();

      titleEl.textContent = (channelName || t('Canlı Yayın', 'Live Stream')) + (sourceName ? ' · ' + sourceName : '');
      statusEl.textContent = t('Yayın çözümleniyor ve bağlanılıyor...', 'Resolving and connecting to stream...');
      updateLivePlayerEpgStrip(channelId);

      var srcBtn = document.getElementById('livePlayerSourcesBtn');
      if (srcBtn) {
        srcBtn.onclick = function() { openLiveSources(channelId, channelName || channelId); };
      }
      document.getElementById('livePlayerVlcBtn').onclick = () => openInVLC(fullStreamUrl, channelName || t('Canlı Yayın', 'Live Stream'));
      document.getElementById('livePlayerCopyBtn').onclick = () => {
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(fullStreamUrl).then(() => showToast(t('Akış adresi kopyalandı!', 'Stream URL copied!'), 'copy'));
        } else {
          prompt('Live Stream URL:', fullStreamUrl);
        }
      };

      if (liveHlsInstance) {
        liveHlsInstance.destroy();
        liveHlsInstance = null;
      }
      videoEl.removeAttribute('src');
      videoEl.load();

      modal.classList.add('open');

      if (window.Hls && Hls.isSupported()) {
        const hls = new Hls({ enableWorker: true, lowLatencyMode: true });
        liveHlsInstance = hls;
        hls.loadSource(streamUrl);
        hls.attachMedia(videoEl);
        hls.on(Hls.Events.MANIFEST_PARSED, () => {
          statusEl.textContent = t('Canlı akış aktif.', 'Live stream active.');
          videoEl.play().catch(() => {});
        });
        hls.on(Hls.Events.ERROR, (ev, data) => {
          if (data && data.fatal) {
            statusEl.textContent = t("Tarayıcı oynatıcısı bu akışı açamadı (kodek/DRM/CORS). VLC'de Aç veya Kaynaklar butonunu deneyin.", 'Browser player could not open this stream (codec/DRM/CORS). Try Open in VLC or Sources.');
          }
        });
      } else if (videoEl.canPlayType('application/vnd.apple.mpegurl')) {
        videoEl.src = streamUrl;
        videoEl.addEventListener('loadedmetadata', () => {
          statusEl.textContent = t('Canlı akış aktif.', 'Live stream active.');
          videoEl.play().catch(() => {});
        }, { once: true });
      } else {
        videoEl.src = streamUrl;
        statusEl.textContent = t("Tarayıcı HLS desteklemiyor — VLC'de Aç butonunu kullanın.", 'Browser does not support HLS — use Open in VLC.');
      }
    }

    function closeLivePlayerModal() {
      const modal = document.getElementById('livePlayerModal');
      const videoEl = document.getElementById('liveVideoEl');
      if (liveHlsInstance) {
        liveHlsInstance.destroy();
        liveHlsInstance = null;
      }
      if (videoEl) {
        videoEl.pause();
        videoEl.removeAttribute('src');
        videoEl.load();
      }
      currentLivePlayerChannelId = '';
      modal.classList.remove('open');
    }

    async function openLiveSources(channelId, channelName) {
      const modal = document.getElementById('liveSourceModal');
      const titleEl = document.getElementById('liveSourceTitle');
      const listEl = document.getElementById('liveSourceList');
      titleEl.textContent = (channelName || channelId) + ' · ' + t('Canlı Kaynaklar', 'Live Sources');
      listEl.innerHTML = '<div class="m3-empty-state" style="gap:10px;">' + atlasSpinner(true) + '<div>' + t('Resmi, yedek ve ek kaynaklar taranıyor...', 'Checking official, backup, and extra sources...') + '</div></div>';
      modal.classList.add('open');

      try {
        const res = await fetch('/api/live/sources?id=' + encodeURIComponent(channelId), { headers: authHeaders() });
        const data = await res.json();
        const sources = (data && data.sources) ? data.sources : [];
        if (sources.length === 0) {
          listEl.innerHTML = '<div class="m3-empty-state"><div>' + t('Bu kanal için aktif kaynak bulunamadı.', 'No active sources found for this channel.') + '</div></div>';
          return;
        }
        listEl.innerHTML = sources.map(s => {
          const lat = (s.latency_ms && s.latency_ms > 0) ? (' ' + s.latency_ms + 'ms') : '';
          let badge = '<span class="atlas-tag">' + t('YEDEK', 'BACKUP') + '</span>';
          if (s.alive || s.health_status === 'ok') {
            badge = '<span class="atlas-tag ok" style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('check', 12) + '<span>' + t('ÇEVRİMİÇİ', 'ONLINE') + lat + '</span></span>';
          } else if (s.health_status === 'geo') {
            badge = '<span class="atlas-tag geo" style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('globe', 12) + '<span>' + t('BÖLGE KISITLI', 'GEO-BLOCKED') + '</span></span>';
          } else if (s.health_status === 'dead') {
            badge = '<span class="atlas-tag dead" style="display:inline-flex;align-items:center;gap:4px;">' + atlasIcon('close', 12) + '<span>' + t('ÇEVRİMDIŞI', 'OFFLINE') + '</span></span>';
          }
          return '<div class="m3-source-item" style="display:flex; align-items:center; justify-content:space-between; gap:12px; padding:14px; border-radius:14px; background:var(--md-sys-color-surface-container); border:1px solid var(--md-sys-color-outline-variant); margin-bottom:10px; flex-wrap:wrap;">' +
            '<div style="min-width:0; flex:1;">' +
              '<div style="font-weight:700; font-size:14px; color:var(--md-sys-color-on-surface);">' + escapeHtml(s.name) + ' · ' + escapeHtml(s.quality) + '</div>' +
              '<div style="font-size:12px; color:var(--md-sys-color-on-surface-variant); margin-top:2px;">' + escapeHtml(s.title) + '</div>' +
            '</div>' +
            '<div style="display:flex; align-items:center; gap:8px;">' +
              badge +
              '<button class="m3-pill-btn primary" style="height:34px; padding:0 12px; font-size:12px;" data-id="' + escapeHtml(channelId) + '" data-name="' + escapeHtml(channelName) + '" data-src="' + escapeHtml(s.name) + '" onclick="closeLiveSourceModal(); playLiveInBrowser(this.dataset.id, this.dataset.name, this.dataset.src)">' + atlasIcon('play', 14) + '<span>' + t('İzle', 'Watch') + '</span></button>' +
              '<button class="m3-pill-btn vlc" style="height:34px; padding:0 12px; font-size:12px;" data-id="' + escapeHtml(channelId) + '" data-name="' + escapeHtml(channelName) + '" data-src="' + escapeHtml(s.name) + '" onclick="playLiveInVLC(this.dataset.id, this.dataset.name, this.dataset.src)">' + atlasIcon('external', 13) + '<span>VLC</span></button>' +
            '</div>' +
          '</div>';
        }).join('');
      } catch (e) {
        listEl.innerHTML = '<div style="color:var(--md-sys-color-error); padding:24px; text-align:center;">' + t('Kaynaklar alınamadı.', 'Failed to load sources.') + '</div>';
      }
    }

    function closeLiveSourceModal() {
      document.getElementById('liveSourceModal').classList.remove('open');
    }

    function renderLiveChannels() {
      const grid = document.getElementById('liveChannelsGrid');
      const countEl = document.getElementById('liveChannelCount');
      const q = (document.getElementById('liveSearchInput')?.value || '').trim().toLowerCase();

      const filtered = liveChannels.filter(ch => {
        if (activeLiveGroup === '__fav__' && !ch.favorite) return false;
        if (activeLiveGroup !== 'all' && activeLiveGroup !== '__fav__' && ch.clean_group !== activeLiveGroup) return false;
        if (liveOnlyWorking) {
          const hi = liveChannelHealth[ch.id];
          if (!hi || hi.status !== 'ok') return false;
        }
        if (q) {
          const epg = liveEpgMap[ch.id];
          const epgTitle = (epg && epg.now && epg.now.title) ? epg.now.title.toLowerCase() : '';
          if (!(ch.name.toLowerCase().includes(q) || ch.id.toLowerCase().includes(q) || ch.clean_group.toLowerCase().includes(q) || (ch.original_name && ch.original_name.toLowerCase().includes(q)) || epgTitle.includes(q))) return false;
        }
        return true;
      });
      activeLiveFiltered = filtered;

      const shown = filtered.slice(0, liveDisplayLimit);
      if (countEl) {
        countEl.textContent = filtered.length > shown.length
          ? (shown.length + ' / ' + filtered.length + t(' kanal', ' channels'))
          : (filtered.length + t(' kanal gösteriliyor', ' channels'));
      }

      if (filtered.length === 0) {
        grid.innerHTML = '<div class="m3-empty-state" style="grid-column:1/-1;">' + atlasIcon('tv', 32, 'opacity:0.45;') + '<h3 style="font-size:16px; color:var(--md-sys-color-on-surface);">' + t('Eşleşen kanal bulunamadı.', 'No matching channels.') + '</h3></div>';
        return;
      }

      let html = shown.map(ch => {
        const badges = [];
        if (ch.has_kool) badges.push('Kool.ws');
        if (ch.is_sport) badges.push(t('Çoklu Spor', 'Multi-Sport'));
        const extra = badges.length ? (' • ' + badges.join(' + ')) : '';
        const hInfo = liveChannelHealth[ch.id];
        let healthDot = '';
        if (hInfo && hInfo.status === 'ok') {
          const tip = t('Çevrimiçi', 'Online') + (hInfo.latency_ms ? ' (' + hInfo.latency_ms + 'ms)' : '');
          healthDot = '<span class="atlas-health-dot ok" title="' + tip + '"></span>';
        } else if (hInfo && hInfo.status === 'geo') {
          healthDot = '<span class="atlas-health-dot geo" title="' + t('Bölge kısıtlı / 403', 'Geo-blocked / 403') + '"></span>';
        } else if (hInfo && hInfo.status === 'dead') {
          healthDot = '<span class="atlas-health-dot dead" title="' + t('Çevrimdışı', 'Offline') + '"></span>';
        }

        const mono = escapeHtml(atlasMonogram(ch.name));
        const avatarHtml = ch.logo
          ? '<div class="atlas-ch-avatar-wrap">' +
              '<img class="m3-live-logo" src="' + escapeHtml(ch.logo) + '" loading="lazy" alt="' + escapeHtml(ch.name) + '" onerror="this.style.display=\'none\';if(this.nextElementSibling)this.nextElementSibling.style.display=\'flex\';">' +
              '<span class="atlas-ch-monogram" style="display:none;">' + mono + '</span>' +
            '</div>'
          : '<div class="atlas-ch-avatar-wrap"><span class="atlas-ch-monogram">' + mono + '</span></div>';

        const epg = liveEpgMap[ch.id];
        let epgHtml = '';
        if (epg && epg.now && epg.now.title) {
          const pct = computeEpgPct(epg.now);
          const timeLbl = (epg.now.start_unix && epg.now.stop_unix) ? (formatEpgClock(epg.now.start_unix) + '–' + formatEpgClock(epg.now.stop_unix)) : '';
          epgHtml = '<div class="atlas-epg-strip">' +
            '<div class="atlas-epg-row">' +
              '<span class="atlas-epg-now" title="' + escapeHtml(epg.now.title) + '">' + escapeHtml(epg.now.title) + '</span>' +
              (timeLbl ? '<span class="atlas-epg-time">' + timeLbl + '</span>' : '') +
            '</div>' +
            '<div class="atlas-epg-track"><div class="atlas-epg-fill" style="width:' + pct + '%;"></div></div>' +
            (epg.next && epg.next.title ? '<div class="atlas-epg-next" title="' + escapeHtml(epg.next.title) + '">' + t('Sonraki: ', 'Next: ') + escapeHtml(epg.next.title) + '</div>' : '') +
          '</div>';
        }

        return '<div class="m3-live-card" style="' + (ch.hidden ? 'opacity:0.52; border-style:dashed;' : '') + '">' +
          '<div class="m3-live-head">' +
            avatarHtml +
            '<div class="m3-live-meta">' +
              '<div class="m3-live-name" style="display:flex; align-items:center; gap:6px;" title="' + escapeHtml(ch.name) + '">' + healthDot + (ch.favorite ? atlasIcon('star', 13, 'color:var(--atlas-gold);') : '') + '<span style="overflow:hidden; text-overflow:ellipsis; white-space:nowrap;">' + escapeHtml(ch.name) + '</span></div>' +
              '<div class="m3-live-group">' + escapeHtml(stripEmoji(ch.clean_group) || ch.clean_group) + escapeHtml(extra) + (ch.hidden ? t(' • Gizli', ' • Hidden') : '') + '</div>' +
            '</div>' +
            '<div style="display:flex; gap:2px; flex-shrink:0;">' +
              '<button class="m3-icon-btn" style="width:28px; height:28px; color:' + (ch.favorite ? 'var(--atlas-gold)' : 'var(--md-sys-color-on-surface-variant)') + ';" data-id="' + escapeHtml(ch.id) + '" onclick="quickToggleChannelPref(this.dataset.id, \'favorite\')" title="' + t('Favori', 'Favorite') + '">' + atlasIcon(ch.favorite ? 'star' : 'starOutline', 15) + '</button>' +
              '<button class="m3-icon-btn" style="width:28px; height:28px;" data-id="' + escapeHtml(ch.id) + '" onclick="openEditChannelModal(this.dataset.id)" title="' + t('Düzenle', 'Edit') + '">' + atlasIcon('edit', 14) + '</button>' +
              '<button class="m3-icon-btn" style="width:28px; height:28px;" data-id="' + escapeHtml(ch.id) + '" onclick="quickToggleChannelPref(this.dataset.id, \'hidden\')" title="' + (ch.hidden ? t('Görünür yap', 'Unhide') : t('Gizle', 'Hide')) + '">' + atlasIcon(ch.hidden ? 'eyeOff' : 'eye', 14) + '</button>' +
            '</div>' +
          '</div>' +
          epgHtml +
          '<div class="m3-live-actions">' +
            '<button class="m3-pill-btn primary" style="height:34px; padding:0 12px; font-size:12px;" data-id="' + escapeHtml(ch.id) + '" data-name="' + escapeHtml(ch.name) + '" onclick="playLiveInBrowser(this.dataset.id, this.dataset.name)">' + atlasIcon('play', 14) + '<span>' + t('İzle', 'Watch') + '</span></button>' +
            '<button class="m3-pill-btn vlc" style="height:34px; padding:0 12px; font-size:12px;" data-id="' + escapeHtml(ch.id) + '" data-name="' + escapeHtml(ch.name) + '" onclick="playLiveInVLC(this.dataset.id, this.dataset.name)">' + atlasIcon('external', 13) + '<span>VLC</span></button>' +
            '<button class="m3-pill-btn" style="height:34px; padding:0 12px; font-size:12px;" data-id="' + escapeHtml(ch.id) + '" data-name="' + escapeHtml(ch.name) + '" onclick="openLiveSources(this.dataset.id, this.dataset.name)">' + atlasIcon('bolt', 14) + '<span>' + t('Kaynaklar', 'Sources') + '</span></button>' +
          '</div>' +
        '</div>';
      }).join('');

      if (filtered.length > shown.length) {
        const rem = filtered.length - shown.length;
        html += '<div class="atlas-load-more">' +
          '<button class="m3-pill-btn m3-ripple-container" onclick="loadMoreLiveChannels()">' +
            atlasIcon('plus', 15) +
            '<span>' + t('Daha Fazla Göster (' + rem + ' kaldı)', 'Show More (' + rem + ' remaining)') + '</span>' +
          '</button>' +
        '</div>';
      }
      grid.innerHTML = html;
    }

    // Theme sync (Dark/Light + 4 accents) & EN/TR language toggle
    var ATLAS_UI_STORAGE_KEY = 'atlas_ui_prefs_v1';
    var atlasServerUIPrefs = { theme: 'dark', palette: 'coral', lang: 'tr' };
    var atlasActiveUIPrefs = { theme: 'dark', palette: 'coral', lang: 'tr' };
    var ATLAS_PLACEHOLDER_EN = {
      'searchInput': 'Search movies, series, or anime (e.g. Solo Leveling, Inception, Breaking Bad)...',
      'librarySearchInput': 'Search your library...',
      'liveSearchInput': 'Search channels or current show (e.g. TRT 1, BNT 1, News)...',
      'providerSearchInput': 'Search providers or domains...',
      'streamingProviderSearch': 'Search streaming services...',
      'streamingMoviesSearch': 'Search this service...',
      'ytSearchInput': 'Search YouTube videos...',
      'ytChannelSearch': 'Search this channel...',
      'mrRadioSearch': 'Search radio stations...',
      'mrMediaSearch': 'Search local files...',
      'mrRadioName': 'Station name',
      'mrRadioGenre': 'Genre (opt.)'
    };

    function applyWebUIPrefs(prefs) {
      var theme = (prefs && prefs.theme === 'light') ? 'light' : 'dark';
      var palette = (prefs && ['coral','ocean','forest','violet'].indexOf(prefs.palette) >= 0) ? prefs.palette : 'coral';
      var lang = (prefs && prefs.lang === 'en') ? 'en' : 'tr';
      atlasActiveUIPrefs = { theme: theme, palette: palette, lang: lang };

      document.documentElement.setAttribute('data-theme', theme);
      document.documentElement.setAttribute('data-accent', palette);
      document.documentElement.lang = lang;
      var metaTheme = document.querySelector('meta[name="theme-color"]');
      if (metaTheme) metaTheme.setAttribute('content', theme === 'light' ? '#F3F6FA' : '#0A101D');

      var ids = [
        ['settingsLangTr', lang === 'tr'],
        ['settingsLangEn', lang === 'en'],
        ['settingsThemeDark', theme === 'dark'],
        ['settingsThemeLight', theme === 'light'],
        ['settingsAccentCoral', palette === 'coral'],
        ['settingsAccentOcean', palette === 'ocean'],
        ['settingsAccentForest', palette === 'forest'],
        ['settingsAccentViolet', palette === 'violet']
      ];
      for (var i = 0; i < ids.length; i++) {
        var el = document.getElementById(ids[i][0]);
        if (el) el.classList.toggle('active', ids[i][1]);
      }
      applyWebLanguage(lang);
      updateAtlasAdminTokenUI();
    }

    function applyWebLanguage(lang) {
      var nodes = document.querySelectorAll('[data-tr][data-en]');
      for (var i = 0; i < nodes.length; i++) {
        nodes[i].textContent = lang === 'en' ? nodes[i].getAttribute('data-en') : nodes[i].getAttribute('data-tr');
      }
      for (var id in ATLAS_PLACEHOLDER_EN) {
        var inp = document.getElementById(id);
        if (!inp) continue;
        if (!inp.getAttribute('data-atlas-ph')) {
          inp.setAttribute('data-atlas-ph', inp.getAttribute('placeholder') || '');
        }
        inp.setAttribute('placeholder', lang === 'en' ? ATLAS_PLACEHOLDER_EN[id] : inp.getAttribute('data-atlas-ph'));
      }
      if (currentTab === 'search') {
        if (searchInputEl && searchInputEl.value.trim()) renderSearchResults();
        else if (discoverHomeData) renderDiscoverHome();
      }
      if (currentTab === 'library' && libraryItems) renderLibrary();
      if (currentTab === 'live' && liveChannels.length) {
        renderLiveGroupChips();
        renderLiveSummaryBar();
        renderLiveChannels();
      }
      if (currentTab === 'settings' && providerList.length) {
        renderProviderCatChips();
        renderProvidersGrid();
      }
      if (currentTab === 'media') {
        renderWebRadioList();
        renderWebLocalMediaList();
      }
    }

    function initWebUIPrefs(serverPrefs) {
      if (serverPrefs) {
        atlasServerUIPrefs = {
          theme: serverPrefs.theme || 'dark',
          palette: serverPrefs.palette || 'coral',
          lang: serverPrefs.lang || 'tr'
        };
      }
      var saved = null;
      try {
        var raw = localStorage.getItem(ATLAS_UI_STORAGE_KEY);
        if (raw) saved = JSON.parse(raw);
      } catch (e) {}
      if (saved && saved.manual) {
        applyWebUIPrefs(saved);
      } else {
        applyWebUIPrefs(atlasServerUIPrefs);
      }
    }

    function openAdminTokenSettings(ev) {
      if (ev) ev.stopPropagation();
      switchTab('settings');
      setTimeout(function() {
        var input = document.getElementById('settingsAdminTokenInput');
        if (input) { input.focus(); input.select(); }
      }, 60);
    }

    function setWebUIPref(key, value) {
      var next = {
        theme: atlasActiveUIPrefs.theme,
        palette: atlasActiveUIPrefs.palette,
        lang: atlasActiveUIPrefs.lang,
        manual: true
      };
      next[key] = value;
      applyWebUIPrefs(next);
      try { localStorage.setItem(ATLAS_UI_STORAGE_KEY, JSON.stringify(next)); } catch (e) {}
    }

    async function syncWebUIPrefsFromServer() {
      try { localStorage.removeItem(ATLAS_UI_STORAGE_KEY); } catch (e) {}
      try {
        var res = await fetch('/api/ui-prefs', { headers: authHeaders() });
        var data = await res.json();
        if (data && data.prefs) {
          atlasServerUIPrefs = data.prefs;
        }
      } catch (e) {}
      applyWebUIPrefs(atlasServerUIPrefs);
      showToast(t('Sunucu görünüm ayarları eşitlendi', 'Synced appearance with server'), 'check');
    }

    function updateAtlasAdminTokenUI() {
      var input = document.getElementById('settingsAdminTokenInput');
      if (input && document.activeElement !== input && input.value !== atlasAdminToken) input.value = atlasAdminToken;
      var status = document.getElementById('settingsAdminTokenState');
      if (status) {
        status.innerHTML = atlasAdminToken
          ? ('<span style="display:inline-flex;align-items:center;gap:4px;color:var(--atlas-success-soft);">' + atlasIcon('check', 12) + t('Anahtar bu tarayıcıda kayıtlı', 'Token saved in this browser') + '</span>')
          : t('PC başlatıcısı jetonunu yapıştırarak Yönetici Paneli’ni açın.', 'Paste your PC launcher token to enable the Admin Dashboard.');
      }
      var hasAdminToken = !!atlasAdminToken;
      var railAdmin = document.getElementById('railTabAdmin');
      var bottomAdmin = document.getElementById('bottomTabAdmin');
      if (railAdmin) railAdmin.hidden = !hasAdminToken;
      if (bottomAdmin) bottomAdmin.hidden = !hasAdminToken;
      var badge = document.getElementById('atlasAdminBadge');
      var badgeIco = document.getElementById('atlasAdminBadgeIcon');
      var badgeTxt = document.getElementById('atlasAdminBadgeText');
      if (badge) {
        var req = !!(serverStatusInfo && serverStatusInfo.admin_token_required);
        if (req || atlasAdminToken) {
          badge.style.display = 'inline-flex';
          badge.classList.toggle('warn', req && !atlasAdminToken);
          badge.classList.toggle('ok', !!atlasAdminToken);
          if (badgeIco) badgeIco.innerHTML = atlasIcon(atlasAdminToken ? 'unlock' : 'lock', 12);
          if (badgeTxt) badgeTxt.textContent = atlasAdminToken ? t('Yönetici', 'Admin') : t('Salt-Okunur', 'Read-Only');
        } else {
          badge.style.display = 'none';
        }
      }
    }

    function saveAtlasAdminToken(inputID) {
      var inp = document.getElementById(inputID || 'settingsAdminTokenInput');
      atlasAdminToken = inp ? inp.value.trim() : '';
      try {
        if (atlasAdminToken) localStorage.setItem(ATLAS_ADMIN_TOKEN_KEY, atlasAdminToken);
        else localStorage.removeItem(ATLAS_ADMIN_TOKEN_KEY);
      } catch (e) {}
      updateAtlasAdminTokenUI();
      if (!atlasAdminToken && currentTab === 'admin') switchTab('settings');
      showToast(atlasAdminToken
        ? t('Jeton kaydedildi. Yönetici Paneli menüde kullanılabilir.', 'Token saved. Admin Dashboard is now available in navigation.')
        : t('Yönetici jetonu temizlendi', 'Admin token cleared'), 'key');
    }

    function setAdminDashboardStatus(message, isError) {
      var status = document.getElementById('adminDashboardStatus');
      if (!status) return;
      status.textContent = message || '';
      status.style.color = isError ? 'var(--md-sys-color-error)' : '';
    }

    async function adminFetchJSON(path, options) {
      var init = options || {};
      init.headers = Object.assign({}, authHeaders(), init.headers || {});
      var response = await fetch(path, init);
      var data = await response.json().catch(function() { return {}; });
      if (!response.ok) throw new Error(data.error || ('HTTP ' + response.status));
      return data;
    }

    async function loadAdminDashboard() {
      if (!atlasAdminToken) {
        setAdminDashboardStatus(t('Yönetici jetonunu Ayarlar bölümünden ekleyin.', 'Add the admin token in Settings to open this dashboard.'), true);
        return;
      }
      setAdminDashboardStatus(t('Sunucu bilgileri yükleniyor…', 'Loading server status…'));
      try {
        var data = await adminFetchJSON('/api/status', { cache: 'no-store' });
        serverStatusInfo = data || null;
        var put = function(id, value) {
          var el = document.getElementById(id);
          if (el) el.textContent = value === undefined || value === null || value === '' ? '—' : String(value);
        };
        put('adminKpiVersion', data.version ? 'v' + String(data.version).replace(/^v/i, '') : '—');
        put('adminKpiChannels', data.live_channels_count);
        put('adminKpiRadio', data.radio_stations_count);
        put('adminKpiMedia', data.local_media_count);
        put('adminKpiProviders', data.providers_count);
        var details = [];
        if (data.tls_enabled) details.push('HTTPS/TLS');
        if (data.multi_user) details.push(t('Çok kullanıcılı', 'Multi-user'));
        try {
          var epgData = await adminFetchJSON('/api/live/epg/status', { cache: 'no-store' });
          var epg = epgData.epg || {};
          put('adminKpiEpg', epg.channels_matched || 0);
          if (epg.last_updated) details.push(t('EPG güncellendi: ', 'EPG updated: ') + new Date(epg.last_updated * 1000).toLocaleString());
        } catch (epgError) {
          put('adminKpiEpg', '—');
          details.push(t('EPG durumu alınamadı', 'EPG status unavailable'));
        }
        try {
          var healthData = await adminFetchJSON('/api/live/health', { cache: 'no-store' });
          var health = healthData.summary || {};
          if (health.running) details.push(t('Akış kontrolü sürüyor', 'Stream check running'));
          else if (health.finished_at || health.started_at) details.push(t('Son akış kontrolü: ', 'Last stream check: ') + new Date((health.finished_at || health.started_at) * 1000).toLocaleString());
        } catch (healthError) {}
        setAdminDashboardStatus(t('Yönetici jetonu bu tarayıcıda kayıtlı. Korunan işlemler, başlatıcı tarafından doğrulanır.', 'Admin token is saved in this browser. Protected actions are validated by the launcher.') + (details.length ? ' · ' + details.join(' · ') : ''));
      } catch (error) {
        setAdminDashboardStatus(t('Sunucu özeti alınamadı: ', 'Could not load server overview: ') + error.message, true);
      }
    }

    async function openAdminSources() {
      if (!atlasAdminToken) return;
      switchTab('live');
      await openExtraSourcesModal();
    }

    function openMediaAdmin(tab) {
      if (!atlasAdminToken) return;
      openMediaRadioModal(tab);
    }

    function openProviderAdmin() {
      if (!atlasAdminToken) return;
      switchTab('settings');
      setTimeout(function() {
        var heading = document.getElementById('providersHeading');
        if (heading) heading.scrollIntoView({ behavior: 'smooth', block: 'start' });
      }, 80);
    }

    async function adminRefreshEpg() {
      try {
        setAdminDashboardStatus(t('EPG yenileniyor…', 'Refreshing EPG…'));
        var data = await adminFetchJSON('/api/live/epg/refresh', { method: 'POST' });
        var epg = data.epg || {};
        setAdminDashboardStatus(t('EPG yenilendi: ', 'EPG refreshed: ') + (epg.channels_matched || 0) + t(' kanal eşleşti.', ' channels matched.'));
        await loadAdminDashboard();
      } catch (error) {
        setAdminDashboardStatus(t('EPG yenilenemedi: ', 'Could not refresh EPG: ') + error.message, true);
      }
    }

    async function adminReloadChannels() {
      try {
        setAdminDashboardStatus(t('Kanal listeleri yenileniyor…', 'Reloading channel lists…'));
        var data = await adminFetchJSON('/api/live/reload', { method: 'POST' });
        var count = data.stats && data.stats.total_channels;
        setAdminDashboardStatus(t('Kanal listeleri yenilendi.', 'Channel lists reloaded.') + (count !== undefined ? ' ' + count + t(' kanal.', ' channels.') : ''));
        await loadAdminDashboard();
      } catch (error) {
        setAdminDashboardStatus(t('Kanal listeleri yenilenemedi: ', 'Could not reload channels: ') + error.message, true);
      }
    }

    async function adminRunHealthCheck() {
      try {
        setAdminDashboardStatus(t('Akış sağlık kontrolü başlatılıyor…', 'Starting stream health check…'));
        var data = await adminFetchJSON('/api/live/health/check?force=1', { method: 'POST' });
        liveHealthSummary = data.summary || null;
        scheduleLiveHealthPoll();
        setAdminDashboardStatus(t('Akış sağlık kontrolü başlatıldı; tamamlanınca sonuçlar Canlı TV bölümünde görünür.', 'Stream health check started; results will appear in the Live TV section when complete.'));
      } catch (error) {
        setAdminDashboardStatus(t('Akış sağlık kontrolü başlatılamadı: ', 'Could not start stream health check: ') + error.message, true);
      }
    }

    async function adminDownloadBackup() {
      try {
        setAdminDashboardStatus(t('Yedek hazırlanıyor…', 'Preparing backup…'));
        var response = await fetch('/api/backup?download=1', { headers: authHeaders(), cache: 'no-store' });
        if (!response.ok) {
          var errorData = await response.json().catch(function() { return {}; });
          throw new Error(errorData.error || ('HTTP ' + response.status));
        }
        var blob = await response.blob();
        var disposition = response.headers.get('Content-Disposition') || '';
        var match = disposition.match(/filename="?([^";]+)"?/i);
        var filename = match ? match[1] : 'atlas-server-backup.json';
        var url = URL.createObjectURL(blob);
        var link = document.createElement('a');
        link.href = url;
        link.download = filename;
        document.body.appendChild(link);
        link.click();
        link.remove();
        setTimeout(function() { URL.revokeObjectURL(url); }, 1000);
        setAdminDashboardStatus(t('Yedek indirildi.', 'Backup downloaded.'));
      } catch (error) {
        setAdminDashboardStatus(t('Yedek indirilemedi: ', 'Could not download backup: ') + error.message, true);
      }
    }

    async function loadMovieOfTheNightApiKeyStatus() {
      var status = document.getElementById('settingsMovieOfTheNightApiKeyState');
      if (!status) return;
      var input = document.getElementById('settingsMovieOfTheNightApiKeyInput');
      try {
        var response = await fetch('/api/settings/movieofthenight-key', { headers: authHeaders() });
        if (!response.ok) throw new Error('status ' + response.status);
        var data = await response.json();
        status.textContent = data.configured
          ? t('Anahtar sunucuda kayıtlı; güvenlik için gösterilmez.', 'Key is stored on the server and hidden for safety.')
          : t('API anahtarı henüz ayarlanmamış.', 'API key is not configured yet.');
        if (input) input.placeholder = data.configured ? t('Yeni anahtar girerek değiştirin', 'Enter a new key to replace') : 'API key';
      } catch (e) {
        status.textContent = t('API anahtarı durumu okunamadı.', 'Could not read the API key status.');
      }
    }

    async function saveMovieOfTheNightApiKey(inputID) {
      var input = document.getElementById(inputID || 'settingsMovieOfTheNightApiKeyInput');
      var apiKey = input ? input.value.trim() : '';
      if (!apiKey) {
        showToast(t('Önce API anahtarını girin.', 'Enter an API key first.'), 'warn');
        return;
      }
      try {
        var headers = authHeaders();
        headers['Content-Type'] = 'application/json';
        var response = await fetch('/api/settings/movieofthenight-key', {
          method: 'PUT',
          headers: headers,
          body: JSON.stringify({ api_key: apiKey })
        });
        if (!response.ok) throw new Error('status ' + response.status);
        var field = document.getElementById('settingsMovieOfTheNightApiKeyInput');
        if (field) field.value = '';
        await loadMovieOfTheNightApiKeyStatus();
        showToast(t('API anahtarı sunucuya kaydedildi.', 'API key saved on the server.'), 'check');
      } catch (e) {
        showToast(t('API anahtarı kaydedilemedi. Yönetici erişimini kontrol edin.', 'Could not save the API key. Check admin access.'), 'error');
      }
    }

    async function clearMovieOfTheNightApiKey() {
      try {
        var response = await fetch('/api/settings/movieofthenight-key', { method: 'DELETE', headers: authHeaders() });
        if (!response.ok) throw new Error('status ' + response.status);
        var field = document.getElementById('settingsMovieOfTheNightApiKeyInput');
        if (field) field.value = '';
        await loadMovieOfTheNightApiKeyStatus();
        showToast(t('API anahtarı silindi.', 'API key cleared.'), 'check');
      } catch (e) {
        showToast(t('API anahtarı silinemedi. Yönetici erişimini kontrol edin.', 'Could not clear the API key. Check admin access.'), 'error');
      }
    }

    // Full-page Media & Radio Tab + Persistent Docked Audio Mini-Player
    var mrActiveSubTab = 'radio';
    var mrRadioStations = [];
    var mrRadioCatalog = null;
    var mrRadioDirectoryResults = [];
    var mrActiveRadioGenre = 'all';
    var mrLocalMediaItems = [];
    var mrActiveMediaKind = 'all';
    var mrActiveHls = null;
    var mpQueue = [];
    var mpQueueIndex = -1;
    var mpCurrentTrack = null;
    var mpLastVolume = 1;

    function escapeHtmlAtlas(s) {
      return String(s || '')
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;');
    }

    function formatBytesAtlas(n) {
      if (!n || n < 1024) return (n || 0) + ' B';
      if (n < 1048576) return (n / 1024).toFixed(1) + ' KB';
      if (n < 1073741824) return (n / 1048576).toFixed(1) + ' MB';
      return (n / 1073741824).toFixed(2) + ' GB';
    }

    function formatTimeSec(sec) {
      if (!isFinite(sec) || sec < 0) return '0:00';
      var s = Math.floor(sec);
      var m = Math.floor(s / 60);
      var r = s % 60;
      return m + ':' + String(r).padStart(2, '0');
    }

    // ── Music: search YouTube, play it through this server ──
    // The player talks only to /api/music/*, so the same endpoints serve the
    // Android client and any external player that speaks HTTP.
    var musicCurrentId = null;

    function musicSetStatus(msg, isError) {
      var el = document.getElementById('musicStatus');
      if (!el) return;
      if (!msg) { el.style.display = 'none'; el.textContent = ''; return; }
      el.style.display = 'block';
      el.textContent = msg;
      el.style.color = isError ? '#ff8a80' : '';
    }

    function musicFmtDuration(sec) {
      sec = Math.max(0, parseInt(sec || 0, 10));
      var m = Math.floor(sec / 60), s = sec % 60;
      return m + ':' + (s < 10 ? '0' : '') + s;
    }

    function musicEsc(v) {
      return String(v == null ? '' : v)
        .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    function musicSearch() {
      var input = document.getElementById('musicQuery');
      var q = (input && input.value || '').trim();
      if (!q) { musicSetStatus(t('Bir şey yazın.', 'Type something to search.'), true); return; }
      var btn = document.getElementById('musicSearchBtn');
      if (btn) btn.disabled = true;
      musicSetStatus(t('Aranıyor…', 'Searching…'));

      fetch('/api/music/search?q=' + encodeURIComponent(q) + '&limit=12',
            { headers: authHeaders() })
        .then(function (r) { return r.json(); })
        .then(function (data) {
          if (!data || data.status !== 'ok') {
            musicSetStatus((data && data.error) || t('Arama başarısız.', 'Search failed.'), true);
            return;
          }
          musicRenderResults(data.results || []);
          musicSetStatus(data.results && data.results.length ? '' : t('Sonuç bulunamadı.', 'No results.'), !data.results || !data.results.length);
        })
        .catch(function () { musicSetStatus(t('Ağ hatası.', 'Network error.'), true); })
        .then(function () { if (btn) btn.disabled = false; });
    }

    function musicRenderResults(results) {
      var box = document.getElementById('musicResults');
      if (!box) return;
      if (!results.length) { box.innerHTML = ''; return; }
      box.innerHTML = results.map(function (r) {
        var sub = [r.author, musicFmtDuration(r.duration_seconds)].filter(Boolean).join(' · ');
        return '<div style="display:flex;align-items:center;gap:10px;padding:8px;border-radius:10px;background:var(--md-sys-color-surface-container-high);">' +
          '<img src="' + musicEsc(r.thumbnail) + '" alt="" loading="lazy" style="width:44px;height:44px;border-radius:6px;object-fit:cover;background:#222;">' +
          '<div style="min-width:0;flex:1;">' +
            '<div style="font-size:12.5px;font-weight:600;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">' + musicEsc(r.title || '(başlıksız)') + '</div>' +
            '<div style="font-size:11px;opacity:0.68;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">' + musicEsc(sub) + '</div>' +
          '</div>' +
          '<button class="m3-pill-btn primary m3-ripple-container" onclick="musicPlay(' + "'" + musicEsc(r.video_id) + "'" + ')">' +
            '<span>' + t('Çal', 'Play') + '</span>' +
          '</button>' +
        '</div>';
      }).join('');
    }

    function musicPlay(videoId) {
      if (!videoId) return;
      var audio = document.getElementById('musicAudio');
      var bar = document.getElementById('musicPlayerBar');
      musicSetStatus(t('Hazırlanıyor…', 'Preparing…'));
      // The stream endpoint resolves on first byte, so point the element at it
      // directly: no extra round trip and seeking works via Range.
      var src = '/api/music/stream/' + encodeURIComponent(videoId);
      audio.src = src;
      audio.load();

      fetch('/api/music/resolve?id=' + encodeURIComponent(videoId), { headers: authHeaders() })
        .then(function (r) { return r.json(); })
        .then(function (data) {
          if (!data || data.status !== 'ok') {
            musicSetStatus((data && data.error) || t('Bu şarkı çalınamadı.', 'Could not play this track.'), true);
            return;
          }
          var track = data.track || {};
          musicCurrentId = track.video_id || videoId;
          if (bar) bar.style.display = 'flex';
          var art = document.getElementById('musicArt');
          if (art && track.thumbnail) art.src = track.thumbnail;
          var ti = document.getElementById('musicTitle');
          if (ti) ti.textContent = track.title || '';
          var au = document.getElementById('musicAuthor');
          if (au) au.textContent = [track.author, track.codec, (track.bitrate ? Math.round(track.bitrate / 1000) + ' kbps' : '')]
            .filter(Boolean).join(' · ');
          musicSetStatus('');
          if (typeof setMiniPlayer === 'function') { /* radio mini-player stays independent */ }
        })
        .catch(function () { musicSetStatus(t('Ağ hatası.', 'Network error.'), true); });

      audio.play().catch(function () {
        musicSetStatus(t('Oynatma başlamadı — tekrar deneyin.', 'Playback did not start — try again.'), true);
      });
    }

    // Backwards-compatible wrapper used by overview KPI cards
    function openMediaRadioModal(tab) {
      mrActiveSubTab = (tab === 'media') ? 'media' : 'radio';
      switchTab('media');
      switchMediaRadioTab(mrActiveSubTab);
    }

    function switchMediaRadioTab(tab) {
      mrActiveSubTab = (tab === 'media') ? 'media' : 'radio';
      var isRadio = mrActiveSubTab === 'radio';
      var rPane = document.getElementById('mrPaneRadio');
      var mPane = document.getElementById('mrPaneMedia');
      var rBtn = document.getElementById('mrTabRadio');
      var mBtn = document.getElementById('mrTabMedia');
      if (rPane) rPane.style.display = isRadio ? '' : 'none';
      if (mPane) mPane.style.display = isRadio ? 'none' : '';
      if (rBtn) rBtn.classList.toggle('active', isRadio);
      if (mBtn) mBtn.classList.toggle('active', !isRadio);
      if (isRadio) loadWebRadioStations();
      else loadWebLocalMedia();
      if (currentTab === 'media') updateContextSearchDock();
    }

    function closeLocalVideoStage() {
      var st = document.getElementById('mrVideoStage');
      var v = document.getElementById('mrVideoEl');
      if (v) { v.pause(); v.removeAttribute('src'); v.load(); }
      if (st) st.classList.remove('open');
    }

    function updateMiniPlayerUI() {
      var a = document.getElementById('mrAudioEl');
      var mp = document.getElementById('atlasMiniPlayer');
      var toggleBtn = document.getElementById('mpToggleBtn');
      var eq = document.getElementById('mpEq');
      var artIco = document.getElementById('mpArtIcon');
      var prevBtn = document.getElementById('mpPrevBtn');
      var nextBtn = document.getElementById('mpNextBtn');
      if (!mp || !a) return;
      var playing = !!mpCurrentTrack && !a.paused && !a.ended;
      if (toggleBtn) toggleBtn.innerHTML = atlasIcon(playing ? 'pause' : 'play', 18);
      if (eq) eq.style.display = playing ? 'inline-flex' : 'none';
      if (artIco) {
        artIco.style.display = playing ? 'none' : 'inline-flex';
        artIco.innerHTML = atlasIcon(mpCurrentTrack && mpCurrentTrack.isLive ? 'radio' : 'music', 20);
      }
      var hasQueue = mpQueue.length > 1;
      if (prevBtn) prevBtn.disabled = !hasQueue;
      if (nextBtn) nextBtn.disabled = !hasQueue;
      if (currentTab === 'media') {
        renderWebRadioList();
        renderWebLocalMediaList();
      }
    }

    function stopMediaRadioPlayer() {
      if (mrActiveHls) {
        try { mrActiveHls.destroy(); } catch (e) {}
        mrActiveHls = null;
      }
      var a = document.getElementById('mrAudioEl');
      if (a) { a.pause(); a.removeAttribute('src'); a.load(); }
      mpCurrentTrack = null;
      mpQueue = [];
      mpQueueIndex = -1;
      var mp = document.getElementById('atlasMiniPlayer');
      if (mp) mp.classList.remove('open');
      document.body.classList.remove('has-mini-player');
      closeLocalVideoStage();
      if (currentTab === 'media') {
        renderWebRadioList();
        renderWebLocalMediaList();
      }
    }

    function startAudioTrack(track, queue, idx) {
      closeLocalVideoStage();
      if (mrActiveHls) {
        try { mrActiveHls.destroy(); } catch (e) {}
        mrActiveHls = null;
      }
      var a = document.getElementById('mrAudioEl');
      var mp = document.getElementById('atlasMiniPlayer');
      if (!a || !mp) return;

      mpCurrentTrack = track;
      mpQueue = Array.isArray(queue) && queue.length ? queue : [track];
      mpQueueIndex = (typeof idx === 'number' && idx >= 0) ? idx : 0;

      var tEl = document.getElementById('mpTitle');
      var sEl = document.getElementById('mpSub');
      var liveB = document.getElementById('mpLiveBadge');
      var curEl = document.getElementById('mpCurTime');
      var durEl = document.getElementById('mpDurTime');
      var seek = document.getElementById('mpSeekBar');
      if (tEl) tEl.textContent = track.title || 'Atlas Audio';
      if (sEl) sEl.textContent = track.sub || (track.isLive ? t('İnternet Radyosu', 'Internet Radio') : t('Yerel Ses', 'Local Audio'));
      if (liveB) liveB.style.display = track.isLive ? 'inline-flex' : 'none';
      if (curEl) curEl.style.display = track.isLive ? 'none' : '';
      if (durEl) durEl.style.display = track.isLive ? 'none' : '';
      if (seek) { seek.style.display = track.isLive ? 'none' : ''; seek.value = 0; }

      mp.classList.add('open');
      document.body.classList.add('has-mini-player');

      var isHls = /\.m3u8(\?|$)/i.test(track.url);
      if (isHls && typeof Hls !== 'undefined' && Hls.isSupported() && !a.canPlayType('application/vnd.apple.mpegurl')) {
        mrActiveHls = new Hls();
        mrActiveHls.loadSource(track.url);
        mrActiveHls.attachMedia(a);
        mrActiveHls.on(Hls.Events.MANIFEST_PARSED, function() { a.play().catch(function() {}); });
      } else {
        a.src = track.url;
        a.play().catch(function() {});
      }

      if ('mediaSession' in navigator) {
        try {
          navigator.mediaSession.metadata = new MediaMetadata({
            title: track.title || 'Atlas',
            artist: track.sub || 'Atlas Server',
            artwork: [{ src: '/assets/logo.png', sizes: '192x192', type: 'image/png' }]
          });
          navigator.mediaSession.setActionHandler('play', function() { a.play().catch(function() {}); });
          navigator.mediaSession.setActionHandler('pause', function() { a.pause(); });
          navigator.mediaSession.setActionHandler('previoustrack', function() { stepAudioQueue(-1); });
          navigator.mediaSession.setActionHandler('nexttrack', function() { stepAudioQueue(1); });
        } catch (e) {}
      }
      updateMiniPlayerUI();
    }

    function playMediaRadioItem(title, url, kind, sub, isLive) {
      if (kind === 'video') {
        var a = document.getElementById('mrAudioEl');
        if (a && !a.paused) a.pause();
        var st = document.getElementById('mrVideoStage');
        var v = document.getElementById('mrVideoEl');
        var lbl = document.getElementById('mrVideoTitle');
        if (lbl) lbl.textContent = title || 'Video';
        if (st) st.classList.add('open');
        if (v) {
          v.dataset.atlasPreviewSource = url;
          v.dataset.atlasPreviewFormat = /\.m3u8(?:[?#]|$)/i.test(url) ? 'hls' : 'direct';
          delete v.dataset.atlasLive;
          v.src = url;
          v.play().catch(function() {});
        }
        if (st && st.scrollIntoView) st.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
        return;
      }
      startAudioTrack({ id: url, title: title, url: url, sub: sub || '', isLive: !!isLive }, null, 0);
    }

    function playRadioStationById(id) {
      var enabled = mrRadioStations.filter(function(s) { return s.enabled || s.id === id; });
      var queue = enabled.map(function(s) {
        return {
          id: s.id,
          title: s.name,
          url: s.url,
          sub: [s.genre, s.country].filter(Boolean).join(' · ') || t('İnternet Radyosu', 'Internet Radio'),
          isLive: true
        };
      });
      var idx = queue.findIndex(function(q) { return q.id === id; });
      if (idx < 0) return;
      if (mpCurrentTrack && mpCurrentTrack.id === id) {
        toggleAudioPlayPause();
        return;
      }
      startAudioTrack(queue[idx], queue, idx);
    }

    function playLocalMediaById(id) {
      var item = mrLocalMediaItems.find(function(x) { return x.id === id; });
      if (!item) return;
      var url = item.url || ('/media/file/' + encodeURIComponent(item.id));
      if (item.kind === 'video') {
        playMediaRadioItem(item.name, url, 'video', item.folder || 'Local', false);
        return;
      }
      var audioItems = mrLocalMediaItems.filter(function(x) { return x.kind !== 'video'; });
      var queue = audioItems.map(function(x) {
        return {
          id: x.id,
          title: x.name,
          url: x.url || ('/media/file/' + encodeURIComponent(x.id)),
          sub: (x.folder || 'Local') + ' · ' + formatBytesAtlas(x.size_bytes),
          isLive: false
        };
      });
      var idx = queue.findIndex(function(q) { return q.id === id; });
      if (idx < 0) return;
      if (mpCurrentTrack && mpCurrentTrack.id === id) {
        toggleAudioPlayPause();
        return;
      }
      startAudioTrack(queue[idx], queue, idx);
    }

    function toggleAudioPlayPause() {
      var a = document.getElementById('mrAudioEl');
      if (!a || !mpCurrentTrack) return;
      if (a.paused) a.play().catch(function() {});
      else a.pause();
    }

    function stepAudioQueue(delta) {
      if (!mpQueue.length) return;
      var nextIdx = (mpQueueIndex + delta + mpQueue.length) % mpQueue.length;
      startAudioTrack(mpQueue[nextIdx], mpQueue, nextIdx);
    }

    function seekAudioBar(val) {
      var a = document.getElementById('mrAudioEl');
      if (!a || !isFinite(a.duration) || a.duration <= 0) return;
      a.currentTime = (Number(val) / 100) * a.duration;
    }

    function setAudioVolume(val) {
      var a = document.getElementById('mrAudioEl');
      var mb = document.getElementById('mpMuteBtn');
      var v = Math.max(0, Math.min(1, Number(val)));
      if (a) { a.volume = v; a.muted = (v === 0); }
      if (v > 0) mpLastVolume = v;
      if (mb) mb.innerHTML = atlasIcon(v === 0 ? 'volumeOff' : 'volume', 17);
    }

    function toggleAudioMute() {
      var a = document.getElementById('mrAudioEl');
      var vb = document.getElementById('mpVolBar');
      if (!a) return;
      if (a.muted || a.volume === 0) {
        var restore = mpLastVolume || 1;
        setAudioVolume(restore);
        if (vb) vb.value = String(restore);
      } else {
        mpLastVolume = a.volume || 1;
        setAudioVolume(0);
        if (vb) vb.value = '0';
      }
    }

    (function bindMiniPlayerAudioEvents() {
      var a = document.getElementById('mrAudioEl');
      if (!a) return;
      a.addEventListener('play', updateMiniPlayerUI);
      a.addEventListener('pause', updateMiniPlayerUI);
      a.addEventListener('timeupdate', function() {
        if (!mpCurrentTrack || mpCurrentTrack.isLive) return;
        var cur = document.getElementById('mpCurTime');
        var dur = document.getElementById('mpDurTime');
        var seek = document.getElementById('mpSeekBar');
        if (cur) cur.textContent = formatTimeSec(a.currentTime);
        if (dur) dur.textContent = formatTimeSec(a.duration);
        if (seek && isFinite(a.duration) && a.duration > 0) {
          seek.value = String(Math.round((a.currentTime / a.duration) * 100));
        }
      });
      a.addEventListener('ended', function() {
        if (mpCurrentTrack && !mpCurrentTrack.isLive && mpQueue.length > 1) {
          stepAudioQueue(1);
        } else {
          updateMiniPlayerUI();
        }
      });
    })();

    function renderRadioGenreChips() {
      var wrap = document.getElementById('mrRadioGenreChips');
      if (!wrap) return;
      var genres = {};
      var order = [];
      mrRadioStations.forEach(function(st) {
        var g = (st.genre || '').trim();
        if (!g) return;
        if (!genres[g]) { genres[g] = 0; order.push(g); }
        genres[g]++;
      });
      if (order.length <= 1) { wrap.innerHTML = ''; return; }
      var html = '<button class="m3-filter-chip ' + (mrActiveRadioGenre === 'all' ? 'active' : '') + '" onclick="setRadioGenre(\'all\')"><span>' + t('Tümü', 'All') + ' (' + mrRadioStations.length + ')</span></button>';
      order.sort(function(a,b) { return a.localeCompare(b, undefined, { sensitivity: 'base' }); }).forEach(function(g) {
        html += '<button class="m3-filter-chip ' + (mrActiveRadioGenre === g ? 'active' : '') + '" onclick="setRadioGenre(\'' + escapeHtmlAtlas(g).replace(/'/g, "\\'") + '\')"><span>' + escapeHtmlAtlas(g) + ' (' + genres[g] + ')</span></button>';
      });
      wrap.innerHTML = html;
    }

    function setRadioGenre(g) {
      mrActiveRadioGenre = g;
      renderRadioGenreChips();
      renderWebRadioList();
    }

    function renderWebRadioList() {
      var listEl = document.getElementById('mrRadioList');
      if (!listEl) return;
      var q = ((document.getElementById('mrRadioSearch') && document.getElementById('mrRadioSearch').value) || '').trim().toLowerCase();
      var list = mrRadioStations.filter(function(st) {
        if (mrActiveRadioGenre !== 'all' && (st.genre || '').trim() !== mrActiveRadioGenre) return false;
        if (q) {
          var hay = ((st.name || '') + ' ' + (st.genre || '') + ' ' + (st.country || '')).toLowerCase();
          if (hay.indexOf(q) < 0) return false;
        }
        return true;
      });
      if (!list.length) {
        listEl.innerHTML = '<div class="m3-empty-state" style="grid-column:1/-1; padding:32px;">' + atlasIcon('radio', 30, 'opacity:0.45;') + '<div>' + t('Eşleşen radyo istasyonu yok.', 'No matching radio stations.') + '</div></div>';
        return;
      }
      var a = document.getElementById('mrAudioEl');
      listEl.innerHTML = list.map(function(st) {
        var isActive = mpCurrentTrack && mpCurrentTrack.id === st.id;
        var isPlaying = isActive && a && !a.paused;
        var badge = st.country ? (' <span style="opacity:0.65;font-size:11px;font-weight:500;">· ' + escapeHtmlAtlas(st.country) + '</span>') : '';
        var delBtn = st.builtin ? '' : '<button class="m3-icon-btn" style="width:28px;height:28px;color:var(--md-sys-color-error);" onclick="deleteWebRadioStation(\'' + escapeHtmlAtlas(st.id) + '\')" title="' + t('Sil', 'Delete') + '">' + atlasIcon('trash', 14) + '</button>';
        return '<div class="atlas-radio-card' + (isActive ? ' playing' : '') + (st.enabled ? '' : ' disabled') + '">' +
          '<button class="atlas-play-circle" onclick="playRadioStationById(\'' + escapeHtmlAtlas(st.id) + '\')" title="' + (isPlaying ? t('Duraklat', 'Pause') : t('Oynat', 'Play')) + '">' +
            (isPlaying ? '<span class="atlas-eq"><i></i><i></i><i></i></span>' : atlasIcon('play', 18)) +
          '</button>' +
          '<div style="flex:1;min-width:0;">' +
            '<div style="font-size:13.5px;font-weight:700;color:var(--md-sys-color-on-surface);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">' + escapeHtmlAtlas(st.name) + badge + '</div>' +
            '<div style="font-size:11.5px;color:var(--md-sys-color-on-surface-variant);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;margin-top:2px;">' + escapeHtmlAtlas(st.genre || t('Canlı Radyo', 'Live Radio')) + '</div>' +
          '</div>' +
          '<button class="atlas-ap-chip' + (st.enabled ? ' active' : '') + '" style="flex:none;padding:4px 9px;font-size:10.5px;" onclick="toggleWebRadioStation(\'' + escapeHtmlAtlas(st.id) + '\',' + (!st.enabled) + ')">' + (st.enabled ? t('AÇIK', 'ON') : t('KAPALI', 'OFF')) + '</button>' +
          delBtn +
        '</div>';
      }).join('');
    }

    function renderWebRadioCatalogMeta() {
      var meta = document.getElementById('mrRadioCatalogMeta');
      var countryEl = document.getElementById('mrRadioCatalogCountry');
      var c = mrRadioCatalog || {};
      if (countryEl && !countryEl.dataset.touched && c.country) {
        countryEl.value = c.country;
      }
      if (!meta) return;
      var bits = [];
      if (c.country) bits.push(c.country);
      if (typeof c.count === 'number') bits.push(c.count + ' ' + t('istasyon', 'stations'));
      if (typeof c.age_seconds === 'number') {
        var mins = Math.round(c.age_seconds / 60);
        bits.push(mins < 60 ? (mins + 'm ' + t('önce', 'ago')) : (Math.round(mins / 60) + 'h ' + t('önce', 'ago')));
      }
      if (c.last_error) bits.push('! ' + c.last_error);
      meta.textContent = bits.join(' · ');
    }

    async function applyWebRadioCountry() {
      var el = document.getElementById('mrRadioCatalogCountry');
      var country = el ? el.value.trim().toUpperCase() : '';
      if (!country) return;
      showToast(t('Ülke güncelleniyor…', 'Updating country…'));
      var res = await fetch('/api/radio/country', {
        method: 'PUT',
        headers: authHeaders(),
        body: JSON.stringify({ country: country })
      });
      if (!res.ok) {
        showToast(t('Ülke güncellenemedi.', 'Could not update country.'), 'warn');
        return;
      }
      var data = await res.json();
      mrRadioDirectoryResults = [];
      renderWebRadioDirectoryResults();
      await loadWebRadioStations();
      if (data && data.catalog) { mrRadioCatalog = data.catalog; renderWebRadioCatalogMeta(); }
      showToast(t('Ülke: ', 'Country: ') + (data && data.country ? data.country : country), 'check');
    }

    async function refreshWebRadioCatalog() {
      showToast(t('Radyo kataloğu yenileniyor…', 'Refreshing radio catalog…'));
      var res = await fetch('/api/radio/catalog/refresh', {
        method: 'POST',
        headers: authHeaders()
      });
      var data = null;
      try { data = await res.json(); } catch (e) { data = null; }
      if (!res.ok) {
        showToast(t('Katalog yenilenemedi.', 'Catalog refresh failed.'), 'warn');
        if (data && data.catalog) { mrRadioCatalog = data.catalog; renderWebRadioCatalogMeta(); }
        return;
      }
      mrRadioCatalog = data ? data.catalog : null;
      await loadWebRadioStations();
      if (mrRadioCatalog) renderWebRadioCatalogMeta();
      showToast(t('Katalog yenilendi: ', 'Catalog refreshed: ') + ((data && data.count) || 0), 'check');
    }

    function renderWebRadioDirectoryResults() {
      var listEl = document.getElementById('mrRadioDiscoverList');
      if (!listEl) return;
      if (!mrRadioDirectoryResults.length) { listEl.innerHTML = ''; return; }
      listEl.innerHTML = mrRadioDirectoryResults.map(function(st) {
        var meta = [st.genre, st.codec, st.bitrate ? (st.bitrate + ' kbps') : ''].filter(function(x) { return !!x; }).join(' · ');
        return '<div class="atlas-radio-card">' +
          '<div style="flex:1;min-width:0;">' +
            '<div style="font-size:13.5px;font-weight:700;color:var(--md-sys-color-on-surface);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">' + escapeHtmlAtlas(st.name) +
              (st.country ? ' <span style="opacity:0.65;font-size:11px;font-weight:500;">· ' + escapeHtmlAtlas(st.country) + '</span>' : '') +
            '</div>' +
            '<div style="font-size:11.5px;color:var(--md-sys-color-on-surface-variant);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;margin-top:2px;">' + escapeHtmlAtlas(meta) + '</div>' +
          '</div>' +
          '<button class="m3-pill-btn primary m3-ripple-container" style="flex:none;height:30px;padding:0 12px;font-size:11.5px;" onclick="importWebRadioStation(\'' + escapeHtmlAtlas(st.stationuuid) + '\')">' + t('Ekle', 'Add') + '</button>' +
        '</div>';
      }).join('');
    }

    async function searchWebRadioDirectory() {
      var qEl = document.getElementById('mrRadioDiscoverQuery');
      var cEl = document.getElementById('mrRadioDiscoverCountry');
      var q = qEl ? qEl.value.trim() : '';
      var country = cEl ? cEl.value.trim().toUpperCase() : '';
      if (!q && !country) {
        showToast(t('Aramak için bir tür veya ülke girin.', 'Enter a search term or country.'), 'warn');
        return;
      }
      var listEl = document.getElementById('mrRadioDiscoverList');
      if (listEl) listEl.innerHTML = renderLiveSkeletons(3);
      var params = new URLSearchParams();
      if (q) params.set('q', q);
      params.set('country', country || 'ALL');
      params.set('limit', '60');
      try {
        var res = await fetch('/api/radio/browse?' + params.toString(), { headers: authHeaders() });
        var data = await res.json();
        mrRadioDirectoryResults = (data && data.stations) ? data.stations : [];
        renderWebRadioDirectoryResults();
        if (!mrRadioDirectoryResults.length) {
          if (listEl) listEl.innerHTML = '<div class="m3-empty-state" style="grid-column:1/-1;padding:24px;">' + t('Eşleşen istasyon yok.', 'No stations matched.') + '</div>';
        }
      } catch (e) {
        if (listEl) listEl.innerHTML = '<div style="color:var(--md-sys-color-error);font-size:12.5px;padding:18px;">' + t('Dizin araması başarısız.', 'Directory search failed.') + '</div>';
      }
    }

    async function importWebRadioStation(uuid) {
      if (!uuid) return;
      var res = await fetch('/api/radio/import/' + encodeURIComponent(uuid), {
        method: 'POST',
        headers: authHeaders()
      });
      if (!res.ok) {
        showToast(t('İstasyon eklenemedi.', 'Could not add station.'), 'warn');
        return;
      }
      mrRadioDirectoryResults = mrRadioDirectoryResults.filter(function(st) { return st.stationuuid !== uuid; });
      renderWebRadioDirectoryResults();
      await loadWebRadioStations();
      showToast(t('İstasyon eklendi.', 'Station added.'), 'check');
    }

    async function loadWebRadioStations() {
      var listEl = document.getElementById('mrRadioList');
      if (!listEl) return;
      if (!mrRadioStations.length) listEl.innerHTML = renderLiveSkeletons(6);
      try {
        var res = await fetch('/api/radio', { headers: authHeaders() });
        var data = await res.json();
        mrRadioStations = (data && data.stations) ? data.stations : [];
        mrRadioCatalog = (data && data.catalog) ? data.catalog : mrRadioCatalog;
        renderWebRadioCatalogMeta();
        var cnt = document.getElementById('mrRadioCountBadge');
        if (cnt) cnt.textContent = String(mrRadioStations.length);
        var ovR = document.getElementById('ovRadioCount');
        if (ovR) ovR.textContent = String(mrRadioStations.length);
        renderRadioGenreChips();
        renderWebRadioList();
      } catch (e) {
        listEl.innerHTML = '<div style="color:var(--md-sys-color-error);font-size:12.5px;padding:18px;">' + t('Radyo istasyonları yüklenemedi.', 'Failed to load radio stations.') + '</div>';
      }
    }

    async function addWebRadioStation() {
      var nameEl = document.getElementById('mrRadioName');
      var urlEl = document.getElementById('mrRadioUrl');
      var genreEl = document.getElementById('mrRadioGenre');
      var name = nameEl ? nameEl.value.trim() : '';
      var url = urlEl ? urlEl.value.trim() : '';
      var genre = genreEl ? genreEl.value.trim() : '';
      if (!name || !url) {
        showToast(t('İstasyon adı ve akış adresi girin.', 'Enter a station name and stream URL.'), 'warn');
        return;
      }
      var res = await fetch('/api/radio', {
        method: 'POST',
        headers: authHeaders(),
        body: JSON.stringify({ name: name, url: url, genre: genre })
      });
      if (res.ok) {
        if (nameEl) nameEl.value = '';
        if (urlEl) urlEl.value = '';
        if (genreEl) genreEl.value = '';
        showToast(name + t(' eklendi', ' added'), 'check');
        loadWebRadioStations();
      } else {
        showToast(t('İstasyon eklenemedi.', 'Could not add station.'), 'warn');
      }
    }

    async function toggleWebRadioStation(id, enabled) {
      var res = await fetch('/api/radio/' + encodeURIComponent(id), {
        method: 'PUT',
        headers: authHeaders(),
        body: JSON.stringify({ enabled: !!enabled })
      });
      if (res.ok) loadWebRadioStations();
    }

    async function deleteWebRadioStation(id) {
      var res = await fetch('/api/radio/' + encodeURIComponent(id), {
        method: 'DELETE',
        headers: authHeaders()
      });
      if (res.ok) {
        showToast(t('İstasyon kaldırıldı', 'Station removed'), 'check');
        loadWebRadioStations();
      }
    }

    function setMediaKindFilter(kind, btn) {
      mrActiveMediaKind = kind;
      if (btn && btn.parentElement) {
        btn.parentElement.querySelectorAll('.m3-filter-chip').forEach(function(c) { c.classList.remove('active'); });
        btn.classList.add('active');
      }
      renderWebLocalMediaList();
    }

    function renderWebLocalMediaList() {
      var listEl = document.getElementById('mrMediaList');
      if (!listEl) return;
      var q = ((document.getElementById('mrMediaSearch') && document.getElementById('mrMediaSearch').value) || '').trim().toLowerCase();
      var sortBy = (document.getElementById('mrMediaSort') && document.getElementById('mrMediaSort').value) || 'name';
      var list = mrLocalMediaItems.filter(function(it) {
        if (mrActiveMediaKind !== 'all') {
          var isVid = it.kind === 'video';
          if (mrActiveMediaKind === 'video' && !isVid) return false;
          if (mrActiveMediaKind === 'audio' && isVid) return false;
        }
        if (q) {
          var hay = ((it.name || '') + ' ' + (it.folder || '')).toLowerCase();
          if (hay.indexOf(q) < 0) return false;
        }
        return true;
      }).slice();

      list.sort(function(a, b) {
        if (sortBy === 'size_desc') return (b.size_bytes || 0) - (a.size_bytes || 0);
        if (sortBy === 'size_asc') return (a.size_bytes || 0) - (b.size_bytes || 0);
        return String(a.name || '').localeCompare(String(b.name || ''));
      });

      if (!list.length) {
        listEl.innerHTML = '<div class="m3-empty-state" style="padding:36px;">' +
          atlasIcon('music', 32, 'opacity:0.45;') +
          '<div style="font-size:13px;">' +
            (mrLocalMediaItems.length
              ? t('Eşleşen dosya bulunamadı.', 'No matching files.')
              : t('Henüz yerel medya dosyası yok. Yukarıya MP3, FLAC, MP4 veya MKV sürükleyip bırakın.', 'No local media files yet. Drag and drop MP3, FLAC, MP4, or MKV files above.')) +
          '</div></div>';
        return;
      }
      var audioEl = document.getElementById('mrAudioEl');
      listEl.innerHTML = list.map(function(it) {
        var isVid = it.kind === 'video';
        var isActive = !isVid && mpCurrentTrack && mpCurrentTrack.id === it.id;
        var isPlaying = isActive && audioEl && !audioEl.paused;
        var fileUrl = it.url || ('/media/file/' + encodeURIComponent(it.id));
        var delBtn = it.deletable
          ? '<button class="m3-icon-btn" style="width:30px;height:30px;color:var(--md-sys-color-error);" onclick="deleteWebLocalMedia(\'' + escapeHtmlAtlas(it.id) + '\')" title="' + t('Sil', 'Delete') + '">' + atlasIcon('trash', 15) + '</button>'
          : '';
        return '<div class="atlas-media-row' + (isActive ? ' playing' : '') + '">' +
          '<button class="atlas-play-circle" style="width:36px;height:36px;" onclick="playLocalMediaById(\'' + escapeHtmlAtlas(it.id) + '\')" title="' + (isPlaying ? t('Duraklat', 'Pause') : t('Oynat', 'Play')) + '">' +
            (isPlaying ? '<span class="atlas-eq"><i></i><i></i><i></i></span>' : atlasIcon(isVid ? 'film' : 'play', 16)) +
          '</button>' +
          '<div style="flex:1;min-width:0;">' +
            '<div style="font-size:13.5px;font-weight:600;color:var(--md-sys-color-on-surface);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">' + escapeHtmlAtlas(it.name) + '</div>' +
            '<div style="font-size:11.5px;color:var(--md-sys-color-on-surface-variant);display:flex;align-items:center;gap:6px;margin-top:1px;">' +
              '<span>' + escapeHtmlAtlas(it.folder || 'Local') + '</span>' +
              '<span>•</span><span>' + formatBytesAtlas(it.size_bytes) + '</span>' +
              '<span>•</span><span style="text-transform:uppercase;font-size:10px;font-weight:700;">' + (isVid ? 'VIDEO' : t('SES', 'AUDIO')) + '</span>' +
            '</div>' +
          '</div>' +
          '<a class="m3-icon-btn" style="width:30px;height:30px;text-decoration:none;" href="' + escapeHtmlAtlas(fileUrl) + '" download title="' + t('İndir', 'Download') + '">' + atlasIcon('download', 16) + '</a>' +
          delBtn +
        '</div>';
      }).join('');
    }

    async function loadWebLocalMedia() {
      var listEl = document.getElementById('mrMediaList');
      var statsEl = document.getElementById('mrMediaStats');
      if (!listEl) return;
      try {
        var res = await fetch('/api/media', { headers: authHeaders() });
        var data = await res.json();
        mrLocalMediaItems = (data && data.items) ? data.items : [];
        var cnt = document.getElementById('mrMediaCountBadge');
        if (cnt) cnt.textContent = String(mrLocalMediaItems.length);
        var ovM = document.getElementById('ovMediaCount');
        if (ovM) ovM.textContent = String(mrLocalMediaItems.length);
        if (statsEl) {
          statsEl.textContent = (data.audio_count || 0) + ' ' + t('ses', 'audio') + ' · ' + (data.video_count || 0) + ' video · ' + formatBytesAtlas(data.total_bytes || 0);
        }
        renderWebLocalMediaList();
      } catch (e) {
        listEl.innerHTML = '<div style="color:var(--md-sys-color-error);font-size:12.5px;padding:18px;">' + t('Yerel medya yüklenemedi.', 'Failed to load local media.') + '</div>';
      }
    }

    function uploadSingleMediaXHR(file, onProgress) {
      return new Promise(function(resolve, reject) {
        var xhr = new XMLHttpRequest();
        xhr.open('POST', '/api/media/upload', true);
        if (authToken) xhr.setRequestHeader('Authorization', 'Bearer ' + authToken);
        if (atlasAdminToken) xhr.setRequestHeader('X-Atlas-Token', atlasAdminToken);
        xhr.upload.onprogress = function(ev) {
          if (ev.lengthComputable && onProgress) onProgress(ev.loaded, ev.total);
        };
        xhr.onload = function() {
          if (xhr.status >= 200 && xhr.status < 300) resolve(true);
          else reject(xhr.status);
        };
        xhr.onerror = function() { reject(0); };
        var fd = new FormData();
        fd.append('file', file);
        xhr.send(fd);
      });
    }

    async function uploadWebMediaFiles(fileList) {
      if (!fileList || !fileList.length) return;
      var files = Array.prototype.slice.call(fileList);
      var progWrap = document.getElementById('mrUploadProgress');
      var progBar = document.getElementById('mrUploadBar');
      var progLbl = document.getElementById('mrUploadLabel');
      var progPct = document.getElementById('mrUploadPct');
      if (progWrap) progWrap.classList.add('open');

      var okCount = 0;
      for (var i = 0; i < files.length; i++) {
        var f = files[i];
        if (progLbl) progLbl.textContent = t('Yükleniyor', 'Uploading') + ' (' + (i + 1) + '/' + files.length + '): ' + f.name;
        if (progBar) progBar.style.width = '0%';
        if (progPct) progPct.textContent = '0%';
        try {
          await uploadSingleMediaXHR(f, function(loaded, total) {
            var p = Math.round((loaded / total) * 100);
            if (progBar) progBar.style.width = p + '%';
            if (progPct) progPct.textContent = p + '%';
          });
          okCount++;
        } catch (status) {
          if (status === 403) {
            showToast(t('Yönetici API anahtarı gerekli (X-Atlas-Token).', 'Admin API token required (X-Atlas-Token).'), 'lock');
            break;
          }
          showToast(f.name + t(' yüklenemedi.', ' failed to upload.'), 'warn');
        }
      }
      var inp = document.getElementById('mrUploadInput');
      if (inp) inp.value = '';
      setTimeout(function() { if (progWrap) progWrap.classList.remove('open'); }, 600);
      if (okCount > 0) {
        showToast(okCount + t(' dosya yüklendi!', ' file(s) uploaded!'), 'check');
      }
      loadWebLocalMedia();
    }

    (function bindMediaDropzone() {
      var dz = document.getElementById('mrDropzone');
      if (!dz) return;
      ['dragenter', 'dragover'].forEach(function(ev) {
        dz.addEventListener(ev, function(e) {
          e.preventDefault();
          e.stopPropagation();
          dz.classList.add('dragover');
        });
      });
      ['dragleave', 'drop'].forEach(function(ev) {
        dz.addEventListener(ev, function(e) {
          e.preventDefault();
          e.stopPropagation();
          dz.classList.remove('dragover');
        });
      });
      dz.addEventListener('drop', function(e) {
        if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
          uploadWebMediaFiles(e.dataTransfer.files);
        }
      });
    })();

    async function deleteWebLocalMedia(id) {
      var res = await fetch('/api/media/' + encodeURIComponent(id), {
        method: 'DELETE',
        headers: authHeaders()
      });
      if (res.ok) {
        showToast(t('Dosya silindi', 'File deleted'), 'check');
        loadWebLocalMedia();
      }
    }

    atlasInstallCustomVideoControls();
    function atlasVisibleVideoForSpace() {
      var active = window.atlasActiveVideo;
      if (active && active.isConnected && active.dataset.atlasControls === '1' && active.getClientRects().length) return active;
      var visible = Array.prototype.filter.call(document.querySelectorAll('.atlas-custom-video-stage > video'), function(video) {
        return video.dataset.atlasControls === '1' && video.getClientRects().length > 0;
      });
      for (var i = 0; i < visible.length; i++) if (!visible[i].paused && !visible[i].ended) return visible[i];
      return visible.length === 1 ? visible[0] : null;
    }
    document.addEventListener('keydown', function(event) {
      if (event.key === 'Escape' && !document.getElementById('atlasCatalogPlayerPage').hidden) closeAtlasCatalogPlayer();
      else if (event.key === 'Escape' && !document.getElementById('atlasTitlePage').hidden) closeMediaDetail();
      if ((event.code !== 'Space' && event.key !== ' ') || event.defaultPrevented || event.repeat || event.altKey || event.ctrlKey || event.metaKey) return;
      var target = event.target;
      if (target && (target.isContentEditable || /^(INPUT|TEXTAREA|SELECT|BUTTON)$/.test(target.tagName))) return;
      var video = atlasVisibleVideoForSpace();
      if (!video) return;
      event.preventDefault();
      if (video.paused || video.ended) video.play().catch(function() {});
      else video.pause();
    });

    // Initial load sequence
    applyLocalCustomization();
    bindAtlasUIStatePersistence();
    renderWatchProgress();
    (async () => {
      updateAtlasAdminTokenUI();
      await loadServerStatus();
      await checkAuthMe();
      restoreAtlasUIState();
      atlasRestoringUIState = true;
      switchTab(currentTab);
      atlasRestoringUIState = false;
      await loadLibrary();
      if (searchInputEl && searchInputEl.value.trim()) {
        searchClearBtn.style.display = 'flex';
        await doSearch(searchInputEl.value.trim());
      } else {
        loadDiscoverHome();
      }
      var initialTitleRoute = location.hash.match(/^#title\/(movie|series|anime)\/(\d+)$/);
      if (initialTitleRoute) openMediaDetailById(initialTitleRoute[2], initialTitleRoute[1]);
      try {
        const res = await fetch('/api/providers');
        providerList = await res.json() || [];
        var ovP = document.getElementById('ovProvCount');
        if (ovP) ovP.textContent = String(providerList.length);
      } catch (e) {}
      try {
        var rEl = document.getElementById('ovRadioCount');
        if (rEl && rEl.textContent === '—') {
          var rRes = await fetch('/api/radio', { headers: authHeaders() });
          if (rRes.ok) {
            var rData = await rRes.json();
            mrRadioStations = (rData && rData.stations) ? rData.stations : [];
            rEl.textContent = String(mrRadioStations.length);
            var rb = document.getElementById('mrRadioCountBadge');
            if (rb) rb.textContent = String(mrRadioStations.length);
          }
        }
      } catch (e) {}
      try {
        var mEl = document.getElementById('ovMediaCount');
        if (mEl && mEl.textContent === '—') {
          var mRes = await fetch('/api/media', { headers: authHeaders() });
          if (mRes.ok) {
            var mData = await mRes.json();
            mrLocalMediaItems = (mData && mData.items) ? mData.items : [];
            mEl.textContent = String(mrLocalMediaItems.length);
            var mb = document.getElementById('mrMediaCountBadge');
            if (mb) mb.textContent = String(mrLocalMediaItems.length);
          }
        }
      } catch (e) {}
      restoreAtlasTabScroll(currentTab);
    })();
  </script>
</body>
</html>`

const glassmorphismHTML = material3HTML
