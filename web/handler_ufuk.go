package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"anthology-dav/live"
	"anthology-dav/providers"
)

func (h *Handler) handleTMDBHome(w http.ResponseWriter, r *http.Request) {
	home, err := providers.GetTMDBHome(r.Context())
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(home)
}

func (h *Handler) handleTMDBDetails(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimSpace(r.URL.Query().Get("id"))
	tmdbID, err := strconv.Atoi(idStr)
	if err != nil || tmdbID <= 0 {
		http.Error(w, `{"error":"invalid id parameter"}`, http.StatusBadRequest)
		return
	}
	mediaType := strings.TrimSpace(r.URL.Query().Get("type"))
	if mediaType == "" {
		mediaType = "movie"
	}
	det, err := providers.GetTMDBDetails(r.Context(), mediaType, tmdbID)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(det)
}

func (h *Handler) handleTMDBSeason(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimSpace(r.URL.Query().Get("id"))
	seasonStr := strings.TrimSpace(r.URL.Query().Get("season"))
	tmdbID, err := strconv.Atoi(idStr)
	seasonNum, err2 := strconv.Atoi(seasonStr)
	if err != nil || err2 != nil || tmdbID <= 0 || seasonNum <= 0 {
		http.Error(w, `{"error":"invalid id or season parameter"}`, http.StatusBadRequest)
		return
	}
	eps, err := providers.GetTMDBSeasonEpisodes(r.Context(), tmdbID, seasonNum)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"tmdb_id":  tmdbID,
		"season":   seasonNum,
		"episodes": eps,
	})
}

func (h *Handler) handleTMDBDiscover(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	category := strings.TrimSpace(q.Get("category"))
	mediaType := strings.TrimSpace(q.Get("type"))
	genreID, _ := strconv.Atoi(strings.TrimSpace(q.Get("genre_id")))
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	if page <= 0 {
		page = 1
	}
	items := providers.DiscoverTMDBCatalog(r.Context(), category, mediaType, genreID, page)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"page":  page,
		"items": items,
	})
}

func (h *Handler) movieOfTheNightDataDir() string {
	if h.cfg == nil || strings.TrimSpace(h.cfg.LibraryPath) == "" {
		return ""
	}
	return filepath.Dir(h.cfg.LibraryPath)
}

func (h *Handler) handleMovieOfTheNightServices(w http.ResponseWriter, r *http.Request) {
	country := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("country")))
	if country == "" {
		country = "tr"
	}
	apiKey, err := providers.LoadMovieOfTheNightAPIKey(h.movieOfTheNightDataDir())
	if err != nil {
		http.Error(w, `{"error":"could not read API key settings"}`, http.StatusInternalServerError)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	items, err := providers.GetMovieOfTheNightServices(ctx, h.movieOfTheNightDataDir(), apiKey, country)
	if err != nil {
		status := movieOfTheNightErrorStatus(err)
		writeMovieOfTheNightError(w, status, err.Error())
		return
	}
	if err := providers.RefreshMovieOfTheNightChanges(ctx, h.movieOfTheNightDataDir(), apiKey, country); err != nil {
		log.Printf("[MovieOfTheNight] weekly changes refresh failed for %s: %v", country, err)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"country": country, "items": items})
}

func (h *Handler) handleMovieOfTheNightMovies(w http.ResponseWriter, r *http.Request) {
	country := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("country")))
	if country == "" {
		country = "tr"
	}
	apiKey, err := providers.LoadMovieOfTheNightAPIKey(h.movieOfTheNightDataDir())
	if err != nil {
		http.Error(w, `{"error":"could not read API key settings"}`, http.StatusInternalServerError)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	if err := providers.RefreshMovieOfTheNightChanges(ctx, h.movieOfTheNightDataDir(), apiKey, country); err != nil {
		log.Printf("[MovieOfTheNight] weekly changes refresh failed for %s: %v", country, err)
	}
	page, err := providers.SearchMovieOfTheNightMovies(ctx, h.movieOfTheNightDataDir(), apiKey, country, r.URL.Query().Get("catalog"), r.URL.Query().Get("cursor"))
	if err != nil {
		writeMovieOfTheNightError(w, movieOfTheNightErrorStatus(err), err.Error())
		return
	}
	_ = json.NewEncoder(w).Encode(page)
}

func movieOfTheNightErrorStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	message := err.Error()
	if strings.Contains(message, "invalid country") || strings.Contains(message, "invalid catalog") || strings.Contains(message, "cursor is too long") {
		return http.StatusBadRequest
	}
	if strings.Contains(message, "API key is not configured") {
		return http.StatusServiceUnavailable
	}
	return http.StatusBadGateway
}

func writeMovieOfTheNightError(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func (h *Handler) handleMovieOfTheNightKeyStatus(w http.ResponseWriter, r *http.Request) {
	key, err := providers.LoadMovieOfTheNightAPIKey(h.movieOfTheNightDataDir())
	if err != nil {
		http.Error(w, `{"error":"could not read API key settings"}`, http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]bool{"configured": key != ""})
}

func (h *Handler) handleMovieOfTheNightKeySave(w http.ResponseWriter, r *http.Request) {
	var body struct {
		APIKey string `json:"api_key"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024))
	if err := decoder.Decode(&body); err != nil {
		http.Error(w, `{"error":"invalid API key payload"}`, http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.APIKey) == "" || len(strings.TrimSpace(body.APIKey)) > 2048 {
		http.Error(w, `{"error":"API key must contain between 1 and 2048 bytes"}`, http.StatusBadRequest)
		return
	}
	if err := providers.SaveMovieOfTheNightAPIKey(h.movieOfTheNightDataDir(), body.APIKey); err != nil {
		http.Error(w, `{"error":"could not save API key"}`, http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]bool{"configured": true})
}

func (h *Handler) handleMovieOfTheNightKeyDelete(w http.ResponseWriter, r *http.Request) {
	if err := providers.DeleteMovieOfTheNightAPIKey(h.movieOfTheNightDataDir()); err != nil {
		http.Error(w, `{"error":"could not clear API key"}`, http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]bool{"configured": false})
}

func (h *Handler) handleTMDBPerson(w http.ResponseWriter, r *http.Request) {
	personID, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("id")))
	if err != nil || personID <= 0 {
		http.Error(w, `{"error":"invalid person id"}`, http.StatusBadRequest)
		return
	}
	items, err := providers.GetTMDBPersonCredits(r.Context(), personID)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"person_id": personID,
		"items":     items,
	})
}

func (h *Handler) handleLiveEPG(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	mode := strings.TrimSpace(r.URL.Query().Get("mode"))
	if mode == "guide" {
		limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
		if limit <= 0 {
			limit = 20
		}
		rows := live.GetAllSchedules(r.Context(), limit)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "ok",
			"count":    len(rows),
			"channels": rows,
		})
		return
	}
	if id != "" && mode == "schedule" {
		sched := live.GetChannelSchedule(r.Context(), id, 30)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "ok",
			"channel":  id,
			"schedule": sched,
		})
		return
	}
	items := live.GetEPGNowNext(r.Context(), id)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "ok",
		"count":  len(items),
		"items":  items,
	})
}

// HandleGuideXML serves /guide.xml.gz and /guide.xml for Kodi/TiviMate/Ufuk XMLTV consumers.
func (h *Handler) HandleGuideXML(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	gzBytes := live.GetGuideGzip(r.Context())
	if len(gzBytes) == 0 {
		http.Error(w, "EPG unavailable", http.StatusServiceUnavailable)
		return
	}
	if strings.HasSuffix(r.URL.Path, ".xml") {
		gr, err := gzip.NewReader(bytes.NewReader(gzBytes))
		if err != nil {
			http.Error(w, "EPG decode error", http.StatusInternalServerError)
			return
		}
		defer gr.Close()
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = io.Copy(w, gr)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `inline; filename="guide.xml.gz"`)
	_, _ = w.Write(gzBytes)
}
