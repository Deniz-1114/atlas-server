package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/webdav"

	"anthology-dav/auth"
	"anthology-dav/config"
	"anthology-dav/live"
	"anthology-dav/media"
	"anthology-dav/providers"
	"anthology-dav/stream"
	"anthology-dav/vfs"
	"anthology-dav/stremio"
	"anthology-dav/web"
)

// Options configures an Anthology HTTP/WebDAV server instance.
type Options struct {
	Host           string
	Port           int
	DataDir        string
	WatchlistPath  string
	LibraryPath    string
	PublicURL      string
	MultiUser      bool
	DBPath         string
	AccessUsername string
	AccessPassword string
	AdminToken     string
	IPAllowlist    string
	AuthRateLimit  bool
	TLSEnabled     bool
	ExtraMediaDir  string
}

// Instance represents a running Anthology server.
type Instance struct {
	mu      sync.Mutex
	srv     *http.Server
	ln      net.Listener
	cfg     *config.Config
	cancel  context.CancelFunc
	running bool
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

// Start binds and starts the Anthology HTTP/WebDAV server without blocking.
func Start(opts Options) (*Instance, error) {
	cfg := config.Get()
	host := strings.TrimSpace(opts.Host)
	if host == "" {
		host = config.DefaultHost
	}
	port := opts.Port
	if port <= 0 {
		port = config.DefaultPort
	}

	cfg.TLSEnabled = opts.TLSEnabled
	cfg.AdminTokenActive = strings.TrimSpace(opts.AdminToken) != ""
	cfg.SetBind(host, port)
	if opts.PublicURL != "" {
		cfg.SetPublicURL(opts.PublicURL)
	}
	if opts.DataDir != "" {
		_ = os.MkdirAll(opts.DataDir, 0755)
		if opts.DBPath == "" && strings.TrimSpace(os.Getenv("DB_PATH")) == "" {
			cfg.DBPath = filepath.Join(opts.DataDir, "anthology.db")
		}
		if opts.WatchlistPath == "" {
			cfg.WatchlistPath = filepath.Join(opts.DataDir, "watchlist.json")
		}
		if opts.LibraryPath == "" {
			cfg.LibraryPath = filepath.Join(opts.DataDir, "library.json")
		}
		live.SetEPGCacheDir(filepath.Join(opts.DataDir, "epg"))
		live.SetDataDir(opts.DataDir)
		media.SetDataDir(opts.DataDir)
	}
	media.SetExtraMediaDir(opts.ExtraMediaDir)
	if opts.WatchlistPath != "" {
		cfg.WatchlistPath = opts.WatchlistPath
	}
	if opts.LibraryPath != "" {
		cfg.LibraryPath = opts.LibraryPath
	}
	if opts.MultiUser {
		cfg.MultiUser = true
	}
	if opts.DBPath != "" {
		cfg.DBPath = opts.DBPath
	}

	if cfg.MultiUser {
		if _, err := auth.InitDB(cfg.DBPath); err != nil {
			return nil, fmt.Errorf("failed to initialize SQLite database (%s): %w", cfg.DBPath, err)
		}
		log.Printf("[AUTH] Multi-user mode ENABLED with database: %s", cfg.DBPath)
	} else {
		log.Printf("[AUTH] Single-user / local mode (no login required, using %s)", cfg.LibraryPath)
	}

	_ = config.Watchlist().Load()
	_ = config.Library().Load()
	go func() { _ = config.LoadRemoteConfig() }()

	cache := vfs.NewMemoryCache()
	virtualFS := vfs.NewAnthologyVFS(cfg, cache)
	proxyHandler := stream.NewProxyHandler(cfg, cache)
	multiResolver := stream.NewMultiResolver(proxyHandler)

	virtualFS.SetSourceDiscoverer(func(ctx context.Context, mediaType string, tmdbID int, title, origTitle, year string, season, episode int) []vfs.VFSDiscoveredSource {
		found := multiResolver.DiscoverSources(ctx, mediaType, tmdbID, title, origTitle, year, season, episode)
		out := make([]vfs.VFSDiscoveredSource, 0, len(found))
		for _, f := range found {
			out = append(out, vfs.VFSDiscoveredSource{
				ProviderID:         f.ProviderID,
				ProviderName:       f.ProviderName,
				Quality:            f.Quality,
				AudioType:          f.AudioType,
				AudioLabel:         f.AudioLabel,
				AvailableQualities: f.AvailableQualities,
			})
		}
		return out
	})
	virtualFS.SetSubtitleResolver(func(ctx context.Context, mediaType string, tmdbID int, title, origTitle, year string, season, episode int, lang, format string) ([]byte, error) {
		return multiResolver.ResolveSubtitle(ctx, mediaType, tmdbID, title, origTitle, year, season, episode, "", lang, format)
	})
	liveMgr := live.NewManager()
	virtualFS.SetLiveChannelLister(func(ctx context.Context) []vfs.VFSLiveChannel {
		channels := live.GetVisibleChannels(ctx)
		out := make([]vfs.VFSLiveChannel, 0, len(channels))
		for _, ch := range channels {
			grp := ch.CleanGroup
			if ch.Favorite && ch.CustomGroup == "" {
				grp = live.FavoriteGroupLabel
			}
			out = append(out, vfs.VFSLiveChannel{
				ID:         ch.ID,
				Name:       ch.Name,
				CleanGroup: grp,
			})
		}
		return out
	})
	webHandler := web.NewHandler(cfg, cache, multiResolver)
	webHandler.SetLiveServices(liveMgr, proxyHandler)

	// Background prewarm of TMDB seasons & alternative titles for existing library items
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		for _, it := range config.Library().All() {
			itemCopy := it
			if len(itemCopy.Seasons) == 0 || len(itemCopy.AltTitles) == 0 {
				providers.PrewarmLibraryItemMetadata(ctx, &itemCopy)
			}
		}
	}()

	// Background prewarm of Turkish EPG
	go func() {
		time.Sleep(2 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		_ = live.GetEPGNowNext(ctx, "")
	}()

	davHandler := &webdav.Handler{
		Prefix:     "/dav",
		FileSystem: virtualFS,
		LockSystem: webdav.NewMemLS(),
		Logger: func(r *http.Request, err error) {
			if err != nil && !os.IsNotExist(err) {
				log.Printf("[WEBDAV] %s %s -> %v", r.Method, r.URL.Path, err)
			}
		},
	}

	var authedDavHandler http.Handler = davHandler
	if cfg.MultiUser {
		authedDavHandler = auth.WebDAVAuthMiddleware(cfg, davHandler)
	}

	mux := http.NewServeMux()

	mux.HandleFunc("/dav", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dav/", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/dav/", func(w http.ResponseWriter, r *http.Request) {
		lowPath := strings.ToLower(strings.TrimSuffix(r.URL.Path, "/"))
		isMediaFile := strings.HasSuffix(lowPath, ".strm") || strings.HasSuffix(lowPath, ".vtt") || strings.HasSuffix(lowPath, ".srt") || strings.HasSuffix(lowPath, ".m3u")
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !isMediaFile {
			q := r.URL.Query()
			if strings.HasPrefix(lowPath, "/dav/canli_tv") {
				webHandler.HandleLiveM3U(w, r)
				return
			}
			if strings.HasPrefix(lowPath, "/dav/filmler") {
				q.Set("type", "movie")
			} else if strings.HasPrefix(lowPath, "/dav/diziler") {
				q.Set("type", "series")
			} else if strings.HasPrefix(lowPath, "/dav/animeler") {
				q.Set("type", "anime")
			}
			r.URL.RawQuery = q.Encode()
			webHandler.HandlePlaylistM3U(w, r)
			return
		}
		ctx := context.WithValue(r.Context(), vfs.RequestHostKey, r.Host)
		authedDavHandler.ServeHTTP(w, r.WithContext(ctx))
	})

	// Stremio addon (manifest, catalog, meta, stream, subtitles). Stremio renders
	// the stream resource as a picker, which is how a viewer can switch between
	// channel/provider sources. Declared here because /stream/ dispatches to it.
	stremioHandler := stremio.NewHandler("", multiResolver)

	// Stream and resolver endpoints
	mux.HandleFunc("/stream/resolve", multiResolver.HandleResolve)
	mux.HandleFunc("/stream/", func(w http.ResponseWriter, r *http.Request) {
		// Stremio's stream resource lives at the same path shape as the media
		// proxy (/stream/{type}/{id}), and the addon is installed from whatever
		// root Stremio picked. Delegate its three content types so neither handler
		// has to guess from the URL. Everything else stays with the proxy.
		if isStremioStreamPath(r.URL.EscapedPath()) {
			stremioHandler.ServeHTTP(w, r)
			return
		}
		proxyHandler.HandleStream(w, r)
	})
	mux.HandleFunc("/sub/resolve", multiResolver.HandleSubResolve)
	mux.HandleFunc("/sub/", proxyHandler.HandleSub)
	mux.HandleFunc("/proxy/media", proxyHandler.HandleProxyMedia)

	// Live TV & EPG endpoints
	mux.HandleFunc("/live/stream", webHandler.HandleLiveStream)
	mux.HandleFunc("/live.m3u", webHandler.HandleLiveM3U)
	mux.HandleFunc("/live.m3u8", webHandler.HandleLiveM3U)
	mux.HandleFunc("/guide.xml.gz", webHandler.HandleGuideXML)
	mux.HandleFunc("/guide.xml", webHandler.HandleGuideXML)

	// VLC / M3U Playlist endpoints
	mux.HandleFunc("/playlist.m3u", webHandler.HandlePlaylistM3U)
	mux.HandleFunc("/playlist.m3u8", webHandler.HandlePlaylistM3U)

	// Local Media & Music Server + Internet Radio endpoints
	mux.HandleFunc("/media.m3u", webHandler.HandleMediaM3U)
	mux.HandleFunc("/media.m3u8", webHandler.HandleMediaM3U)
	mux.HandleFunc("/media/file/", webHandler.HandleMediaFile)
	mux.HandleFunc("/radio.m3u", webHandler.HandleRadioM3U)
	mux.HandleFunc("/radio.m3u8", webHandler.HandleRadioM3U)

	// Both mounts are needed. Stremio resolves every resource relative to the URL
	// the manifest was installed from: from /stremio/manifest.json it asks for
	// /stremio/catalog/..., and from /manifest.json it asks for /catalog/.... A
	// manifest that loads and then 404s its catalogs looks like a CORS failure in
	// the browser, because a 404 body carries no Access-Control-Allow-Origin.
	mux.HandleFunc("/stremio/", func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/stremio")
		stremioHandler.ServeHTTP(w, r)
	})
	mux.HandleFunc("/manifest.json", stremioHandler.ServeHTTP)
	mux.HandleFunc("/catalog/", stremioHandler.ServeHTTP)
	mux.HandleFunc("/meta/", stremioHandler.ServeHTTP)
	mux.HandleFunc("/subtitles/", stremioHandler.ServeHTTP)

	// API endpoints
	mux.HandleFunc("/api/", webHandler.HandleAPI)

	// Health endpoint
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		all := providers.All()
		libCount := len(config.Library().All())
		liveCount := len(live.GetChannels(r.Context()))
		liveStats := live.GetCatalogStats()
		localMediaCount := len(media.ListItems(""))
		radioCount := media.CountEnabledRadioStations()
		lan := config.DetectLANAddressesWithScheme(cfg.Port, cfg.TLSEnabled)
		var provList []map[string]string
		for _, p := range all {
			provList = append(provList, map[string]string{
				"id":   p.ID(),
				"name": p.Name(),
				"dav":  fmt.Sprintf("%s/dav/%s/", lan.PrimaryURL, vfs.SanitizeFileName(p.Name())),
			})
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":                     "ok",
			"version":                    config.AppVersion,
			"tls_enabled":                cfg.TLSEnabled,
			"admin_token_required":       cfg.AdminTokenActive,
			"provider_count":             len(all),
			"library_count":              libCount,
			"live_channels_count":        liveCount,
			"extra_backups_count":        liveStats.ExtraBackups,
			"extra_channels_count":       liveStats.ExtraChannels,
			"active_extra_sources_count": liveStats.ActiveSources,
			"local_media_count":          localMediaCount,
			"radio_stations_count":       radioCount,
			"webdav_url":                 lan.PrimaryURL + "/dav/",
			"live_webdav_url":            lan.PrimaryURL + "/dav/" + vfs.FolderLiveTV + "/",
			"playlist_url":               lan.PrimaryURL + "/playlist.m3u",
			"live_playlist_url":          lan.PrimaryURL + "/live.m3u",
			"media_playlist_url":         lan.PrimaryURL + "/media.m3u",
			"radio_playlist_url":         lan.PrimaryURL + "/radio.m3u",
			"epg_url":                    lan.PrimaryURL + "/guide.xml.gz",
			"web_ui_url":                 lan.PrimaryURL + "/",
			"lan":                        lan,
			"providers":                  provList,
		})
	})

	// Root, Static Assets and Web UI handler
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/logo.png" || r.URL.Path == "/favicon.ico" || strings.HasPrefix(r.URL.Path, "/assets/") {
			webHandler.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/playlist.m3u" || r.URL.Path == "/playlist.m3u8" {
			webHandler.HandlePlaylistM3U(w, r)
			return
		}
		if r.URL.Path == "/live.m3u" || r.URL.Path == "/live.m3u8" {
			webHandler.HandleLiveM3U(w, r)
			return
		}
		if r.URL.Path == "/guide.xml.gz" || r.URL.Path == "/guide.xml" {
			webHandler.HandleGuideXML(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/dav") {
			ctx := context.WithValue(r.Context(), vfs.RequestHostKey, r.Host)
			authedDavHandler.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api") {
			webHandler.HandleAPI(w, r)
			return
		}
		http.NotFound(w, r)
	})

	loggingHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		// Track who is connected before serving: the player asking for a manifest
		// or a segment is a connected client, and this is the only place that sees
		// every such request.
		noteClientRequest(r)
		mux.ServeHTTP(sw, r)
		dur := time.Since(start)
		if strings.HasPrefix(r.URL.Path, "/stream") || strings.HasPrefix(r.URL.Path, "/live") || strings.HasPrefix(r.URL.Path, "/media") || strings.HasPrefix(r.URL.Path, "/radio") || strings.HasPrefix(r.URL.Path, "/proxy") || strings.HasPrefix(r.URL.Path, "/playlist") || (strings.HasPrefix(r.URL.Path, "/dav") && r.Method != "PROPFIND") {
			log.Printf("[REQ] %s %s -> %d (%v) Range=%q UA=%s", r.Method, r.URL.RequestURI(), sw.code, dur, r.Header.Get("Range"), r.UserAgent())
		}
	})

	allowedNets, err := auth.ParseIPAllowlist(opts.IPAllowlist)
	if err != nil {
		return nil, err
	}

	var tlsCert tls.Certificate
	var tlsInfo TLSCertInfo
	if opts.TLSEnabled {
		tlsDataDir := opts.DataDir
		if tlsDataDir == "" {
			tlsDataDir = filepath.Dir(cfg.LibraryPath)
		}
		tlsCert, tlsInfo, err = EnsureTLSCertificate(tlsDataDir)
		if err != nil {
			return nil, fmt.Errorf("HTTPS/TLS initialization failed: %w", err)
		}
	}

	rawLn, err := net.Listen("tcp", cfg.Addr())
	if err != nil {
		return nil, err
	}
	var ln net.Listener = rawLn
	if opts.TLSEnabled {
		tlsCfg := &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{tlsCert},
		}
		ln = tls.NewListener(rawLn, tlsCfg)
		certMode := "self-signed"
		if tlsInfo.Custom {
			certMode = "custom"
		}
		log.Printf("[TLS] HTTPS enabled (%s cert, SHA-256 %s, %d SANs)", certMode, tlsInfo.FingerprintSHA256, len(tlsInfo.SANs))
	}

	var sharedLimiter *auth.AuthRateLimiter
	if opts.AuthRateLimit {
		sharedLimiter = auth.NewAuthRateLimiter(0, 0, 0)
	}

	var requestHandler http.Handler = loggingHandler
	if tok := strings.TrimSpace(opts.AdminToken); tok != "" {
		requestHandler = auth.AdminTokenMiddleware(tok, sharedLimiter, requestHandler)
		log.Printf("[AUTH] Admin API token enabled (mutating API & WebDAV routes require X-Atlas-Token or Bearer)")
	}
	if opts.AccessUsername != "" && opts.AccessPassword != "" {
		requestHandler = auth.LANBasicAuthMiddlewareWithLimiter(opts.AccessUsername, opts.AccessPassword, sharedLimiter, requestHandler)
	}
	if len(allowedNets) > 0 {
		requestHandler = auth.IPAllowlistMiddleware(allowedNets, requestHandler)
		log.Printf("[AUTH] LAN IP allowlist enabled (%d rule(s)); loopback always allowed", len(allowedNets))
	}
	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           requestHandler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	bgCtx, bgCancel := context.WithCancel(context.Background())
	inst := &Instance{
		srv:     srv,
		ln:      ln,
		cfg:     cfg,
		cancel:  bgCancel,
		running: true,
	}
	live.StartAutoRefreshLoop(bgCtx)
	// Warm the internet-radio directory from its persisted cache and refresh it
	// in the background when stale, so /radio.m3u stays responsive at startup.
	media.RefreshRadioCatalogAsync()

	lan := config.DetectLANAddressesWithScheme(cfg.Port, cfg.TLSEnabled)
	log.Printf("================================================================")
	log.Printf("Atlas Server v%s started on %s", config.AppVersion, cfg.BaseURL)
	log.Printf("Web UI (Local):       %s/", cfg.BaseURL)
	log.Printf("Web UI (LAN/Tablet):  %s/", lan.PrimaryURL)
	log.Printf("WebDAV Root (LAN):    %s/dav/", lan.PrimaryURL)
	log.Printf("VLC M3U Playlist:     %s/playlist.m3u", lan.PrimaryURL)
	log.Printf("Live TV M3U Playlist: %s/live.m3u", lan.PrimaryURL)
	log.Printf("Local Media Playlist: %s/media.m3u", lan.PrimaryURL)
	log.Printf("Internet Radio M3U:   %s/radio.m3u", lan.PrimaryURL)
	log.Printf("XMLTV EPG Guide:      %s/guide.xml.gz", lan.PrimaryURL)
	log.Printf("Registered Providers: %d", providers.Count())
	log.Printf("Library Items Count:  %d", len(config.Library().All()))
	logCtx, logCancel := context.WithTimeout(context.Background(), 6*time.Second)
	startupChannels := live.GetChannels(logCtx)
	logCancel()
	startupStats := live.GetCatalogStats()
	log.Printf("Live TV Channels:     %d (base: %d, +%d extra, +%d backup mirrors)", len(startupChannels), startupStats.BaseChannels, startupStats.ExtraChannels, startupStats.ExtraBackups)
	log.Printf("================================================================")

	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("[ERR] Server stopped unexpectedly: %v", err)
		}
		inst.mu.Lock()
		inst.running = false
		inst.mu.Unlock()
	}()

	return inst, nil
}

// Stop gracefully shuts down the running server.
func (i *Instance) Stop() error {
	if i == nil {
		return nil
	}
	i.mu.Lock()
	if !i.running || i.srv == nil {
		i.mu.Unlock()
		return nil
	}
	srv := i.srv
	cancelFn := i.cancel
	i.cancel = nil
	i.running = false
	i.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

// IsRunning returns whether the server is actively serving requests.
func (i *Instance) IsRunning() bool {
	if i == nil {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.running
}

// BaseURL returns the configured base URL.
func (i *Instance) BaseURL() string {
	if i == nil || i.cfg == nil {
		return ""
	}
	return i.cfg.BaseURL
}

// LANURL returns the detected LAN URL for external clients.
func (i *Instance) LANURL() string {
	if i == nil || i.cfg == nil {
		return ""
	}
	return config.DetectLANAddressesWithScheme(i.cfg.Port, i.cfg.TLSEnabled).PrimaryURL
}

// noteClientRequest feeds the connected-player log (see live.NoteClientRequest).
// Only the endpoints a player actually polls are counted, so a browser sitting on
// the dashboard does not look like a player.
func noteClientRequest(r *http.Request) {
	if r == nil {
		return
	}
	path := r.URL.Path
	if path == "/clients" || path == "/api/clients" {
		return
	}
	isPlayback := strings.HasPrefix(path, "/live/stream") ||
		strings.HasPrefix(path, "/stream") ||
		strings.HasPrefix(path, "/media") ||
		strings.HasPrefix(path, "/radio") ||
		path == "/live.m3u" || path == "/live.m3u8" ||
		strings.HasPrefix(path, "/playlist")
	if !isPlayback {
		return
	}
	ip := clientIPFromRequest(r)
	channelID := strings.TrimSpace(r.URL.Query().Get("id"))
	if channelID == "" {
		channelID = strings.TrimSpace(r.URL.Query().Get("channel"))
	}
	channelName := ""
	if channelID != "" {
		channelName = cachedChannelName(r.Context(), channelID, &channelID)
	}
	live.NoteClientRequest(ip, r.UserAgent(), path, channelID, channelName)
}

// isStremioStreamPath reports whether a /stream/... request is Stremio's stream
// resource rather than the media proxy's. Stremio resource URLs have a known
// content type, an Atlas-prefixed ID, and a .json suffix; proxy URLs do not.
func isStremioStreamPath(path string) bool {
	if !strings.HasPrefix(path, "/stream/") {
		return false
	}
	seg := strings.TrimPrefix(path, "/stream/")
	separator := strings.Index(seg, "/")
	if separator <= 0 || separator == len(seg)-1 {
		return false
	}
	resourceType, resourceID := seg[:separator], seg[separator+1:]
	// Stremio clients and reverse proxies do not all preserve reserved characters
	// in path IDs the same way. Decode the resource ID before dispatch and parsing.
	if decoded, err := url.PathUnescape(resourceID); err == nil {
		resourceID = decoded
	}
	if !strings.Contains(resourceID, "atlas:") || !strings.HasSuffix(resourceID, ".json") {
		return false
	}
	switch resourceType {
	case "movie", "series", "anime", "tv", "other":
		return true
	default:
		return false
	}
}

// Channel names for the client log are memoised: a player asks for a segment
// every few seconds and the id->name lookup walks the whole catalog, which is
// far too much work to repeat per segment.
var (
	clientChannelNamesMu sync.Mutex
	clientChannelNames   = make(map[string]string, 64)
)

func cachedChannelName(ctx context.Context, id string, canonical *string) string {
	clientChannelNamesMu.Lock()
	name, ok := clientChannelNames[id]
	clientChannelNamesMu.Unlock()
	if ok {
		return name
	}
	var found string
	if ch := live.FindChannel(ctx, id); ch != nil {
		if canonical != nil {
			*canonical = ch.ID
		}
		found = ch.Name
	}
	clientChannelNamesMu.Lock()
	if len(clientChannelNames) < 512 {
		clientChannelNames[id] = found
	}
	clientChannelNamesMu.Unlock()
	return found
}

// clientIPFromRequest prefers the proxied address when the server sits behind
// one, and falls back to the socket address.
func clientIPFromRequest(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if first, _, found := strings.Cut(xff, ","); found {
			return strings.TrimSpace(first)
		}
		return xff
	}
	if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
		return real
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}
