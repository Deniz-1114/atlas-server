package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"anthology-dav/config"
	"anthology-dav/providers"
	"anthology-dav/youtube"
)

func TestYouTubeSectionIsIntegratedIntoMainUI(t *testing.T) {
	h := NewHandler(&config.Config{}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK { t.Fatalf("main page status = %d", rec.Code) }
	for _, want := range []string{`id="tab-youtube"`, `switchTab('youtube')`, `ytProfileAvatar`, `ytProfileMenu`, "ytViewFilters"} {
		if !bytes.Contains(rec.Body.Bytes(), []byte(want)) { t.Errorf("main page missing %q", want) }
	}
	for _, unwanted := range []string{`id="ytFollowBox"`, "Your personal YouTube library", "Atlas profiles · no Google login or cookies"} {
		if bytes.Contains(rec.Body.Bytes(), []byte(unwanted)) {
			t.Errorf("main page should not contain removed YouTube UI %q", unwanted)
		}
	}
}

func TestYouTubeTabUsesDirectVideoPlayback(t *testing.T) {
	h := NewHandler(&config.Config{}, nil, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	page := rec.Body.String()
	if !strings.Contains(page, `id="ytPlayerVideo"`) || strings.Contains(page, `id="ytPlayerFrame"`) || strings.Contains(page, "youtube-nocookie.com/embed/") {
		t.Fatal("YouTube player should use a direct HTML video element, not an embed iframe")
	}
	if !strings.Contains(page, `id="ytWatchPage"`) || strings.Contains(page, "ytPlayerModal") || strings.Contains(page, "ytOpenOriginal") {
		t.Fatal("YouTube playback should be an in-page watch view without a modal or external YouTube link")
	}
	for _, want := range []string{"atlas-yt-thumb-wrap", "atlas-yt-watch-overlay", "atlas-yt-channel-avatar", "atlas-yt-channel-image", "#ytViewFilters .m3-filter-chip.active", "atlas-yt-watch-layout", "id=\"ytUpNext\"", "ytFollowCurrentChannel", "ytChannelPage", "ytChannelDateFilters", "ytChannelSearch", "ytOpenChannelFromVideo", "ytPublishedTimestamp", "function ytInitial(name)"} {
		if !strings.Contains(page, want) { t.Errorf("YouTube page is missing its refreshed discovery UI element %q", want) }
	}
	if !strings.Contains(page, "ytApi('stream?id='") {
		t.Fatal("YouTube player does not request a resolved direct stream")
	}
	if !strings.Contains(page, "Autoplay was blocked by the browser") || !strings.Contains(page, "player.onerror") {
		t.Fatal("YouTube player should surface autoplay and media errors instead of swallowing them")
	}
	if !strings.Contains(page, "player.src = stream.url;\n          ytStartPlayback(player, status, requestId);") {
		t.Fatal("native playback should not issue a second load() after assigning the stream URL")
	}
}

func TestYouTubePlayerRestoresOriginViewAndIgnoresStaleLists(t *testing.T) {
	h := NewHandler(&config.Config{}, nil, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	page := rec.Body.String()
	for _, want := range []string{
		"if (document.getElementById('ytWatchPage').hidden) {\n        ytPlaybackFromChannel = !document.getElementById('ytChannelPage').hidden;\n      }",
		"document.getElementById('ytChannelPage').hidden = true;",
		"document.getElementById('ytChannelPage').hidden = !returnToChannel;",
		"var requestID = ++ytItemsRequest;",
		"if (requestID !== ytItemsRequest || ytSearchMode) return;",
		"if (requestID !== ytItemsRequest || !ytSearchMode) return;",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("YouTube player is missing state/race guard %q", want)
		}
	}
}

func TestValidYouTubeVideoID(t *testing.T) {
	for _, id := range []string{"abcdefghijk", "a_b-c123456"} {
		if !validYouTubeVideoID(id) {
			t.Errorf("expected %q to be a valid video ID", id)
		}
	}
	for _, id := range []string{"", "short", "bad!id0000", "abcdefghijkl"} {
		if validYouTubeVideoID(id) {
			t.Errorf("expected %q to be rejected", id)
		}
	}
}

func TestSafeYouTubeChannelThumbnail(t *testing.T) {
	for _, raw := range []string{
		"https://yt3.googleusercontent.com/ytc/avatar=s88",
		"https://yt3.ggpht.com/ytc/avatar=s88",
	} {
		if got := safeYouTubeChannelThumbnail(raw); got != raw { t.Errorf("expected allowed channel avatar %q, got %q", raw, got) }
	}
	for _, raw := range []string{
		"http://yt3.googleusercontent.com/avatar",
		"https://example.com/avatar",
		"https://yt3.googleusercontent.com.attacker.example/avatar",
		"https://user@yt3.googleusercontent.com/avatar",
	} {
		if got := safeYouTubeChannelThumbnail(raw); got != "" { t.Errorf("unsafe channel avatar %q was accepted as %q", raw, got) }
	}
}

func TestYouTubeChannelAPIRejectsInvalidChannelID(t *testing.T) {
	h := NewHandler(&config.Config{LibraryPath: filepath.Join(t.TempDir(), "library.json")}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/youtube/channel?id=not-a-channel", nil)
	rec := httptest.NewRecorder()
	h.HandleAPI(rec, req)
	if rec.Code != http.StatusBadRequest { t.Fatalf("invalid channel status = %d, want %d", rec.Code, http.StatusBadRequest) }
}

func TestYouTubeSearchFallsBackWhenYTDLPIsUnavailable(t *testing.T) {
	t.Setenv("ATLAS_YTDLP_PATH", filepath.Join(t.TempDir(), "missing-yt-dlp"))
	h := NewHandler(&config.Config{}, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Keep the legacy network fallback immediate and deterministic.
	req := httptest.NewRequest(http.MethodGet, "/api/youtube/search?q=music", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	h.HandleAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("search status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body)
	}
	var videos []youtube.Video
	if err := json.Unmarshal(rec.Body.Bytes(), &videos); err != nil {
		t.Fatalf("search response is not valid video JSON: %v", err)
	}
}

func TestYouTubeProxyURLAllowsOnlyYouTubeStreamHosts(t *testing.T) {
	for _, raw := range []string{
		"https://rr1---sn.googlevideo.com/videoplayback?expire=123",
		"https://manifest.googlevideo.com/api/manifest/hls_playlist/expire/123/file/index.m3u8",
	} {
		got, err := youtubeProxyURL(providers.StreamSource{URL: raw, Headers: map[string]string{"User-Agent": "test"}})
		if err != nil || !strings.HasPrefix(got, "/proxy/media?u=") {
			t.Fatalf("youtubeProxyURL(%q) = %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		"http://googlevideo.com/stream",
		"https://example.com/stream",
		"https://googlevideo.com.attacker.example/stream",
		"https://user@googlevideo.com/stream",
	} {
		if _, err := youtubeProxyURL(providers.StreamSource{URL: raw}); err == nil {
			t.Errorf("youtubeProxyURL accepted unsafe URL %q", raw)
		}
	}
}

func TestYouTubeProfilesAndLibraryAPI(t *testing.T) {
	cfg := &config.Config{LibraryPath: filepath.Join(t.TempDir(), "library.json")}
	h := NewHandler(cfg, nil, nil)
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil { raw, _ = json.Marshal(body) }
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		h.HandleAPI(rec, req)
		return rec
	}

	profiles := call(http.MethodGet, "/api/youtube/profiles", nil)
	if profiles.Code != http.StatusOK { t.Fatalf("profiles status = %d: %s", profiles.Code, profiles.Body) }
	var initial []struct { ID string `json:"id"`; Name string `json:"name"` }
	if err := json.Unmarshal(profiles.Body.Bytes(), &initial); err != nil { t.Fatal(err) }
	if len(initial) != 1 || initial[0].ID != "default" { t.Fatalf("unexpected initial profiles: %#v", initial) }

	added := call(http.MethodPost, "/api/youtube/subscriptions", map[string]string{
		"profile_id": "default", "channel_id": "UC0123456789012345678901", "channel_name": "Example",
		"channel_thumbnail": "https://yt3.googleusercontent.com/channel-avatar=s88-c-k-c0x00ffffff-no-rj",
	})
	if added.Code != http.StatusOK { t.Fatalf("follow status = %d: %s", added.Code, added.Body) }

	got := call(http.MethodGet, "/api/youtube/library?profile=default&kind=subscriptions", nil)
	if got.Code != http.StatusOK { t.Fatalf("library status = %d: %s", got.Code, got.Body) }
	var channels []struct { ID string `json:"id"`; Name string `json:"name"`; Thumbnail string `json:"thumbnail"` }
	if err := json.Unmarshal(got.Body.Bytes(), &channels); err != nil { t.Fatal(err) }
	if len(channels) != 1 || channels[0].Name != "Example" || channels[0].Thumbnail == "" { t.Fatalf("unexpected persisted subscription/avatar: %#v", channels) }

	video := youtube.Video{ID: "abcdefghijk", Title: "Saved video", Channel: "Example", ChannelID: "UC0123456789012345678901"}
	for _, endpoint := range []string{"history", "watch-later"} {
		saved := call(http.MethodPost, "/api/youtube/"+endpoint, map[string]any{"profile_id": "default", "video": video})
		if saved.Code != http.StatusOK { t.Fatalf("save %s status = %d: %s", endpoint, saved.Code, saved.Body) }
	}

	// Simulate a process restart: a fresh handler/store must load the same
	// profile library from the configured persistent data directory.
	h = NewHandler(cfg, nil, nil)
	for _, kind := range []string{"subscriptions", "history", "watch-later"} {
		loaded := call(http.MethodGet, "/api/youtube/library?profile=default&kind="+kind, nil)
		if loaded.Code != http.StatusOK { t.Fatalf("reloaded %s status = %d: %s", kind, loaded.Code, loaded.Body) }
		var items []json.RawMessage
		if err := json.Unmarshal(loaded.Body.Bytes(), &items); err != nil { t.Fatalf("decode reloaded %s: %v", kind, err) }
		if len(items) != 1 { t.Fatalf("expected one persisted %s item, got %s", kind, loaded.Body) }
	}
}
