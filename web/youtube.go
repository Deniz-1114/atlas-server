package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"anthology-dav/auth"
	"anthology-dav/providers"
	"anthology-dav/youtube"
)

type ytFeed struct {
	Entries []struct {
		VideoID   string    `xml:"videoId"`
		ChannelID string    `xml:"channelId"`
		Title     string    `xml:"title"`
		Published time.Time `xml:"published"`
		Author    struct {
			Name string `xml:"name"`
		} `xml:"author"`
	} `xml:"entry"`
}

func (h *Handler) youtubeUserKey(r *http.Request) (string, error) {
	if h.cfg != nil && h.cfg.MultiUser {
		u := auth.ExtractWebUser(r)
		if u == nil {
			return "", errors.New("sign in to Atlas to use your private YouTube library")
		}
		return strconv.FormatInt(u.ID, 10), nil
	}
	return "local", nil
}

func (h *Handler) youtubeStore() (*youtube.Store, error) {
	h.ytMu.Lock()
	defer h.ytMu.Unlock()
	if h.ytStore != nil {
		return h.ytStore, nil
	}
	if h.ytErr != nil {
		return nil, h.ytErr
	}
	path := ""
	if h.cfg != nil && h.cfg.LibraryPath != "" {
		path = filepath.Join(filepath.Dir(h.cfg.LibraryPath), "youtube-library.json")
	}
	h.ytStore, h.ytErr = youtube.NewStore(path)
	return h.ytStore, h.ytErr
}

func (h *Handler) handleYouTubeAPI(w http.ResponseWriter, r *http.Request, path string) {
	user, err := h.youtubeUserKey(r)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusUnauthorized)
		return
	}
	store, err := h.youtubeStore()
	if err != nil {
		http.Error(w, `{"error":"YouTube library unavailable"}`, http.StatusInternalServerError)
		return
	}
	profileID := strings.TrimSpace(r.URL.Query().Get("profile"))
	if profileID == "" {
		profileID = "default"
	}
	writeJSON := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	fail := func(code int, e error) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": e.Error()})
	}

	switch {
	case path == "/youtube/profiles" && r.Method == http.MethodGet:
		profiles, e := store.Profiles(user)
		if e != nil { fail(http.StatusInternalServerError, e); return }
		publicProfiles := make([]map[string]any, 0, len(profiles))
		for _, p := range profiles { publicProfiles = append(publicProfiles, map[string]any{"id": p.ID, "name": p.Name, "created_at": p.CreatedAt}) }
		writeJSON(publicProfiles)
	case path == "/youtube/profiles" && r.Method == http.MethodPost:
		var body struct { Name string `json:"name"` }
		if json.NewDecoder(r.Body).Decode(&body) != nil { fail(http.StatusBadRequest, youtube.ErrInvalid); return }
		p, e := store.CreateProfile(user, body.Name)
		if e != nil { fail(http.StatusBadRequest, e); return }
		writeJSON(p)
	case strings.HasPrefix(path, "/youtube/profiles/") && r.Method == http.MethodDelete:
		e := store.DeleteProfile(user, strings.TrimPrefix(path, "/youtube/profiles/"))
		if e != nil { fail(http.StatusNotFound, e); return }
		writeJSON(map[string]string{"status":"ok"})
	case path == "/youtube/stream" && r.Method == http.MethodGet:
		videoID := providers.ExtractYouTubeID(r.URL.Query().Get("id"))
		if !validYouTubeVideoID(videoID) {
			fail(http.StatusBadRequest, fmt.Errorf("invalid YouTube video ID"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
		defer cancel()
		trySources := func(sources []providers.StreamSource) bool {
			for _, source := range sources {
				playerURL, proxyErr := youtubeProxyURL(source)
				if proxyErr != nil {
					log.Printf("YouTube stream: rejected %s candidate: %v", videoID, proxyErr)
					continue
				}
				writeJSON(map[string]any{"url": playerURL, "format": source.Format, "quality": source.Quality})
				return true
			}
			return false
		}

		// TubeHaus-style player-client requests are the first choice: they ask
		// YouTube for ordinary direct formats/HLS before trying other extractors.
		nativeCtx, nativeCancel := context.WithTimeout(ctx, 18*time.Second)
		nativeSources := providers.ExtractYouTubePlayerClientStreams(nativeCtx, videoID)
		nativeCancel()
		if trySources(nativeSources) {
			return
		}

		// Keep yt-dlp as a fallback for videos the player clients do not expose.
		dlpCtx, dlpCancel := context.WithTimeout(ctx, 12*time.Second)
		resolved, resolveErr := providers.ResolveYouTubeDLP(dlpCtx, videoID)
		dlpCancel()
		if resolveErr != nil && !errors.Is(resolveErr, providers.ErrYouTubeDLPNotInstalled) {
			log.Printf("YouTube stream: yt-dlp failed for %s: %v", videoID, resolveErr)
		}
		if resolveErr == nil && resolved != nil && trySources(resolved.Sources) {
			return
		}

		legacyCtx, legacyCancel := context.WithTimeout(ctx, 10*time.Second)
		legacySource := providers.ExtractYouTubeInnertube(legacyCtx, videoID)
		legacyCancel()
		if legacySource != nil && trySources([]providers.StreamSource{*legacySource}) {
			return
		}
		fail(http.StatusBadGateway, fmt.Errorf("could not resolve a playable stream from YouTube player clients or the fallback extractors; the video may be restricted or unavailable"))
	case path == "/youtube/search" && r.Method == http.MethodGet:
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q == "" || len(q) > 160 { writeJSON([]youtube.Video{}); return }
		ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
		defer cancel()
		results, searchErr := providers.SearchYouTubeDLP(ctx, q, 12)
		if searchErr != nil || len(results) == 0 {
			// Innertube is a fallback for hosts that do not have yt-dlp installed,
			// and for transient yt-dlp/search failures.
			results = providers.SearchYouTubeInnertube(ctx, q)
		} else {
			// yt-dlp's flat search entries often omit channel avatars. Enrich from
			// YouTube's search renderer without holding up the results for long.
			needsAvatars := false
			for _, item := range results { if item.ChannelID != "" && item.ChannelThumbnail == "" { needsAvatars = true; break } }
			if needsAvatars {
				avatarCtx, avatarCancel := context.WithTimeout(ctx, 3*time.Second)
				avatarResults := providers.SearchYouTubeInnertube(avatarCtx, q)
				avatarCancel()
				byVideoID := make(map[string]string, len(avatarResults))
				for _, item := range avatarResults { if safe := safeYouTubeChannelThumbnail(item.ChannelThumbnail); safe != "" { byVideoID[item.VideoID] = safe } }
				for i := range results { if results[i].ChannelThumbnail == "" { results[i].ChannelThumbnail = byVideoID[results[i].VideoID] } }
			}
		}
		videos := make([]youtube.Video, 0, len(results))
		for _, v := range results {
			if v.VideoID == "" { continue }
			thumbnail := v.Thumbnail
			if thumbnail == "" {
				thumbnail = "https://i.ytimg.com/vi/" + url.PathEscape(v.VideoID) + "/hqdefault.jpg"
			}
			videos = append(videos, youtube.Video{ID: v.VideoID, Title: v.Title, Channel: v.Channel, ChannelID: v.ChannelID, ChannelThumbnail: safeYouTubeChannelThumbnail(v.ChannelThumbnail), Thumbnail: thumbnail, Duration: v.Duration, PublishedAt: v.PublishedAt, PublishedText: v.PublishedText})
		}
		writeJSON(videos)
	case path == "/youtube/channel" && r.Method == http.MethodGet:
		channelID := strings.TrimSpace(r.URL.Query().Get("id"))
		if !validChannelID(channelID) { fail(http.StatusBadRequest, fmt.Errorf("invalid YouTube channel ID")); return }
		channelName := strings.TrimSpace(r.URL.Query().Get("name"))
		if len(channelName) > 120 { channelName = "" }
		channelThumbnail := safeYouTubeChannelThumbnail(r.URL.Query().Get("thumbnail"))
		if profile, profileErr := store.Profile(user, profileID); profileErr == nil {
			for _, followed := range profile.Subscriptions {
				if followed.ID == channelID {
					if channelName == "" { channelName = followed.Name }
					if channelThumbnail == "" { channelThumbnail = safeYouTubeChannelThumbnail(followed.Thumbnail) }
					break
				}
			}
		}
		videos := h.fetchYouTubeFeed(r.Context(), []youtube.Channel{{ID: channelID, Name: channelName, Thumbnail: channelThumbnail}})
		if len(videos) > 0 {
			if videos[0].Channel != "" { channelName = videos[0].Channel }
			if channelThumbnail == "" { channelThumbnail = safeYouTubeChannelThumbnail(videos[0].ChannelThumbnail) }
		}
		if channelName == "" { channelName = channelID }
		writeJSON(map[string]any{"id": channelID, "name": channelName, "thumbnail": channelThumbnail, "videos": videos})
	case path == "/youtube/library" && r.Method == http.MethodGet:
		p, e := store.Profile(user, profileID)
		if e != nil { fail(http.StatusNotFound, e); return }
		kind := r.URL.Query().Get("kind")
		switch kind {
		case "history": writeJSON(p.History)
		case "watch-later": writeJSON(p.WatchLater)
		case "subscriptions": writeJSON(p.Subscriptions)
		case "home", "recommendations":
			videos := h.fetchYouTubeFeed(r.Context(), p.Subscriptions)
			if kind == "recommendations" { videos = rankLocalRecommendations(videos, p.History) }
			writeJSON(videos)
		default: fail(http.StatusBadRequest, youtube.ErrInvalid)
		}
	case path == "/youtube/subscriptions" && r.Method == http.MethodPost:
		var body struct { ProfileID string `json:"profile_id"`; ChannelID string `json:"channel_id"`; ChannelName string `json:"channel_name"`; ChannelThumbnail string `json:"channel_thumbnail"` }
		if json.NewDecoder(r.Body).Decode(&body) != nil { fail(http.StatusBadRequest, youtube.ErrInvalid); return }
		pid := body.ProfileID; if pid == "" { pid = profileID }
		if !validChannelID(body.ChannelID) { fail(http.StatusBadRequest, fmt.Errorf("enter a YouTube channel ID beginning with UC")); return }
		if e := store.Follow(user, pid, body.ChannelID, body.ChannelName, safeYouTubeChannelThumbnail(body.ChannelThumbnail)); e != nil { fail(http.StatusBadRequest, e); return }
		writeJSON(map[string]string{"status":"ok"})
	case strings.HasPrefix(path, "/youtube/subscriptions/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "/youtube/subscriptions/")
		if e := store.Unfollow(user, profileID, id); e != nil { fail(http.StatusNotFound, e); return }
		writeJSON(map[string]string{"status":"ok"})
	case path == "/youtube/history" && r.Method == http.MethodPost:
		var body struct { ProfileID string `json:"profile_id"`; Video youtube.Video `json:"video"` }
		if json.NewDecoder(r.Body).Decode(&body) != nil { fail(http.StatusBadRequest, youtube.ErrInvalid); return }
		pid := body.ProfileID; if pid == "" { pid = profileID }
		body.Video.ChannelThumbnail = safeYouTubeChannelThumbnail(body.Video.ChannelThumbnail)
		if e := store.RecordWatch(user, pid, body.Video); e != nil { fail(http.StatusBadRequest, e); return }
		writeJSON(map[string]string{"status":"ok"})
	case path == "/youtube/watch-later" && r.Method == http.MethodPost:
		var body struct { ProfileID string `json:"profile_id"`; Video youtube.Video `json:"video"` }
		if json.NewDecoder(r.Body).Decode(&body) != nil { fail(http.StatusBadRequest, youtube.ErrInvalid); return }
		pid := body.ProfileID; if pid == "" { pid = profileID }
		body.Video.ChannelThumbnail = safeYouTubeChannelThumbnail(body.Video.ChannelThumbnail)
		if e := store.AddWatchLater(user, pid, body.Video); e != nil { fail(http.StatusBadRequest, e); return }
		writeJSON(map[string]string{"status":"ok"})
	case strings.HasPrefix(path, "/youtube/watch-later/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "/youtube/watch-later/")
		if e := store.RemoveWatchLater(user, profileID, id); e != nil { fail(http.StatusNotFound, e); return }
		writeJSON(map[string]string{"status":"ok"})
	default:
		fail(http.StatusNotFound, fmt.Errorf("endpoint not found"))
	}
}

func validYouTubeVideoID(id string) bool {
	if len(id) != 11 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// youtubeProxyURL only accepts URLs produced by the YouTube resolver. Keeping the
// upstream host allowlist here prevents a video ID from turning this API into an SSRF proxy.
func youtubeProxyURL(source providers.StreamSource) (string, error) {
	parsed, err := url.Parse(source.URL)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil {
		return "", fmt.Errorf("YouTube returned an invalid stream URL")
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "youtube.com" && !strings.HasSuffix(host, ".youtube.com") && host != "googlevideo.com" && !strings.HasSuffix(host, ".googlevideo.com") {
		return "", fmt.Errorf("YouTube returned an unsupported stream host")
	}
	if source.URL == "" {
		return "", fmt.Errorf("YouTube returned an empty stream URL")
	}
	headers, err := json.Marshal(source.Headers)
	if err != nil {
		return "", fmt.Errorf("could not prepare stream headers")
	}
	return "/proxy/media?u=" + base64.RawURLEncoding.EncodeToString([]byte(source.URL)) + "&h=" + base64.RawURLEncoding.EncodeToString(headers), nil
}

func validChannelID(id string) bool {
	id = strings.TrimSpace(id)
	if len(id) != 24 || !strings.HasPrefix(id, "UC") { return false }
	for _, r := range id { if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') { return false } }
	return true
}

func safeYouTubeChannelThumbnail(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Port() != "" {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "yt3.googleusercontent.com" || strings.HasSuffix(host, ".googleusercontent.com") || host == "yt3.ggpht.com" || strings.HasSuffix(host, ".ggpht.com") {
		return parsed.String()
	}
	return ""
}

func (h *Handler) fetchYouTubeFeed(ctx context.Context, channels []youtube.Channel) []youtube.Video {
	if len(channels) > 20 { channels = channels[:20] }
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 8*time.Second}
	type result struct { videos []youtube.Video }
	ch := make(chan result, len(channels))
	for _, channel := range channels {
		c := channel
		go func() {
			feedURL := "https://www.youtube.com/feeds/videos.xml?channel_id="+url.QueryEscape(c.ID)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
			if err != nil { ch <- result{}; return }
			req.Header.Set("User-Agent", "AtlasServer/YouTubeCatalog (+https://github.com/Deniz-1114/atlas-server)")
			resp, err := client.Do(req)
			if err != nil { ch <- result{}; return }
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK { ch <- result{}; return }
			var feed ytFeed
			if xml.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&feed) != nil { ch <- result{}; return }
			videos := make([]youtube.Video, 0, len(feed.Entries))
			for _, item := range feed.Entries {
				if item.VideoID == "" { continue }
				name := strings.TrimSpace(item.Author.Name); if name == "" { name = c.Name }
				videos = append(videos, youtube.Video{ID:item.VideoID, Title:strings.TrimSpace(item.Title), Channel:name, ChannelID:c.ID, ChannelThumbnail:safeYouTubeChannelThumbnail(c.Thumbnail), Thumbnail:"https://i.ytimg.com/vi/"+url.PathEscape(item.VideoID)+"/hqdefault.jpg", PublishedAt:item.Published})
			}
			ch <- result{videos:videos}
		}()
	}
	all := make([]youtube.Video, 0, len(channels)*15)
	for range channels { select { case r := <-ch: all = append(all, r.videos...); case <-ctx.Done(): return all } }
	sort.Slice(all, func(i,j int) bool { return all[i].PublishedAt.After(all[j].PublishedAt) })
	if len(all) > 100 { all = all[:100] }
	return all
}

func rankLocalRecommendations(videos, history []youtube.Video) []youtube.Video {
	scores := make(map[string]int)
	for _, v := range history { if v.ChannelID != "" { scores[v.ChannelID] += 2 } else if v.Channel != "" { scores[strings.ToLower(v.Channel)]++ } }
	watched := make(map[string]bool)
	for _, v := range history { watched[v.ID] = true }
	filtered := videos[:0]
	for _, v := range videos { if !watched[v.ID] { filtered = append(filtered, v) } }
	sort.SliceStable(filtered, func(i,j int) bool {
		a,b := filtered[i],filtered[j]
		as,bs := scores[a.ChannelID],scores[b.ChannelID]
		if as==0 { as=scores[strings.ToLower(a.Channel)] }; if bs==0 { bs=scores[strings.ToLower(b.Channel)] }
		if as!=bs { return as>bs }; return a.PublishedAt.After(b.PublishedAt)
	})
	return filtered
}
