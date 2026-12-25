package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/net/webdav"

	"anthology-dav/auth"
	"anthology-dav/config"
	"anthology-dav/live"
	"anthology-dav/media"
	"anthology-dav/providers"
	"anthology-dav/stream"
	"anthology-dav/vfs"
)

func setupTestServer(t *testing.T, multiUser bool) (*config.Config, *auth.Database, *Handler, http.Handler) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	live.SetDataDir(tmpDir)
	_ = live.SetExtraSourcesConfig(live.ExtraSourcesConfig{
		IncludeNewChannels: true,
		EnabledBuiltins:    []string{},
		CustomSources:      []live.ExtraSource{},
	})
	_ = live.SetChannelPrefs(map[string]live.ChannelPref{})

	cfg := &config.Config{
		Host:              "127.0.0.1",
		Port:              8085,
		BaseURL:           "http://127.0.0.1:8085",
		CatalogTTL:        60,
		DetailsTTL:        60,
		StreamTTL:         60,
		WatchlistPath:     filepath.Join(tmpDir, "watchlist.json"),
		LibraryPath:       filepath.Join(tmpDir, "library.json"),
		MultiUser:         multiUser,
		DBPath:            dbPath,
		AllowRegistration: true,
	}

	var db *auth.Database
	if multiUser {
		var err error
		db, err = auth.InitDB(dbPath)
		if err != nil {
			t.Fatalf("InitDB error: %v", err)
		}
		t.Cleanup(func() {
			_ = db.Close()
		})
	}

	cache := vfs.NewMemoryCache()
	virtualFS := vfs.NewAnthologyVFS(cfg, cache)
	proxyHandler := stream.NewProxyHandler(cfg, cache)
	multiResolver := stream.NewMultiResolver(proxyHandler)
	h := NewHandler(cfg, cache, multiResolver)

	davHandler := &webdav.Handler{
		Prefix:     "/dav",
		FileSystem: virtualFS,
		LockSystem: webdav.NewMemLS(),
	}

	var authedDav http.Handler = davHandler
	if multiUser {
		authedDav = auth.WebDAVAuthMiddleware(cfg, davHandler)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/dav/", func(w http.ResponseWriter, r *http.Request) {
		lowPath := strings.ToLower(strings.TrimSuffix(r.URL.Path, "/"))
		isMediaFile := strings.HasSuffix(lowPath, ".strm") || strings.HasSuffix(lowPath, ".vtt") || strings.HasSuffix(lowPath, ".srt") || strings.HasSuffix(lowPath, ".m3u")
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !isMediaFile {
			h.HandlePlaylistM3U(w, r)
			return
		}
		ctx := context.WithValue(r.Context(), vfs.RequestHostKey, r.Host)
		authedDav.ServeHTTP(w, r.WithContext(ctx))
	})
	mux.HandleFunc("/playlist.m3u", h.HandlePlaylistM3U)
	mux.HandleFunc("/live.m3u", h.HandleLiveM3U)
	mux.HandleFunc("/live/stream", h.HandleLiveStream)
	mux.HandleFunc("/api/", h.HandleAPI)

	return cfg, db, h, mux
}

func TestUIHasSharedCustomVideoPlayerAndBrowserPlayback(t *testing.T) {
	for _, want := range []string{
		`id="atlasCatalogPlayerPage"`, `id="atlasCatalogPlayerVideo"`,
		`function atlasInstallCustomVideoControls()`, `document.querySelectorAll('video')`,
		`function playMovieInBrowser(itemId)`, `function playModalCurrentInBrowser(`,
		`'/stream/resolve?'`, `data-en="Play in Browser"`,
		`className = 'atlas-frame-preview'`, `video.dataset.atlasLive === '1'`,
		`video.dataset.atlasPreviewSource || video.currentSrc || video.src`, `previewVideo.currentTime = target`,
		`videoEl.dataset.atlasLive = '1'`,
		`fullscreen: 'M7 14H5v5h5v-2H7v-3`, `atlas-custom-video-stage:fullscreen > video`,
		`object-fit:contain !important`, `fullscreen.innerHTML = atlasIcon(isFullscreen ? 'fullscreenExit' : 'fullscreen', 18)`,
		`function atlasVisibleVideoForSpace()`, `event.code !== 'Space' && event.key !== ' '`,
		`VLC did not launch. In VLC, press Ctrl+N (Open Network Stream) and paste this URL:`,
		`window.prompt(fallbackMessage, streamUrl)`, `video.play().catch(function() {})`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("main UI is missing browser-player feature %q", want)
		}
	}
}

func TestAppendPlaylistAuthToken(t *testing.T) {
	const token = "session token+with/special?chars"
	got := appendPlaylistAuthToken("https://media.example/stream/resolve?type=movie&tmdb_id=42", token)
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("appendPlaylistAuthToken returned invalid URL %q: %v", got, err)
	}
	if parsed.Query().Get("type") != "movie" || parsed.Query().Get("tmdb_id") != "42" {
		t.Fatalf("existing playlist URL query was not preserved: %q", got)
	}
	if parsed.Query().Get("token") != token {
		t.Fatalf("auth token was not preserved in playlist URL: got %q", parsed.Query().Get("token"))
	}
	if unchanged := appendPlaylistAuthToken("/playlist.m3u?id=movie-1", " "); unchanged != "/playlist.m3u?id=movie-1" {
		t.Fatalf("empty token should leave the URL unchanged, got %q", unchanged)
	}
}

func TestSingleUserModeWebDAV(t *testing.T) {
	_, _, _, mux := setupTestServer(t, false)

	// In single user mode, PROPFIND /dav/ should NOT require any password
	req := httptest.NewRequest("PROPFIND", "/dav/", nil)
	req.Header.Set("Depth", "1")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != http.StatusMultiStatus {
		t.Fatalf("Expected 207 Multi-Status, got %d", w.Code)
	}
}

func TestMultiUserModeWebDAVAuthAndIsolation(t *testing.T) {
	_, db, _, mux := setupTestServer(t, true)

	// 1. Unauthenticated request to /dav/ must return 401
	reqUnauth := httptest.NewRequest("PROPFIND", "/dav/", nil)
	reqUnauth.Header.Set("Depth", "1")
	wUnauth := httptest.NewRecorder()
	mux.ServeHTTP(wUnauth, reqUnauth)

	if wUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("Expected 401 Unauthorized for unauthed /dav/, got %d", wUnauth.Code)
	}
	if wUnauth.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("Expected WWW-Authenticate header")
	}

	// 2. Register two test users
	userAlice, err := db.Register("alice", "pass123")
	if err != nil {
		t.Fatalf("Register alice failed: %v", err)
	}
	userBob, err := db.Register("bob", "pass456")
	if err != nil {
		t.Fatalf("Register bob failed: %v", err)
	}

	// Add a movie to Alice's library
	_ = db.AddUserLibraryItem(userAlice.ID, config.LibraryItem{
		ID:     "movie:101",
		TMDBID:       101,
		Title:        "Alice In Wonderland",
		OriginalTitle: "Alice Original",
		Year:         "2010",
		Type:         "movie",
	})
	_ = db.AddUserLibraryItem(userAlice.ID, config.LibraryItem{
		ID:            "series:303",
		TMDBID:        303,
		Title:         "Tabii Original",
		OriginalTitle: "Original Series Name",
		Year:          "2024",
		Type:          "series",
		Seasons:       []config.LibrarySeason{{SeasonNumber: 1, EpisodeCount: 1}},
	})

	// Add an anime to Bob's library
	_ = db.AddUserLibraryItem(userBob.ID, config.LibraryItem{
		ID:     "anime:202",
		TMDBID: 202,
		Title:  "Bob Anime Adventure",
		Year:   "2023",
		Type:   "anime",
	})

	// 3. Alice accesses /dav/ with HTTP Basic Auth
	reqAlice := httptest.NewRequest("PROPFIND", "/dav/Filmler/", nil)
	reqAlice.Header.Set("Depth", "1")
	reqAlice.SetBasicAuth("alice", "pass123")
	wAlice := httptest.NewRecorder()
	mux.ServeHTTP(wAlice, reqAlice)

	if wAlice.Code != http.StatusMultiStatus {
		t.Fatalf("Expected 207 Multi-Status for alice, got %d", wAlice.Code)
	}
	aliceBody := wAlice.Body.String()
	if !strings.Contains(aliceBody, "Alice In Wonderland") {
		t.Fatalf("Expected Alice's movie in response, got: %s", aliceBody)
	}
	if strings.Contains(aliceBody, "Bob Anime Adventure") {
		t.Fatalf("Bob's media leaked into Alice's library!")
	}

	// 4. Bob accesses /dav/Animeler/ with HTTP Basic Auth
	reqBob := httptest.NewRequest("PROPFIND", "/dav/Animeler/", nil)
	reqBob.Header.Set("Depth", "1")
	reqBob.SetBasicAuth("bob", "pass456")
	wBob := httptest.NewRecorder()
	mux.ServeHTTP(wBob, reqBob)

	if wBob.Code != http.StatusMultiStatus {
		t.Fatalf("Expected 207 Multi-Status for bob, got %d", wBob.Code)
	}
	bobBody := wBob.Body.String()
	if !strings.Contains(bobBody, "Bob Anime Adventure") {
		t.Fatalf("Expected Bob's anime in response, got: %s", bobBody)
	}
	if strings.Contains(bobBody, "Alice In Wonderland") {
		t.Fatalf("Alice's movie leaked into Bob's library!")
	}

	// 5. VLC Playlist (/playlist.m3u) auth check
	reqVlcUnauth := httptest.NewRequest("GET", "/playlist.m3u", nil)
	wVlcUnauth := httptest.NewRecorder()
	mux.ServeHTTP(wVlcUnauth, reqVlcUnauth)
	if wVlcUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("Expected 401 on unauthed /playlist.m3u, got %d", wVlcUnauth.Code)
	}

	reqVlcAlice := httptest.NewRequest("GET", "/playlist.m3u", nil)
	reqVlcAlice.SetBasicAuth("alice", "pass123")
	wVlcAlice := httptest.NewRecorder()
	mux.ServeHTTP(wVlcAlice, reqVlcAlice)
	if wVlcAlice.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK for Alice's playlist, got %d", wVlcAlice.Code)
	}
	vlcContent := wVlcAlice.Body.String()
	if !strings.Contains(vlcContent, "Alice In Wonderland") {
		t.Fatalf("Expected Alice In Wonderland in M3U, got: %s", vlcContent)
	}
	if !strings.Contains(vlcContent, "original_title=Alice+Original") || !strings.Contains(vlcContent, "original_title=Original+Series+Name") {
		t.Fatalf("Expected original titles in movie and series playlist URLs, got: %s", vlcContent)
	}
	if strings.Contains(vlcContent, "Bob Anime Adventure") {
		t.Fatalf("Bob's media leaked into Alice's M3U playlist!")
	}

	session, err := db.CreateSession(userAlice.ID)
	if err != nil {
		t.Fatalf("Create Alice's playlist session: %v", err)
	}
	tokenURL := "/playlist.m3u?id=" + url.QueryEscape("movie:101") + "&token=" + url.QueryEscape(session.Token)
	reqVlcToken := httptest.NewRequest("GET", tokenURL, nil)
	wVlcToken := httptest.NewRecorder()
	mux.ServeHTTP(wVlcToken, reqVlcToken)
	if wVlcToken.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK for tokenized VLC playlist, got %d: %s", wVlcToken.Code, wVlcToken.Body.String())
	}
	if got := strings.Count(wVlcToken.Body.String(), "token="+url.QueryEscape(session.Token)); got < 2 {
		t.Fatalf("Expected M3U child stream and subtitle URLs to retain Alice's session token at least twice, got %d: %s", got, wVlcToken.Body.String())
	}
}

func TestAuthAPIEndpoints(t *testing.T) {
	_, _, _, mux := setupTestServer(t, true)

	// Register via API
	regBody := `{"username":"tester","password":"superpassword"}`
	reqReg := httptest.NewRequest("POST", "/api/auth/register", strings.NewReader(regBody))
	reqReg.Header.Set("Content-Type", "application/json")
	wReg := httptest.NewRecorder()
	mux.ServeHTTP(wReg, reqReg)

	if wReg.Code != http.StatusOK {
		t.Fatalf("Register API failed with code %d: %s", wReg.Code, wReg.Body.String())
	}

	var regResp struct {
		Status string `json:"status"`
		Token  string `json:"token"`
		User   struct {
			Username string `json:"username"`
		} `json:"user"`
	}
	_ = json.Unmarshal(wReg.Body.Bytes(), &regResp)
	if regResp.Token == "" || regResp.User.Username != "tester" {
		t.Fatalf("Unexpected register response: %+v", regResp)
	}

	// Check /api/auth/me with Bearer token
	reqMe := httptest.NewRequest("GET", "/api/auth/me", nil)
	reqMe.Header.Set("Authorization", "Bearer "+regResp.Token)
	wMe := httptest.NewRecorder()
	mux.ServeHTTP(wMe, reqMe)

	if wMe.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK from /api/auth/me, got %d", wMe.Code)
	}
	if !strings.Contains(wMe.Body.String(), `"username":"tester"`) {
		t.Fatalf("Expected tester in /api/auth/me response, got %s", wMe.Body.String())
	}
}

func TestLiveTVEndpoints(t *testing.T) {
	_, _, h, mux := setupTestServer(t, false)

	// 1. GET /live.m3u
	reqM3U := httptest.NewRequest("GET", "/live.m3u", nil)
	reqM3U.Host = "127.0.0.1:8085"
	wM3U := httptest.NewRecorder()
	mux.ServeHTTP(wM3U, reqM3U)
	if wM3U.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK on /live.m3u, got %d", wM3U.Code)
	}
	bodyM3U := wM3U.Body.String()
	if !strings.HasPrefix(bodyM3U, "#EXTM3U") || !strings.Contains(bodyM3U, "/live/stream?id=tv%3ATRT1.tr") {
		t.Fatalf("Unexpected /live.m3u output: %s", bodyM3U[:min(len(bodyM3U), 400)])
	}

	// 2. GET /api/live/channels
	reqAPI := httptest.NewRequest("GET", "/api/live/channels", nil)
	wAPI := httptest.NewRecorder()
	mux.ServeHTTP(wAPI, reqAPI)
	if wAPI.Code != http.StatusOK {
		t.Fatalf("Expected 200 OK on /api/live/channels, got %d", wAPI.Code)
	}
	var chResp struct {
		Status string `json:"status"`
		Total  int    `json:"total"`
	}
	if err := json.Unmarshal(wAPI.Body.Bytes(), &chResp); err != nil {
		t.Fatalf("Invalid JSON from /api/live/channels: %v", err)
	}
	if chResp.Status != "ok" || chResp.Total < 300 {
		t.Fatalf("Unexpected /api/live/channels response: %+v", chResp)
	}

	// 3. ServeLiveStreamResult strips Range header & rewrites HLS manifest
	var sawRange bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			sawRange = true
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:4.0,\nseg0.ts\n"))
	}))
	defer upstream.Close()

	reqLive := httptest.NewRequest("GET", "/live/stream?id=tv:TRT1.tr", nil)
	reqLive.Header.Set("Range", "bytes=0-100")
	wLive := httptest.NewRecorder()
	err := h.proxy.ServeLiveStreamResult(wLive, reqLive, &providers.StreamResult{
		Primary: providers.StreamSource{
			URL:    upstream.URL + "/index.m3u8",
			IsHLS:  true,
			Title:  "TRT 1",
		},
	})
	if err != nil {
		t.Fatalf("ServeLiveStreamResult failed: %v", err)
	}
	if sawRange {
		t.Fatalf("ServeLiveStreamResult must strip client Range header for live streams")
	}
	if !strings.Contains(wLive.Body.String(), "/proxy/media?u=") {
		t.Fatalf("Expected rewritten HLS playlist, got: %s", wLive.Body.String())
	}
}

func TestTier2LivePrefsAndBackupAPI(t *testing.T) {
	_, _, _, mux := setupTestServer(t, false)

	// 1. Favorite & rename TRT 1, hide ATV
	reqFav := httptest.NewRequest("PUT", "/api/live/prefs/tv%3ATRT1.tr", strings.NewReader(`{"favorite":true,"custom_name":"TRT 1 Ana"}`))
	wFav := httptest.NewRecorder()
	mux.ServeHTTP(wFav, reqFav)
	if wFav.Code != http.StatusOK {
		t.Fatalf("PUT /api/live/prefs failed (%d): %s", wFav.Code, wFav.Body.String())
	}

	reqHide := httptest.NewRequest("PUT", "/api/live/prefs/tv%3AATV.tr", strings.NewReader(`{"hidden":true}`))
	wHide := httptest.NewRecorder()
	mux.ServeHTTP(wHide, reqHide)
	if wHide.Code != http.StatusOK {
		t.Fatalf("PUT hide failed (%d): %s", wHide.Code, wHide.Body.String())
	}

	// 2. /live.m3u should list renamed TRT 1 first in Favorites group and omit ATV
	reqM3U := httptest.NewRequest("GET", "/live.m3u", nil)
	reqM3U.Host = "127.0.0.1:8085"
	wM3U := httptest.NewRecorder()
	mux.ServeHTTP(wM3U, reqM3U)
	m3u := wM3U.Body.String()
	if !strings.Contains(m3u, `group-title="★ Favoriler",TRT 1 Ana`) {
		t.Fatalf("expected renamed favorite TRT 1 in /live.m3u, got head: %s", m3u[:min(len(m3u), 400)])
	}
	if strings.Contains(m3u, "/live/stream?id=tv%3AATV.tr") {
		t.Fatalf("expected hidden ATV channel omitted from /live.m3u")
	}

	// 3. Export backup JSON & verify channel_prefs included
	reqExp := httptest.NewRequest("GET", "/api/backup?download=1", nil)
	wExp := httptest.NewRecorder()
	mux.ServeHTTP(wExp, reqExp)
	if wExp.Code != http.StatusOK || !strings.Contains(wExp.Header().Get("Content-Disposition"), "atlas-server-backup-") {
		t.Fatalf("GET /api/backup failed (%d, cd=%q)", wExp.Code, wExp.Header().Get("Content-Disposition"))
	}
	backupRaw := wExp.Body.String()
	if !strings.Contains(backupRaw, "TRT 1 Ana") {
		t.Fatalf("expected TRT 1 Ana override in exported backup")
	}

	// 4. Reset prefs via bulk endpoint, then restore from backup JSON
	reqReset := httptest.NewRequest("POST", "/api/live/prefs/bulk", strings.NewReader(`{"action":"reset_all"}`))
	wReset := httptest.NewRecorder()
	mux.ServeHTTP(wReset, reqReset)
	if wReset.Code != http.StatusOK {
		t.Fatalf("bulk reset failed: %d", wReset.Code)
	}
	if s := live.GetChannelPrefsSummary(); s.TotalOverrides != 0 {
		t.Fatalf("expected 0 overrides after reset, got %+v", s)
	}

	reqRes := httptest.NewRequest("POST", "/api/backup/restore", strings.NewReader(backupRaw))
	wRes := httptest.NewRecorder()
	mux.ServeHTTP(wRes, reqRes)
	if wRes.Code != http.StatusOK {
		t.Fatalf("POST /api/backup/restore failed (%d): %s", wRes.Code, wRes.Body.String())
	}
	if s := live.GetChannelPrefsSummary(); s.FavoriteCount != 1 || s.HiddenCount != 1 {
		t.Fatalf("expected restored prefs (1 fav, 1 hidden), got %+v", s)
	}
}

func TestTier3UIPrefsSyncAPI(t *testing.T) {
	_, _, _, mux := setupTestServer(t, false)
	defer SetDefaultUIPrefs("dark", "coral", "tr")

	SetDefaultUIPrefs("light", "forest", "en")

	reqGet := httptest.NewRequest("GET", "/api/ui-prefs", nil)
	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, reqGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET /api/ui-prefs failed (%d): %s", wGet.Code, wGet.Body.String())
	}
	var got struct {
		Status string  `json:"status"`
		Prefs  UIPrefs `json:"prefs"`
	}
	if err := json.Unmarshal(wGet.Body.Bytes(), &got); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if got.Prefs.Theme != "light" || got.Prefs.Palette != "forest" || got.Prefs.Lang != "en" {
		t.Fatalf("unexpected ui prefs: %+v", got.Prefs)
	}

	// PUT sanitizes unknown values safely
	reqPut := httptest.NewRequest("PUT", "/api/ui-prefs", strings.NewReader(`{"theme":"dark","palette":"violet","lang":"en-US"}`))
	wPut := httptest.NewRecorder()
	mux.ServeHTTP(wPut, reqPut)
	if wPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/ui-prefs failed (%d): %s", wPut.Code, wPut.Body.String())
	}
	if p := GetDefaultUIPrefs(); p.Theme != "dark" || p.Palette != "violet" || p.Lang != "en" {
		t.Fatalf("unexpected updated prefs: %+v", p)
	}

	reqBad := httptest.NewRequest("PUT", "/api/ui-prefs", strings.NewReader(`{"theme":"neon","palette":"invalid","lang":"de"}`))
	wBad := httptest.NewRecorder()
	mux.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusOK {
		t.Fatalf("expected sanitized 200 on unknown values, got %d", wBad.Code)
	}
	if p := GetDefaultUIPrefs(); p.Theme != "dark" || p.Palette != "coral" || p.Lang != "tr" {
		t.Fatalf("expected fallback defaults (dark/coral/tr), got %+v", p)
	}

	// /api/status also embeds ui_prefs
	reqSt := httptest.NewRequest("GET", "/api/status", nil)
	wSt := httptest.NewRecorder()
	mux.ServeHTTP(wSt, reqSt)
	if wSt.Code != http.StatusOK || !strings.Contains(wSt.Body.String(), `"ui_prefs"`) {
		t.Fatalf("expected ui_prefs inside /api/status (%d)", wSt.Code)
	}
}

func TestTier4MediaRadioAndHTTPSBaseURL(t *testing.T) {
	cfg, _, h, _ := setupTestServer(t, false)
	tmp := filepath.Dir(cfg.LibraryPath)
	media.SetDataDir(tmp)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/", h.HandleAPI)
	mux.HandleFunc("/media.m3u", h.HandleMediaM3U)
	mux.HandleFunc("/media/file/", h.HandleMediaFile)
	mux.HandleFunc("/radio.m3u", h.HandleRadioM3U)

	// Upload a local audio file via raw body + X-File-Name
	reqUp := httptest.NewRequest(http.MethodPost, "/api/media/upload", strings.NewReader("FAKE-MP3-CONTENT-1234567890"))
	reqUp.Header.Set("X-File-Name", "track 01.mp3")
	wUp := httptest.NewRecorder()
	mux.ServeHTTP(wUp, reqUp)
	if wUp.Code != http.StatusCreated {
		t.Fatalf("upload failed (%d): %s", wUp.Code, wUp.Body.String())
	}
	var upResp struct {
		Item media.Item `json:"item"`
	}
	if err := json.Unmarshal(wUp.Body.Bytes(), &upResp); err != nil || upResp.Item.ID == "" {
		t.Fatalf("invalid upload response: %s", wUp.Body.String())
	}

	// Verify HTTP Range serving on /media/file/{id}
	reqRange := httptest.NewRequest(http.MethodGet, "/media/file/"+upResp.Item.ID+"/track%2001.mp3", nil)
	reqRange.Header.Set("Range", "bytes=0-7")
	wRange := httptest.NewRecorder()
	mux.ServeHTTP(wRange, reqRange)
	if wRange.Code != http.StatusPartialContent || wRange.Body.String() != "FAKE-MP3" {
		t.Fatalf("expected 206 'FAKE-MP3', got %d %q", wRange.Code, wRange.Body.String())
	}

	// Verify HTTPS scheme propagates into /media.m3u when TLSEnabled is true
	cfg.TLSEnabled = true
	reqM3U := httptest.NewRequest(http.MethodGet, "https://192.168.1.44:8085/media.m3u", nil)
	reqM3U.Host = "192.168.1.44:8085"
	wM3U := httptest.NewRecorder()
	mux.ServeHTTP(wM3U, reqM3U)
	if wM3U.Code != http.StatusOK || !strings.Contains(wM3U.Body.String(), "https://192.168.1.44:8085/media/file/") {
		t.Fatalf("expected https URL in media.m3u (%d):\n%s", wM3U.Code, wM3U.Body.String())
	}

	// Add + list + M3U + delete internet radio station
	reqAdd := httptest.NewRequest(http.MethodPost, "/api/radio", strings.NewReader(`{"name":"Jazz FM Test","url":"https://example.org/jazz.aac","genre":"Jazz","country":"BG"}`))
	wAdd := httptest.NewRecorder()
	mux.ServeHTTP(wAdd, reqAdd)
	if wAdd.Code != http.StatusCreated {
		t.Fatalf("POST /api/radio failed (%d): %s", wAdd.Code, wAdd.Body.String())
	}
	reqRM3U := httptest.NewRequest(http.MethodGet, "/radio.m3u", nil)
	wRM3U := httptest.NewRecorder()
	mux.ServeHTTP(wRM3U, reqRM3U)
	if wRM3U.Code != http.StatusOK || !strings.Contains(wRM3U.Body.String(), "https://example.org/jazz.aac") {
		t.Fatalf("expected custom station in /radio.m3u:\n%s", wRM3U.Body.String())
	}

	// Status reports the current app version and Tier 4 counters
	reqSt := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	wSt := httptest.NewRecorder()
	mux.ServeHTTP(wSt, reqSt)
	body := wSt.Body.String()
	if !strings.Contains(body, `"version":"0.1.28"`) || !strings.Contains(body, `"tls_enabled":true`) || !strings.Contains(body, `"local_media_count":1`) {
		t.Fatalf("unexpected /api/status body: %s", body)
	}
}



// The radio directory endpoints must work against any mirror, so the test points
// the media package at a local fake instead of the real Radio Browser API.
func TestRadioDirectoryEndpoints(t *testing.T) {
	cfg, _, h, _ := setupTestServer(t, false)
	tmp := filepath.Dir(cfg.LibraryPath)
	media.SetDataDir(tmp)
	media.SetDefaultRadioCountry("TR")
	media.ResetRadioBrowserForTest()
	t.Cleanup(func() {
		media.SetRadioBrowserAutoRefresh(true)
		media.SetRadioBrowserServers(nil)
		media.SetDefaultRadioCountry("TR")
	})

	var queryMu sync.Mutex
	var upstreamQueries []string
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queryMu.Lock()
		upstreamQueries = append(upstreamQueries, r.URL.RawQuery)
		queryMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"stationuuid":"uuid-1","name":"Directory One","url":"https://example.org/one.mp3",
			 "url_resolved":"https://example.org/one.mp3","favicon":"https://example.org/one.png",
			 "tags":"jazz,smooth","country_code":"TR","codec":"MP3","bitrate":128,"votes":9},
			{"stationuuid":"uuid-2","name":"Directory Two","url":"https://example.org/two.mp3",
			 "url_resolved":"https://example.org/two.mp3","tags":"news","country_code":"DE",
			 "codec":"AAC","bitrate":96}
		]`))
	}))
	defer mirror.Close()
	media.SetRadioBrowserServers([]string{mirror.URL})

	mux := http.NewServeMux()
	mux.HandleFunc("/api/", h.HandleAPI)
	mux.HandleFunc("/radio.m3u", h.HandleRadioM3U)

	// Browse: country is passed through to the directory.
	reqBrowse := httptest.NewRequest(http.MethodGet, "/api/radio/browse?country=tr&q=jazz&limit=10", nil)
	wBrowse := httptest.NewRecorder()
	mux.ServeHTTP(wBrowse, reqBrowse)
	if wBrowse.Code != http.StatusOK {
		t.Fatalf("browse failed (%d): %s", wBrowse.Code, wBrowse.Body.String())
	}
	var browseResp struct {
		Stations []media.RadioStation `json:"stations"`
		Count    int                  `json:"count"`
	}
	if err := json.Unmarshal(wBrowse.Body.Bytes(), &browseResp); err != nil {
		t.Fatalf("invalid browse JSON: %v", err)
	}
	if browseResp.Count != 2 || browseResp.Stations[0].ID != "rb_uuid-1" {
		t.Fatalf("unexpected browse response: %+v", browseResp)
	}
	queryMu.Lock()
	browseQueryFound := false
	for _, raw := range upstreamQueries {
		values, err := url.ParseQuery(raw)
		if err == nil && values.Get("countrycode") == "TR" && values.Get("name") == "jazz" {
			browseQueryFound = true
			break
		}
	}
	queriesSnapshot := append([]string(nil), upstreamQueries...)
	queryMu.Unlock()
	if !browseQueryFound {
		t.Fatalf("expected a browse request with country/name filters, got %q", queriesSnapshot)
	}
	if browseResp.Stations[0].Genre == "" || browseResp.Stations[0].Builtin {
		t.Fatalf("unexpected station metadata: %+v", browseResp.Stations[0])
	}

	// Refresh: rebuilds and persists the catalog.
	reqRefresh := httptest.NewRequest(http.MethodPost, "/api/radio/catalog/refresh", nil)
	wRefresh := httptest.NewRecorder()
	mux.ServeHTTP(wRefresh, reqRefresh)
	if wRefresh.Code != http.StatusOK {
		t.Fatalf("refresh failed (%d): %s", wRefresh.Code, wRefresh.Body.String())
	}
	var refreshResp struct {
		Count   int            `json:"count"`
		Catalog map[string]any `json:"catalog"`
	}
	if err := json.Unmarshal(wRefresh.Body.Bytes(), &refreshResp); err != nil {
		t.Fatalf("invalid refresh JSON: %v", err)
	}
	if refreshResp.Count != 2 || refreshResp.Catalog["country"] != "TR" {
		t.Fatalf("unexpected refresh response (want the 2 fixture stations from %s): %+v", mirror.URL, refreshResp)
	}

	// The catalog now serves /api/radio and /radio.m3u without any network I/O.
	reqList := httptest.NewRequest(http.MethodGet, "/api/radio", nil)
	wList := httptest.NewRecorder()
	mux.ServeHTTP(wList, reqList)
	var listResp struct {
		Stations []media.RadioStation `json:"stations"`
		Count    int                  `json:"count"`
		Catalog  map[string]any       `json:"catalog"`
	}
	if err := json.Unmarshal(wList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("invalid list JSON: %v", err)
	}
	if listResp.Count != 2 || listResp.Catalog["country"] != "TR" {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	reqM3U := httptest.NewRequest(http.MethodGet, "/radio.m3u", nil)
	wM3U := httptest.NewRecorder()
	mux.ServeHTTP(wM3U, reqM3U)
	body := wM3U.Body.String()
	if !strings.Contains(body, "https://example.org/one.mp3") || !strings.Contains(body, `radio="true"`) {
		t.Fatalf("directory stations missing from radio.m3u:\n%s", body)
	}

	// Import pins the station into the saved list (served from the cache).
	reqImport := httptest.NewRequest(http.MethodPost, "/api/radio/import/uuid-2", nil)
	wImport := httptest.NewRecorder()
	mux.ServeHTTP(wImport, reqImport)
	if wImport.Code != http.StatusCreated {
		t.Fatalf("import failed (%d): %s", wImport.Code, wImport.Body.String())
	}
	if !strings.Contains(wImport.Body.String(), "example.org/two.mp3") {
		t.Fatalf("import response missing stream URL: %s", wImport.Body.String())
	}

	// Country switch is reported back.
	reqCountry := httptest.NewRequest(http.MethodPut, "/api/radio/country", strings.NewReader(`{"country":"DE"}`))
	wCountry := httptest.NewRecorder()
	mux.ServeHTTP(wCountry, reqCountry)
	if wCountry.Code != http.StatusOK || !strings.Contains(wCountry.Body.String(), `"country":"DE"`) {
		t.Fatalf("unexpected country response (%d): %s", wCountry.Code, wCountry.Body.String())
	}
}
