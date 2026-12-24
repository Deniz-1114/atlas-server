package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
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

func (h *Handler) handleTMDBWatchProviders(w http.ResponseWriter, r *http.Request) {
	region := strings.TrimSpace(r.URL.Query().Get("region"))
	items, err := providers.GetTMDBWatchProviders(r.Context(), region)
	if err != nil {
		http.Error(w, `{"error":"watch providers unavailable"}`, http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"region": region, "items": items})
}

func (h *Handler) handleTMDBWatchProviderDiscover(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	providerID, err := strconv.Atoi(strings.TrimSpace(q.Get("provider_id")))
	if err != nil || providerID <= 0 {
		http.Error(w, `{"error":"invalid provider_id"}`, http.StatusBadRequest)
		return
	}
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	if page <= 0 {
		page = 1
	}
	region := strings.TrimSpace(q.Get("region"))
	items := providers.DiscoverTMDBMoviesByWatchProvider(r.Context(), providerID, page, region)
	_ = json.NewEncoder(w).Encode(map[string]any{"page": page, "region": region, "items": items})
}

func (h *Handler) handleProviderCatalog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	providerID := strings.TrimSpace(q.Get("id"))
	if providerID == "" {
		http.Error(w, `{"error":"missing provider id"}`, http.StatusBadRequest)
		return
	}
	provider, ok := providers.GetByID(providerID)
	if !ok {
		http.Error(w, `{"error":"unknown provider"}`, http.StatusNotFound)
		return
	}
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	if page <= 0 {
		page = 1
	}

	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	query := strings.TrimSpace(q.Get("q"))
	var (
		items []providers.MediaItem
		err   error
	)
	if query != "" {
		items, err = provider.Search(ctx, query)
	} else {
		items, err = provider.GetCatalog(ctx, page)
	}
	if err != nil {
		http.Error(w, `{"error":"provider catalog unavailable"}`, http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"provider_id": provider.ID(),
		"provider":    provider.Name(),
		"page":        page,
		"items":       items,
	})
}

func (h *Handler) handleProviderDetails(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	providerID := strings.TrimSpace(q.Get("provider_id"))
	mediaID := strings.TrimSpace(q.Get("id"))
	if providerID == "" || mediaID == "" {
		http.Error(w, `{"error":"missing provider_id or media id"}`, http.StatusBadRequest)
		return
	}
	provider, ok := providers.GetByID(providerID)
	if !ok {
		http.Error(w, `{"error":"unknown provider"}`, http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	detail, err := provider.GetDetails(ctx, mediaID)
	if err != nil {
		http.Error(w, `{"error":"provider title details unavailable"}`, http.StatusBadGateway)
		return
	}
	if detail == nil {
		http.Error(w, `{"error":"provider returned empty title details"}`, http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(detail)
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
