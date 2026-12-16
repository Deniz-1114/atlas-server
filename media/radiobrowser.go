package media

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Internet radio discovery is backed by the community Radio Browser directory
// (https://www.radio-browser.info), the same API family the Frekio app uses:
//
//  1. discover the current server pool by resolving all.api.radio-browser.info
//     and reverse-resolving every returned address (Radio Browser's documented
//     round-robin scheme), falling back to the well-known de1/de2/fi1/at1 hosts;
//  2. walk the pool in order until one mirror answers (8s connect / 12s total);
//  3. cache results for 6 hours, persisted to disk so an offline Android box
//     still serves the last known station list instead of coming up empty.
//
// Every upstream call is server-side, so there is no browser CORS/geo problem.

const (
	radioBrowserCacheFile  = "radio_browser_cache.json"
	radioBrowserCacheTTL   = 6 * time.Hour
	radioBrowserMaxStale   = 30 * 24 * time.Hour
	radioBrowserUserAgent  = "AtlasServer/1.3.0 (+https://github.com/Deniz-1114/atlas-server-android)"
	radioBrowserDefCountry = "TR"
	radioBrowserMaxLimit   = 300
	radioBrowserCatalogCap = 200
	radioBrowserTimeout    = 12 * time.Second
	radioBrowserServersTTL = 30 * time.Minute
)

// radioBrowserFallbackHosts are the bootstrap mirrors used when DNS discovery
// finds nothing (offline DNS, restricted network, or a rename upstream).
var radioBrowserFallbackHosts = []string{
	"de1.api.radio-browser.info",
	"de2.api.radio-browser.info",
	"fi1.api.radio-browser.info",
	"at1.api.radio-browser.info",
}

// RadioBrowserStation mirrors the subset of the Radio Browser station payload
// that Atlas Server keeps. Field names track the upstream JSON exactly.
type RadioBrowserStation struct {
	UUID        string `json:"stationuuid"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	URLResolved string `json:"url_resolved"`
	Homepage    string `json:"homepage"`
	Favicon     string `json:"favicon"`
	Tags        string `json:"tags"`
	Country     string `json:"country"`
	CountryCode string `json:"country_code"`
	State       string `json:"state"`
	Language    string `json:"language"`
	Codec       string `json:"codec"`
	Bitrate     int    `json:"bitrate"`
	Votes       int    `json:"votes"`
	ClickCount  int    `json:"clickcount"`
	HLS         int    `json:"hls"`
}

// StreamURL prefers the resolved URL (post-redirect target) like Frekio does.
func (s RadioBrowserStation) StreamURL() string {
	if u := strings.TrimSpace(s.URLResolved); u != "" {
		return u
	}
	return strings.TrimSpace(s.URL)
}

type radioBrowserDiskCache struct {
	FetchedAt time.Time             `json:"fetched_at"`
	Country   string                `json:"country"`
	Stations  []RadioBrowserStation `json:"stations"`
}

type radioBrowserCatalog struct {
	mu         sync.RWMutex
	loaded     bool
	loadedPath string    // cache file the in-memory stations came from
	loadedMod  time.Time // mtime of that file when it was read
	fromDisk   bool      // stations came from the cache (not from a live refresh)
	appliedSeq uint64    // ticket of the newest refresh applied to stations
	fetchedAt  time.Time
	country    string
	stations   []RadioBrowserStation
}

var (
	rbCatalog  radioBrowserCatalog
	rbServerMu sync.Mutex
	rbServers  []string
	rbServerAt time.Time

	// rbServersOverride lets tests pin the mirror list (package-internal).
	rbServersOverride []string

	rbRefreshMu  sync.Mutex
	rbRefreshing bool
	rbLastError  string
	rbLastTry    time.Time
	rbRefreshSeq uint64 // incrementing ticket handed to each refresh
)

// SetRadioBrowserServers pins the mirror list. Intended for tests; pass nil to
// restore normal DNS discovery.
func SetRadioBrowserServers(servers []string) {
	rbServerMu.Lock()
	rbServersOverride = append([]string(nil), servers...)
	rbServers = nil
	rbServerAt = time.Time{}
	rbServerMu.Unlock()
	// Tests pin a mirror to stay off the network. The radio catalog is process
	// global, so once anything has pointed it at explicit mirrors the automatic
	// background refresh must stay quiet for the rest of the run: a stray
	// in-flight fetch could otherwise race a later test's explicit refresh.
	if len(servers) > 0 {
		radioBrowserAutoRefreshEnabled = false
	}
}

// DefaultRadioCountry returns the configured country filter (ISO 3166-1 alpha-2).
func DefaultRadioCountry() string {
	rbCatalog.mu.RLock()
	cc := rbCatalog.country
	rbCatalog.mu.RUnlock()
	if cc == "" {
		return radioBrowserDefCountry
	}
	return cc
}

// SetDefaultRadioCountry overrides which country feeds the built-in radio list.
func SetDefaultRadioCountry(code string) {
	cc := strings.ToUpper(strings.TrimSpace(code))
	if len(cc) != 2 || !isAlpha2(cc) {
		cc = radioBrowserDefCountry
	}
	rbCatalog.mu.Lock()
	changed := rbCatalog.country != "" && rbCatalog.country != cc
	rbCatalog.country = cc
	rbCatalog.mu.Unlock()
	if changed {
		// Drop the cached list so the next refresh (or the caller's reload)
		// repopulates for the new country instead of serving a stale region.
		rbCatalog.mu.Lock()
		rbCatalog.stations = nil
		rbCatalog.fetchedAt = time.Time{}
		rbCatalog.mu.Unlock()
	}
}

func isAlpha2(s string) bool {
	for _, r := range s {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}

// --- Mirror discovery -------------------------------------------------------

func rbServerPool(ctx context.Context) []string {
	rbServerMu.Lock()
	if rbServersOverride != nil {
		servers := append([]string(nil), rbServersOverride...)
		rbServerMu.Unlock()
		return servers
	}
	if len(rbServers) > 0 && time.Since(rbServerAt) < radioBrowserServersTTL {
		servers := append([]string(nil), rbServers...)
		rbServerMu.Unlock()
		return servers
	}
	rbServerMu.Unlock()

	discovered := rbDiscoverServers(ctx)
	if len(discovered) == 0 {
		discovered = append([]string(nil), radioBrowserFallbackHosts...)
	}
	rand.Shuffle(len(discovered), func(i, j int) {
		discovered[i], discovered[j] = discovered[j], discovered[i]
	})

	rbServerMu.Lock()
	rbServers = discovered
	rbServerAt = time.Now()
	servers := append([]string(nil), rbServers...)
	rbServerMu.Unlock()
	return servers
}

// rbDiscoverServers resolves all.api.radio-browser.info and reverse-resolves each
// address, keeping hostnames that belong to the radio-browser.info domain.
func rbDiscoverServers(ctx context.Context) []string {
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	resolver := net.Resolver{}
	ips, err := resolver.LookupIPAddr(lookupCtx, "all.api.radio-browser.info")
	if err != nil {
		return nil
	}

	seen := make(map[string]bool, len(ips))
	var hosts []string
	for _, ip := range ips {
		revCtx, revCancel := context.WithTimeout(ctx, 3*time.Second)
		names, revErr := resolver.LookupAddr(revCtx, ip.IP.String())
		revCancel()
		if revErr != nil {
			continue
		}
		for _, name := range names {
			host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
			if host == "" || seen[host] {
				continue
			}
			if !strings.HasSuffix(host, ".api.radio-browser.info") {
				continue
			}
			seen[host] = true
			hosts = append(hosts, host)
		}
	}
	sort.Strings(hosts)
	return hosts
}

// --- Upstream calls ---------------------------------------------------------

func rbHTTPClient() *http.Client {
	return &http.Client{
		Timeout: radioBrowserTimeout,
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   8 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   8 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
			DisableKeepAlives:     false,
		},
	}
}

// rbMirrorEndpoint splits "host[:port]" from an optional "scheme://" prefix.
// Real mirrors are always bare hosts and therefore HTTPS; the explicit form
// exists so tests (and any http-only mirror) can be addressed.
func rbMirrorEndpoint(mirror, path string, query url.Values) (string, string) {
	scheme := "https"
	host := mirror
	if idx := strings.Index(mirror, "://"); idx >= 0 {
		scheme = mirror[:idx]
		host = mirror[idx+3:]
	}
	endpoint := &url.URL{Scheme: scheme, Host: host, Path: path}
	if query != nil {
		endpoint.RawQuery = query.Encode()
	}
	return scheme, endpoint.String()
}

func rbGetJSON(ctx context.Context, path string, query url.Values, out any) error {
	servers := rbServerPool(ctx)
	if len(servers) == 0 {
		return fmt.Errorf("no radio-browser mirrors available")
	}

	var lastErr error
	for _, host := range servers {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, target := rbMirrorEndpoint(host, path, query)
		reqCtx, cancel := context.WithTimeout(ctx, radioBrowserTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", radioBrowserUserAgent)
		req.Header.Set("Accept", "application/json")

		resp, err := rbHTTPClient().Do(req)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			cancel()
			lastErr = fmt.Errorf("radio-browser %s returned HTTP %d", host, resp.StatusCode)
			continue
		}
		decodeErr := json.NewDecoder(resp.Body).Decode(out)
		_ = resp.Body.Close()
		cancel()
		if decodeErr != nil {
			lastErr = decodeErr
			continue
		}
		// A healthy mirror answered; remember the working host first next time.
		rbServerMu.Lock()
		if rbServersOverride == nil {
			rbServers = append([]string{host}, servers...)
			rbServerAt = time.Now()
		}
		rbServerMu.Unlock()
		return nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("all radio-browser mirrors failed")
	}
	return fmt.Errorf("radio-browser unavailable: %w", lastErr)
}

// --- Sanitising -------------------------------------------------------------

// rbSanitize trims empty/duplicate/broken rows the way Frekio filters its
// results: no uuid, no name, or a non-http(s) stream URL means unusable.
func rbSanitize(in []RadioBrowserStation, limit int) []RadioBrowserStation {
	out := make([]RadioBrowserStation, 0, len(in))
	seenUUID := make(map[string]bool, len(in))
	seenURL := make(map[string]bool, len(in))
	for _, st := range in {
		st.UUID = strings.TrimSpace(st.UUID)
		st.Name = strings.Join(strings.Fields(st.Name), " ")
		if st.UUID == "" || st.Name == "" {
			continue
		}
		stream := st.StreamURL()
		if !isValidRadioURL(stream) {
			continue
		}
		if seenUUID[st.UUID] || seenURL[stream] {
			continue
		}
		seenUUID[st.UUID] = true
		seenURL[stream] = true
		st.URLResolved = stream
		st.URL = stream
		st.CountryCode = strings.ToUpper(strings.TrimSpace(st.CountryCode))
		st.Favicon = strings.TrimSpace(st.Favicon)
		if !isValidRadioURL(st.Favicon) {
			st.Favicon = ""
		}
		st.Homepage = strings.TrimSpace(st.Homepage)
		out = append(out, st)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// rbGenre turns the comma separated Radio Browser tag list into a short,
// chip-friendly genre label.
func rbGenre(tags string) string {
	parts := strings.Split(tags, ",")
	picked := make([]string, 0, 2)
	seen := make(map[string]bool, 2)
	for _, raw := range parts {
		tag := strings.TrimSpace(raw)
		if tag == "" || len(tag) > 24 {
			continue
		}
		key := strings.ToLower(tag)
		if seen[key] {
			continue
		}
		seen[key] = true
		if r := []rune(tag); len(r) > 0 {
			tag = strings.ToUpper(string(r[0])) + string(r[1:])
		}
		picked = append(picked, tag)
		if len(picked) == 2 {
			break
		}
	}
	if len(picked) == 0 {
		return "Radio"
	}
	return strings.Join(picked, " · ")
}

// rbToRadioStation converts a directory row into the station model used by
// /radio.m3u, /api/radio and the Android UI.
func rbToRadioStation(st RadioBrowserStation) RadioStation {
	out := ExportRadioStation(st)
	out.Builtin = true
	return out
}

// ExportRadioStation converts a directory row into the public station model
// without marking it as part of the built-in catalog. Search results use this
// so the UI can tell "already in my list" apart from "available to import".
func ExportRadioStation(st RadioBrowserStation) RadioStation {
	country := st.CountryCode
	if country == "" {
		country = strings.ToUpper(strings.TrimSpace(st.Country))
	}
	if len(country) > 8 {
		country = country[:8]
	}
	return RadioStation{
		ID:       "rb_" + st.UUID,
		Name:     st.Name,
		Genre:    rbGenre(st.Tags),
		Country:  country,
		URL:      st.StreamURL(),
		Logo:     st.Favicon,
		UUID:     st.UUID,
		Homepage: st.Homepage,
		Codec:    strings.ToUpper(strings.TrimSpace(st.Codec)),
		Bitrate:  st.Bitrate,
		Votes:    st.Votes,
		Enabled:  true,
	}
}

// SearchResultStations converts directory rows for the /api/radio/browse response.
func SearchResultStations(in []RadioBrowserStation) []RadioStation {
	out := make([]RadioStation, 0, len(in))
	for _, st := range in {
		out = append(out, ExportRadioStation(st))
	}
	return out
}

// --- Catalog (persisted, never blocks on the network) -----------------------

func rbCachePath() string {
	stateMu.RLock()
	dir := dataDirPath
	stateMu.RUnlock()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, radioBrowserCacheFile)
}

// rbCacheSignature identifies the current cache file contents. A missing file
// yields a "<path>|missing" marker so "no cache yet" is distinguishable from an
// empty but existing one.
func rbCacheSignature(path string) (string, time.Time) {
	if path == "" {
		return "", time.Time{}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return path + "|missing", time.Time{}
	}
	return path, fi.ModTime()
}

// rbEnsureLoaded refreshes the in-memory catalog from disk when the cache file
// is missing, new, or changed (another process, a restore, or an earlier
// refresh in this process). Callers must not hold rbCatalog.mu.
func rbEnsureLoaded() {
	path := rbCachePath()
	curPath, curMod := rbCacheSignature(path)

	rbCatalog.mu.RLock()
	veryFresh := rbCatalog.loaded && rbCatalog.fromDisk &&
		rbCatalog.loadedPath == curPath && rbCatalog.loadedMod.Equal(curMod)
	// Stations produced by a live refresh are authoritative: re-reading the cache
	// would only replace them with an older snapshot (or with nothing at all when
	// persisting failed, e.g. a read-only data dir).
	writtenHere := rbCatalog.loaded && !rbCatalog.fromDisk
	rbCatalog.mu.RUnlock()
	if veryFresh || writtenHere {
		return
	}

	rbCatalog.mu.Lock()
	defer rbCatalog.mu.Unlock()
	if rbCatalog.loaded && !rbCatalog.fromDisk {
		return
	}
	if rbCatalog.loaded && rbCatalog.fromDisk &&
		rbCatalog.loadedPath == curPath && rbCatalog.loadedMod.Equal(curMod) {
		return
	}
	if rbCatalog.country == "" {
		rbCatalog.country = radioBrowserDefCountry
	}
	rbCatalog.loaded = true
	rbCatalog.loadedPath = curPath
	rbCatalog.loadedMod = curMod
	rbCatalog.stations = nil
	rbCatalog.fetchedAt = time.Time{}

	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var cached radioBrowserDiskCache
	if json.Unmarshal(raw, &cached) != nil {
		return
	}
	if time.Since(cached.FetchedAt) > radioBrowserMaxStale {
		return
	}
	stations := rbSanitize(cached.Stations, 0)
	if len(stations) == 0 {
		return
	}
	rbCatalog.stations = stations
	rbCatalog.fetchedAt = cached.FetchedAt
	rbCatalog.fromDisk = true
	// The cached country is only used when this process has no opinion yet, so a
	// country change in Settings is not immediately reverted by the old cache.
	if rbCatalog.country == "" && cached.Country != "" {
		rbCatalog.country = cached.Country
	}
}

func rbPersistLocked(stations []RadioBrowserStation, country string, at time.Time) {
	path := rbCachePath()
	if path == "" {
		return
	}
	payload := radioBrowserDiskCache{FetchedAt: at, Country: country, Stations: stations}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

// RadioCatalog returns the cached directory stations for the configured
// country. It never performs network I/O, so /radio.m3u and /health stay fast
// and keep working offline.
func RadioCatalog() []RadioStation {
	rbEnsureLoaded()
	rbCatalog.mu.RLock()
	stations := make([]RadioBrowserStation, len(rbCatalog.stations))
	copy(stations, rbCatalog.stations)
	rbCatalog.mu.RUnlock()

	// Hidden directory stations are remembered by ID in the radio state, so the
	// toggle has to be applied here rather than stored on the cached rows.
	stateMu.RLock()
	ensureRadioLoadedLocked()
	hidden := make(map[string]bool, len(radioState.DisabledBuiltins))
	for _, id := range radioState.DisabledBuiltins {
		hidden[id] = true
	}
	stateMu.RUnlock()

	out := make([]RadioStation, 0, len(stations))
	for _, st := range stations {
		converted := rbToRadioStation(st)
		converted.Enabled = !hidden[converted.ID]
		out = append(out, converted)
	}
	return out
}

// RadioCatalogInfo reports the cache metadata for the UI and /api/radio.
func RadioCatalogInfo() map[string]any {
	rbEnsureLoaded()
	rbCatalog.mu.RLock()
	fetchedAt := rbCatalog.fetchedAt
	country := rbCatalog.country
	count := len(rbCatalog.stations)
	rbCatalog.mu.RUnlock()

	rbRefreshMu.Lock()
	refreshing, lastErr, lastTry := rbRefreshing, rbLastError, rbLastTry
	rbRefreshMu.Unlock()

	if country == "" {
		country = radioBrowserDefCountry
	}
	info := map[string]any{
		"country":     country,
		"count":       count,
		"refreshing":  refreshing,
		"ttl_seconds": int(radioBrowserCacheTTL.Seconds()),
		"stale":       fetchedAt.IsZero() || time.Since(fetchedAt) > radioBrowserCacheTTL,
	}
	if !fetchedAt.IsZero() {
		info["fetched_at"] = fetchedAt.UTC().Format(time.RFC3339)
		info["age_seconds"] = int(time.Since(fetchedAt).Seconds())
	}
	if !lastTry.IsZero() {
		info["last_attempt_at"] = lastTry.UTC().Format(time.RFC3339)
	}
	if lastErr != "" {
		info["last_error"] = lastErr
	}
	return info
}

func radioCatalogLen() int {
	rbCatalog.mu.RLock()
	defer rbCatalog.mu.RUnlock()
	return len(rbCatalog.stations)
}

// RadioCatalogStale reports whether the persisted catalog needs a refresh.
func RadioCatalogStale() bool {
	rbEnsureLoaded()
	rbCatalog.mu.RLock()
	defer rbCatalog.mu.RUnlock()
	return rbCatalog.fetchedAt.IsZero() || time.Since(rbCatalog.fetchedAt) > radioBrowserCacheTTL
}

// ReloadRadioCatalog drops the in-memory view so the next read re-reads disk
// (used after a backup restore or a data-dir change).
func ReloadRadioCatalog() {
	rbCatalog.mu.Lock()
	rbCatalog.loaded = false
	rbCatalog.fromDisk = false
	rbCatalog.loadedPath = ""
	rbCatalog.loadedMod = time.Time{}
	rbCatalog.stations = nil
	rbCatalog.fetchedAt = time.Time{}
	rbCatalog.mu.Unlock()
	// The next read re-reads whichever cache file the current data dir holds; the
	// country setting is intentionally preserved.
}

// RefreshRadioCatalog fetches the directory list for the configured country and
// persists it. Safe to call concurrently: a caller that arrives while a refresh
// is in flight waits for it (bounded by ctx) instead of issuing a second fetch.
func RefreshRadioCatalog(ctx context.Context, force bool) (int, error) {
	if !force && !RadioCatalogStale() {
		rbCatalog.mu.RLock()
		n := len(rbCatalog.stations)
		rbCatalog.mu.RUnlock()
		return n, nil
	}

	// A forced refresh (user pressed refresh, country changed, tests) always
	// performs its own fetch. It may run alongside an older implicit one; the
	// sequencing below makes sure the newest request's result is the one kept.
	// A non-forced caller instead waits for the in-flight refresh.
	if !force {
		waitStarted := time.Now()
		for {
			rbRefreshMu.Lock()
			running := rbRefreshing
			rbRefreshMu.Unlock()
			if !running {
				break
			}
			if err := ctx.Err(); err != nil {
				return radioCatalogLen(), err
			}
			if time.Since(waitStarted) > radioBrowserTimeout {
				return radioCatalogLen(), nil
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	rbRefreshMu.Lock()
	rbRefreshing = true
	refreshStarted := time.Now()
	rbRefreshSeq++
	mySeq := rbRefreshSeq
	rbLastTry = refreshStarted
	rbRefreshMu.Unlock()

	defer func() {
		rbRefreshMu.Lock()
		rbRefreshing = false
		rbRefreshMu.Unlock()
	}()

	country := DefaultRadioCountry()
	query := url.Values{}
	query.Set("hidebroken", "true")
	query.Set("order", "clickcount")
	query.Set("reverse", "true")
	query.Set("limit", fmt.Sprintf("%d", radioBrowserCatalogCap))
	if country != "" && country != "INT" {
		query.Set("countrycode", country)
	}

	var raw []RadioBrowserStation
	if err := rbGetJSON(ctx, "/json/stations/search", query, &raw); err != nil {
		rbRefreshMu.Lock()
		rbLastError = err.Error()
		rbRefreshMu.Unlock()
		return 0, err
	}
	stations := rbSanitize(raw, radioBrowserCatalogCap)
	if len(stations) == 0 {
		err := fmt.Errorf("radio-browser returned no usable stations for %s", country)
		rbRefreshMu.Lock()
		rbLastError = err.Error()
		rbRefreshMu.Unlock()
		return 0, err
	}

	now := time.Now()
	rbCatalog.mu.Lock()
	if rbCatalog.appliedSeq > mySeq {
		// A refresh that started after this one has already landed. The newest
		// request wins, so a slow earlier fetch cannot overwrite fresher data.
		stationsCount := len(rbCatalog.stations)
		rbCatalog.mu.Unlock()
		rbRefreshMu.Lock()
		rbLastError = ""
		rbRefreshMu.Unlock()
		return stationsCount, nil
	}
	rbCatalog.loaded = true
	rbCatalog.fromDisk = false
	rbCatalog.appliedSeq = mySeq
	rbCatalog.country = country
	rbCatalog.stations = stations
	rbCatalog.fetchedAt = now
	rbPersistLocked(stations, country, now)
	rbCatalog.loadedPath, rbCatalog.loadedMod = rbCacheSignature(rbCachePath())
	rbCatalog.mu.Unlock()

	rbRefreshMu.Lock()
	rbLastError = ""
	rbRefreshMu.Unlock()
	return len(stations), nil
}

// RefreshRadioCatalogAsync kicks a background refresh when the cache is stale.
// radioBrowserAutoRefreshEnabled lets tests mute the implicit refresh that
// ListRadioStations() triggers; production keeps it on.
var radioBrowserAutoRefreshEnabled = true

// SetRadioBrowserAutoRefresh enables or disables the implicit background refresh
// performed when the catalog is stale. Only tests should turn it off, so fake
// mirrors observe a single, deterministic request.
func SetRadioBrowserAutoRefresh(enabled bool) {
	radioBrowserAutoRefreshEnabled = enabled
}

// ResetRadioBrowserForTest clears the cached catalog and mutes the implicit
// background refresh so a test can drive the directory deterministically.
func ResetRadioBrowserForTest() {
	SetRadioBrowserAutoRefresh(false)
	ReloadRadioCatalog()
}

func RefreshRadioCatalogAsync() {
	if !radioBrowserAutoRefreshEnabled {
		return
	}
	if !RadioCatalogStale() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		_, _ = RefreshRadioCatalog(ctx, true)
	}()
}

// --- Search / browse / import ----------------------------------------------

// SearchRadioBrowser queries the directory. country may be empty for worldwide.
func SearchRadioBrowser(ctx context.Context, country, tag, term string, limit int) ([]RadioBrowserStation, error) {
	query := url.Values{}
	query.Set("hidebroken", "true")
	query.Set("order", "clickcount")
	query.Set("reverse", "true")
	if limit <= 0 || limit > radioBrowserMaxLimit {
		limit = 100
	}
	query.Set("limit", fmt.Sprintf("%d", limit))

	cc := strings.ToUpper(strings.TrimSpace(country))
	if cc != "" && cc != "ALL" && cc != "WORLD" {
		query.Set("countrycode", cc)
	}
	if t := strings.TrimSpace(tag); t != "" {
		query.Set("tag", t)
	}
	if q := strings.TrimSpace(term); q != "" {
		query.Set("name", q)
		// A single character search is rejected upstream as too broad.
		if len([]rune(q)) < 2 && cc == "" {
			return nil, fmt.Errorf("search term must be at least 2 characters")
		}
	}

	var raw []RadioBrowserStation
	if err := rbGetJSON(ctx, "/json/stations/search", query, &raw); err != nil {
		return nil, err
	}
	return rbSanitize(raw, limit), nil
}

// LookupRadioBrowserStation fetches one station by uuid.
func LookupRadioBrowserStation(ctx context.Context, uuid string) (RadioBrowserStation, error) {
	clean := strings.TrimSpace(uuid)
	if clean == "" || strings.ContainsAny(clean, "/?# ") {
		return RadioBrowserStation{}, fmt.Errorf("invalid station uuid")
	}
	// Prefer a hit from the persisted catalog (no extra network round trip).
	rbEnsureLoaded()
	rbCatalog.mu.RLock()
	for _, st := range rbCatalog.stations {
		if st.UUID == clean {
			rbCatalog.mu.RUnlock()
			return st, nil
		}
	}
	rbCatalog.mu.RUnlock()

	var raw []RadioBrowserStation
	if err := rbGetJSON(ctx, "/json/stations/byuuid/"+url.PathEscape(clean), nil, &raw); err != nil {
		return RadioBrowserStation{}, err
	}
	stations := rbSanitize(raw, 1)
	if len(stations) == 0 {
		return RadioBrowserStation{}, os.ErrNotExist
	}
	return stations[0], nil
}

// ReportRadioBrowserClick tells the directory that a station was played, which
// feeds its popularity ordering. Fire-and-forget: failures are ignored.
func ReportRadioBrowserClick(ctx context.Context, uuid string) {
	clean := strings.TrimSpace(uuid)
	if clean == "" || strings.ContainsAny(clean, "/?# ") {
		return
	}
	go func() {
		clickCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rbGetJSON(clickCtx, "/json/url/"+url.PathEscape(clean), nil, new(json.RawMessage))
	}()
}

// ImportRadioBrowserStation pins a directory station into the user's radio list.
func ImportRadioBrowserStation(ctx context.Context, uuid string) (RadioStation, error) {
	st, err := LookupRadioBrowserStation(ctx, uuid)
	if err != nil {
		return RadioStation{}, err
	}
	converted := rbToRadioStation(st)
	return AddCustomRadioStation(converted.Name, converted.URL, converted.Genre, converted.Country, converted.Logo)
}
