package web

// YouTube music API: search, resolve and stream ad-free audio.
//
// The endpoints are the contract for the Android client, so the shapes are
// deliberately flat and stable:
//
//	GET /api/music/search?q=<query>&limit=<n>
//	    -> {"status":"ok","query":"...","results":[ {...}, ... ]}
//	GET /api/music/resolve?q=<query> | ?id=<videoId>
//	    -> a single track object with a ready-to-play "stream_url"
//	GET /api/music/stream/<videoId>[.ext]   (+ /api/music/stream?q=...)
//	    -> the audio bytes, Range-capable, so the client can seek
//
// stream_url always points back at this server, never at googlevideo: the
// resolved URL needs a specific User-Agent and expires within hours, so
// handing it to a client directly produces silent failures on a TV box and
// broken links in a saved playlist.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"anthology-dav/providers"
)

const (
	// A resolved URL is only good for a few hours, so cache well under that.
	musicCacheTTL = 90 * time.Minute
	// The player asks for the same track repeatedly (load, seek, restart);
	// a small map keeps those off YouTube entirely.
	musicCacheMax = 64
	musicTimeout  = 25 * time.Second
)

type musicTrack struct {
	VideoID     string `json:"video_id"`
	Title       string `json:"title"`
	Author      string `json:"author"`
	Duration    int    `json:"duration_seconds"`
	Itag        int    `json:"itag"`
	Codec       string `json:"codec"`
	MimeType    string `json:"mime_type"`
	Bitrate     int    `json:"bitrate"`
	StreamURL   string `json:"stream_url"`
	Thumbnail   string `json:"thumbnail"`
	WebURL      string `json:"web_url"`
	ExpiresUnix int64  `json:"expires_at,omitempty"`
}

type musicCacheEntry struct {
	track   musicTrack
	source  *providers.YTAudioStream
	fetched time.Time
}

var (
	musicMu    sync.Mutex
	musicCache = make(map[string]musicCacheEntry, musicCacheMax)
)

// musicCacheGet returns a cached resolution and whether it is still fresh.
func musicCacheGet(videoID string) (musicCacheEntry, bool) {
	musicMu.Lock()
	defer musicMu.Unlock()
	e, ok := musicCache[videoID]
	if !ok {
		return musicCacheEntry{}, false
	}
	if time.Since(e.fetched) > musicCacheTTL {
		delete(musicCache, videoID)
		return musicCacheEntry{}, false
	}
	return e, true
}

func musicCachePut(videoID string, e musicCacheEntry) {
	// Stamp the entry here rather than trusting every caller to do it: an
	// unstamped entry reads as infinitely old and would be evicted at once,
	// which is a silent cache miss rather than an error.
	if e.fetched.IsZero() {
		e.fetched = time.Now()
	}
	musicMu.Lock()
	defer musicMu.Unlock()
	if len(musicCache) >= musicCacheMax {
		// Evict the oldest entry; the map is small so a scan is cheap.
		oldestKey, oldest := "", time.Now()
		for k, v := range musicCache {
			if v.fetched.Before(oldest) {
				oldestKey, oldest = k, v.fetched
			}
		}
		if oldestKey != "" {
			delete(musicCache, oldestKey)
		}
	}
	musicCache[videoID] = e
}

// ResetMusicCacheForTest empties the resolution cache.
func ResetMusicCacheForTest() {
	musicMu.Lock()
	defer musicMu.Unlock()
	musicCache = make(map[string]musicCacheEntry, musicCacheMax)
}

// musicThumb returns a predictable thumbnail URL for a video id.
func musicThumb(videoID string) string {
	if videoID == "" {
		return ""
	}
	return "https://i.ytimg.com/vi/" + videoID + "/mqdefault.jpg"
}

// trackFromStream builds the API object for a resolved stream.
func trackFromStream(s *providers.YTAudioStream, baseURL string) musicTrack {
	return musicTrack{
		VideoID:   s.VideoID,
		Title:     s.Title,
		Author:    s.Author,
		Duration:  s.LengthSeconds,
		Itag:      s.Itag,
		Codec:     s.Codec,
		MimeType:  s.MimeType,
		Bitrate:   s.Bitrate,
		StreamURL: baseURL + "/api/music/stream/" + s.VideoID,
		Thumbnail: musicThumb(s.VideoID),
		WebURL:    "https://www.youtube.com/watch?v=" + s.VideoID,
	}
}

// resolveMusic returns a resolved track, from cache when possible.
func (h *Handler) resolveMusic(ctx context.Context, videoID, baseURL string) (musicTrack, *providers.YTAudioStream, error) {
	ctx, cancel := context.WithTimeout(ctx, musicTimeout)
	defer cancel()

	if e, ok := musicCacheGet(videoID); ok {
		t := e.track
		// The stream_url is per-server, so rebuild it rather than trusting
		// a cached one that may name a different host.
		t.StreamURL = baseURL + "/api/music/stream/" + t.VideoID
		if t.Thumbnail == "" {
			t.Thumbnail = musicThumb(t.VideoID)
		}
		return t, e.source, nil
	}

	s, err := providers.ResolveYTAudio(ctx, videoID)
	if err != nil {
		return musicTrack{}, nil, err
	}
	t := trackFromStream(s, baseURL)
	musicCachePut(videoID, musicCacheEntry{track: t, source: s, fetched: time.Now()})
	return t, s, nil
}

// HandleMusicAPI routes /api/music/*.
func (h *Handler) HandleMusicAPI(w http.ResponseWriter, r *http.Request, path string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Cache-Control", "no-store")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSONError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	switch {
	case path == "/music/search":
		h.handleMusicSearch(w, r)
	case path == "/music/resolve":
		h.handleMusicResolve(w, r)
	case strings.HasPrefix(path, "/music/stream"):
		h.handleMusicStream(w, r, path)
	default:
		writeJSONError(w, "unknown music endpoint", http.StatusNotFound)
	}
}

func writeJSONError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "error", "error": msg})
}

func (h *Handler) handleMusicSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSONError(w, "missing q parameter", http.StatusBadRequest)
		return
	}
	limit := 12
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n <= 50 {
		limit = n
	}

	ctx, cancel := context.WithTimeout(r.Context(), musicTimeout)
	defer cancel()

	hits := providers.SearchYouTubeInnertube(ctx, q)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	// Only computed once there is something to link: a handler without a
	// config is still allowed to answer an empty search.
	base := ""
	if len(hits) > 0 {
		base = h.clientBaseURL(r)
	}
	results := make([]musicTrack, 0, len(hits))
	for _, hit := range hits {
		if hit.VideoID == "" {
			continue
		}
		results = append(results, musicTrack{
			VideoID:   hit.VideoID,
			Title:     hit.Title,
			Author:    hit.Channel,
			Duration:  hit.DurationSec,
			StreamURL: base + "/api/music/stream/" + hit.VideoID,
			Thumbnail: musicThumb(hit.VideoID),
			WebURL:    "https://www.youtube.com/watch?v=" + hit.VideoID,
		})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"query":   q,
		"total":   len(results),
		"results": results,
	})
}

func (h *Handler) handleMusicResolve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := strings.TrimSpace(q.Get("id"))
	base := func() string { return h.clientBaseURL(r) }

	// A search term is resolved through search so the client needs one call.
	if id == "" {
		query := strings.TrimSpace(q.Get("q"))
		if query == "" {
			writeJSONError(w, "missing id or q parameter", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), musicTimeout)
		hits := providers.SearchYouTubeInnertube(ctx, query)
		cancel()
		if len(hits) == 0 || hits[0].VideoID == "" {
			writeJSONError(w, "no match for query", http.StatusNotFound)
			return
		}
		id = hits[0].VideoID
	}

	track, _, err := h.resolveMusic(r.Context(), id, base())
	if err != nil {
		writeJSONError(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "track": track})
}

// handleMusicStream proxies the audio bytes. It is the endpoint the player
// and the Android client actually hit, so it must support Range (seeking)
// and must never redirect to googlevideo: that URL needs a specific
// User-Agent and expires.
func (h *Handler) handleMusicStream(w http.ResponseWriter, r *http.Request, path string) {
	id := strings.TrimSpace(strings.TrimPrefix(path, "/music/stream"))
	id = strings.TrimPrefix(id, "/")
	// Tolerate /stream/<id>.mp3 style suffixes so a client can hint the type.
	if dot := strings.LastIndexByte(id, '.'); dot > 0 {
		id = id[:dot]
	}
	if id == "" {
		id = strings.TrimSpace(r.URL.Query().Get("id"))
	}
	if id == "" {
		if query := strings.TrimSpace(r.URL.Query().Get("q")); query != "" {
			ctx, cancel := context.WithTimeout(r.Context(), musicTimeout)
			hits := providers.SearchYouTubeInnertube(ctx, query)
			cancel()
			if len(hits) > 0 {
				id = hits[0].VideoID
			}
		}
	}
	if id == "" {
		writeJSONError(w, "missing video id", http.StatusBadRequest)
		return
	}

	// Resolved after the id is known valid: a bad request must not need the
	// handler to be fully configured.
	base := h.clientBaseURL(r)
	track, src, err := h.resolveMusic(r.Context(), id, base)
	if err != nil {
		writeJSONError(w, err.Error(), http.StatusBadGateway)
		return
	}
	if src == nil || src.URL == "" {
		writeJSONError(w, "no audio url", http.StatusBadGateway)
		return
	}

	// Some players refuse a stream with no declared type; the upstream MIME
	// is the honest answer and includes the codec.
	if ct := strings.TrimSpace(src.MimeType); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Atlas-Source", "youtube")
	// A filename lets a client save the track with a sensible name instead of
	// the bare video id, and costs nothing.
	if name := musicFileName(track); name != "" {
		w.Header().Set("Content-Disposition", `inline; filename="`+name+`"`)
	}

	h.proxy.ServeProxyMediaURL(w, r, src.URL, src.Headers)
}

// musicFileName derives a safe download name from a track, e.g.
// "Artist - Title.webm". Anything that is not a word character is folded so a
// title can never inject a header or a path separator.
func musicFileName(t musicTrack) string {
	ext := ".webm"
	switch {
	case strings.Contains(strings.ToLower(t.MimeType), "audio/mp4"):
		ext = ".m4a"
	case strings.Contains(strings.ToLower(t.MimeType), "audio/mpeg"):
		ext = ".mp3"
	}
	name := strings.TrimSpace(t.Author + " - " + t.Title)
	if name == "" || name == "-" {
		name = t.VideoID
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			// Non-ASCII titles are common; keep them but drop quotes, slashes
			// and anything a header or filesystem would choke on.
			if r > 127 {
				b.WriteRune(r)
			}
		}
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" {
		cleaned = t.VideoID
	}
	if len(cleaned) > 120 {
		cleaned = cleaned[:120]
	}
	return cleaned + ext
}

// decodeHeaderB64 is kept for parity with the /proxy/media contract.
func decodeHeaderB64(s string) map[string]string {
	var m map[string]string
	if s == "" {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

// encodeHeaderB64 is the inverse, used when building proxy links.
func encodeHeaderB64(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// musicPreviewURL builds a /proxy/media link, useful for clients that prefer
// to do their own proxying through the existing generic endpoint.
func musicPreviewURL(base, rawURL string, headers map[string]string) string {
	if rawURL == "" {
		return ""
	}
	u := base + "/proxy/media?u=" + url.QueryEscape(base64.RawURLEncoding.EncodeToString([]byte(rawURL)))
	if h := encodeHeaderB64(headers); h != "" {
		u += "&h=" + url.QueryEscape(h)
	}
	return u
}
