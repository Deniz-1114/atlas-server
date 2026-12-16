package live

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"anthology-dav/providers"
)

// Bulgarian live TV from Seir Sanduk, currently served from seirsanduk.us.
//
// The site exposes two different URLs per channel and they are not interchangeable:
//
//	https://www.seirsanduk.us/<slug>-online   the public channel page (links only)
//	https://www.seirsanduk.us/?id=<slug>      the player page, which embeds a
//	                                              jwplayer `file:"https://….m3u8?e=…&hash=…"`
//
// Only the second one carries a stream, and its URL is a *signed, expiring* CDN link
// (the `e` parameter is an expiry timestamp and `hash` is the signature); it stops
// working after roughly two hours. Scraping the -online page therefore never yields a
// playable URL, which is why an earlier version of this file produced dead channels.
//
// We keep the channel's -online page as the channel's "stream URL" in the catalog (so
// the entry survives a restart) and resolve it to a fresh signed CDN URL when playback
// starts, caching the signed URL until shortly before it expires. The approach mirrors
// hjelev/bgtv-stremio, which solves the same problem for Stremio.

const (
	bgTVUpstream  = "https://www.seirsanduk.us"
	bgTVReferer   = bgTVUpstream + "/"
	bgTVUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

	// The channel list changes rarely and the site throttles aggressive crawlers.
	bgTVListTTL      = 3 * time.Hour
	bgTVListStaleTTL = 24 * time.Hour
	// Re-scrape this long before the signed URL expires, and keep serving the last
	// good URL for a while when the site is unreachable.
	bgTVStreamRenewMargin = 10 * time.Minute
	bgTVStreamDefaultTTL  = 30 * time.Minute
	bgTVStreamStaleTTL    = 4 * time.Hour
	// Don't hit the same channel page more often than this (the site answers 503).
	bgTVScrapeCooldown = 3 * time.Second
	bgTVFetchTimeout   = 10 * time.Second
)

var (
	bgTVAnchorRE = regexp.MustCompile(`(?is)<a\b[^>]*href=["']([^"']*/([a-z0-9-]+)-online/?)[\"'][^>]*>(.*?)</a>`)
	bgTVImgRE    = regexp.MustCompile(`(?is)<img\b[^>]*src=["']([^"']+)["']`)
	bgTVTagRE    = regexp.MustCompile(`(?is)<[^>]+>`)
	// The player configuration a player page writes, e.g. file:"https://…"].
	// The quotes are optional and the colon may be followed by no space,
	// because the same field is written as file:"x" and file: "x" and file:x.
	bgTVFileRE = regexp.MustCompile(`(?i)\b(?:file|src|source|url)\s*[:=]\s*["']?([^"'\s<>]+\.m3u8[^"'\s<>]*)`)
	// Any absolute .m3u8 on the page. The quotes are optional because players
	// assign the manifest to an object field as often as they put it in an
	// attribute: iframe.src="https://…/index.m3u8" and url:https://… both occur,
	// and the escaped-slash form (https:\/\/…) appears inside scripts.
	bgTVM3URE = regexp.MustCompile(`(?i)["']?(https?:\\?/\\?/[^"'\s<>]+\\.m3u8[^"'\s<>]*)["']?`)

	errNotBGTVPage = errors.New("not a supported seirsanduk channel page")
)

const bgTVScraperID = "bgtv_seirsanduk"

// bgTVHeaders are the headers the upstream expects: the site checks the UA and the
// CDN mirrors check the Referer.
func bgTVHeaders() map[string]string {
	return map[string]string{
		"User-Agent": bgTVUserAgent,
		"Referer":    bgTVReferer,
		"Accept":     "*/*",
	}
}

// discoverBGTVM3U lists every channel as an entry whose URL is the channel page.
// The resolver recognises those URLs and swaps in a freshly signed CDN URL.
func discoverBGTVM3U(ctx context.Context, client *http.Client) (string, error) {
	if cached, ok := bgTVListSnapshot(false); ok {
		return cached, nil
	}
	body, err := fetchBGTV(ctx, client, bgTVUpstream+"/")
	if err != nil {
		if stale, ok := bgTVListSnapshot(true); ok {
			log.Printf("[LIVE] seirsanduk channel list unavailable (%v); using cached list", err)
			return stale, nil
		}
		return "", err
	}
	content := parseBGTVChannelList(body, bgTVUpstream)
	if !strings.Contains(content, "#EXTINF") {
		if stale, ok := bgTVListSnapshot(true); ok {
			log.Printf("[LIVE] seirsanduk returned no channel entries; using cached list")
			return stale, nil
		}
		return "", fmt.Errorf("seirsanduk returned no channel entries")
	}
	bgTVListStore(content)
	return content, nil
}

// discoverBGTVSiteM3U lists every channel on one site as an entry whose URL is
// the channel page. The resolver swaps in a freshly signed CDN URL at playback.
//
// The list is fetched live and cached by the shared snapshot store, so a channel
// added on the site appears without a restart or a code change.
func discoverBGTVSiteM3U(ctx context.Context, profile *bgSiteProfile, client *http.Client) (string, error) {
	if profile == nil {
		return "", errNotBGTVPage
	}
	body, err := fetchBGTVSite(ctx, client, profile, strings.TrimRight(profile.Host, "/")+profile.ListPath)
	if err != nil {
		return "", err
	}
	content := parseBGTVSiteList(body, profile)
	if !strings.Contains(content, "#EXTINF") {
		return "", fmt.Errorf("%s: listing page yielded no channel entries", profile.ID)
	}
	return content, nil
}

// parseBGTVSiteList builds an M3U from a site's listing page using the
// profile's anchor pattern. Every entry keeps a stable tvg-id
// ("<site id>_<slug>"), so overrides and EPG survive a refresh, and the URL is
// the public channel page rather than a stream.
func parseBGTVSiteList(body []byte, profile *bgSiteProfile) string {
	var out strings.Builder
	out.WriteString("#EXTM3U\n")
	seen := make(map[string]bool)
	for _, match := range profile.AnchorRE.FindAllSubmatch(body, -1) {
		// The pattern captures (href, slug, inner).
		var slug, inner string
		if len(match) >= 4 {
			// The slug is group 2 and the link HTML group 3.
			slug = strings.TrimSpace(string(match[2]))
			inner = string(match[3])
		} else if len(match) >= 3 {
			slug = strings.TrimSpace(string(match[1]))
			inner = string(match[2])
		}
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true

		name := strings.Join(strings.Fields(html.UnescapeString(bgTVTagRE.ReplaceAllString(inner, " "))), " ")
		if name == "" {
			name = strings.ReplaceAll(slug, "-", " ")
		}
		logo := ""
		if m := bgTVImgRE.FindSubmatch([]byte(inner)); m != nil {
			logo = strings.TrimSpace(html.UnescapeString(string(m[1])))
			if strings.HasPrefix(logo, "/") {
				logo = strings.TrimRight(profile.Host, "/") + logo
			}
		}
		attrs := fmt.Sprintf("tvg-id=\"%s_%s\" tvg-name=\"%s\" group-title=\"%s\"",
			profile.ID, safeM3UAttr(slug), safeM3UAttr(name), safeM3UAttr(profile.Group))
		if logo != "" {
			attrs += fmt.Sprintf(" tvg-logo=\"%s\"", safeM3UAttr(logo))
		}
		fmt.Fprintf(&out, "#EXTINF:-1 %s,%s\n%s\n", attrs,
			strings.ReplaceAll(name, ",", " "), profile.pageURL(slug))
	}
	return out.String()
}

// parseBGTVChannelList turns the site's channel grid into an M3U playlist. Every entry
// keeps tvg-id "bgtv_<slug>" so overrides/EPG stay stable across refreshes, and
// tvg-name is the human name so the same channel can be merged as a backup mirror of
// an entry that another Bulgarian playlist already provides.
func parseBGTVChannelList(body []byte, base string) string {
	var out strings.Builder
	out.WriteString("#EXTM3U\n")
	seen := make(map[string]bool)
	for _, match := range bgTVAnchorRE.FindAllSubmatch(body, -1) {
		slug := strings.TrimSpace(string(match[2]))
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		rawInner := string(match[3])
		name := strings.Join(strings.Fields(html.UnescapeString(bgTVTagRE.ReplaceAllString(rawInner, " "))), " ")
		if name == "" {
			name = strings.ReplaceAll(slug, "-", " ")
		}
		logo := ""
		if m := bgTVImgRE.FindSubmatch([]byte(rawInner)); m != nil {
			logo = strings.TrimSpace(html.UnescapeString(string(m[1])))
			if strings.HasPrefix(logo, "/") {
				logo = strings.TrimRight(base, "/") + logo
			}
		}
		page := bgTVChannelPage(base, slug)
		attrs := fmt.Sprintf("tvg-id=\"bgtv_%s\" tvg-name=\"%s\" group-title=\"Bulgaria\"",
			safeM3UAttr(slug), safeM3UAttr(name))
		if logo != "" {
			attrs += fmt.Sprintf(" tvg-logo=\"%s\"", safeM3UAttr(logo))
		}
		fmt.Fprintf(&out, "#EXTINF:-1 %s,%s\n%s\n", attrs, strings.ReplaceAll(name, ",", " "), page)
	}
	return out.String()
}

func safeM3UAttr(s string) string {
	s = strings.ReplaceAll(s, "\\", "")
	s = strings.ReplaceAll(s, "\"", "")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func bgTVChannelPage(base, slug string) string {
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(slug, "/") + "-online"
}

// seirsandukChannelID extracts the channel slug from either the -online channel page
// or the ?id= player page.
func seirsandukChannelID(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !isBGTVHost(u.Hostname()) {
		return "", false
	}
	if id := strings.TrimSpace(u.Query().Get("id")); id != "" {
		return id, true
	}
	path := strings.TrimRight(u.Path, "/")
	name := path[strings.LastIndex(path, "/")+1:]
	if name != "" && strings.HasSuffix(name, "-online") {
		return strings.TrimSuffix(name, "-online"), true
	}
	return "", false
}

func isBGTVHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	switch host {
	case "www.seirsanduk.us", "seirsanduk.us":
		return true
	default:
		return false
	}
}

func isBGTVPage(raw string) bool {
	_, ok := seirsandukChannelID(raw)
	return ok
}

// refreshBGTVStream resolves a channel page to a currently valid signed HLS URL.
func refreshBGTVStream(ctx context.Context, client *http.Client, pageURL string) (string, error) {
	return resolveBGTVStream(ctx, client, pageURL, false)
}

// refreshBGTVStreamForced re-resolves without trusting the cache, which is what
// a playback failure needs: the cached URL was still inside its nominal life but
// the CDN had already dropped it.
func refreshBGTVStreamForced(ctx context.Context, client *http.Client, pageURL string) (string, error) {
	return resolveBGTVStream(ctx, client, pageURL, true)
}

func resolveBGTVStream(ctx context.Context, client *http.Client, pageURL string, force bool) (string, error) {
	profile := bgSiteForURL(pageURL)
	if profile == nil {
		return "", errNotBGTVPage
	}
	slug, ok := profile.slugFromPageURL(pageURL)
	if !ok {
		return "", errNotBGTVPage
	}
	// Cache per site: the same channel id on two sites is two different streams.
	cacheKey := profile.ID + ":" + slug

	now := time.Now()
	if !force {
		if entry, ok := bgTVStreamGet(cacheKey); ok {
			if now.Before(entry.renewsAt) {
				return entry.url, nil
			}
			if now.Sub(entry.attemptedAt) < bgTVScrapeCooldown && entry.url != "" && now.Before(entry.expiresAt) {
				return entry.url, nil
			}
		}
	}

	streamURL, err := scrapeBGTVStreamFor(ctx, client, profile, slug)
	if err != nil {
		// A forced re-resolve must not fall back to the URL that just failed.
		if entry, ok := bgTVStreamGet(cacheKey); !force && ok && entry.url != "" && now.Sub(entry.fetchedAt) < bgTVStreamStaleTTL {
			log.Printf("[LIVE] %s %s: %v; reusing last good stream URL", profile.ID, slug, err)
			bgTVStreamTouch(cacheKey, now)
			return entry.url, nil
		}
		return "", err
	}

	expiresAt := bgTVExpiryOf(streamURL, now)
	bgTVStreamPut(cacheKey, bgTVStreamEntry{
		url:         streamURL,
		expiresAt:   expiresAt,
		renewsAt:    expiresAt.Add(-bgTVStreamRenewMargin),
		fetchedAt:   now,
		attemptedAt: now,
	})
	return streamURL, nil
}

// RefreshScrapedChannelStream re-resolves a catalog URL that points at one of our
// scraped channel pages, ignoring the cached signed URL, and returns the new
// stream source. It reports false for a URL that is not one of ours.
//
// A signed URL can die before its own expiry says it should (the CDN drops a
// session, a channel moves behind another player), and without this a playback
// failure sticks for the lifetime of the cached entry.
func RefreshScrapedChannelStream(ctx context.Context, rawURL string) (*providers.StreamSource, bool) {
	profile := bgSiteForURL(rawURL)
	if profile == nil {
		return nil, false
	}
	fresh, err := refreshBGTVStreamForced(ctx, &http.Client{Timeout: bgTVFetchTimeout}, rawURL)
	if err != nil {
		log.Printf("[LIVE] %s re-resolve after playback failure failed: %v", profile.ID, err)
		return nil, true
	}
	return &providers.StreamSource{
		Name:    "Resmi Akış",
		URL:     fresh,
		IsHLS:   strings.Contains(strings.ToLower(fresh), ".m3u8"),
		Headers: profile.headersFor(fresh),
	}, true
}

// scrapeBGTVStream keeps the seirsanduk entry point for callers that still
// pass a bare slug.
func scrapeBGTVStream(ctx context.Context, client *http.Client, slug string) (string, error) {
	if p := bgSiteByID(bgTVScraperID); p != nil {
		return scrapeBGTVStreamFor(ctx, client, p, slug)
	}
	return "", errNotBGTVPage
}

// scrapeBGTVStreamFor reads a site's player page and pulls the stream URL out of
// it. The player page is the only place the signed HLS URL lives; the channel
// page is just links.
func scrapeBGTVStreamFor(ctx context.Context, client *http.Client, profile *bgSiteProfile, slug string) (string, error) {
	target := profile.playerURL(slug)
	if target == "" {
		return "", fmt.Errorf("%s channel %q: no player page for this site", profile.ID, slug)
	}
	body, err := fetchBGTVWithHeaders(ctx, client, profile.headersFor(target), target)
	if err != nil {
		return "", err
	}
	u, err := firstBGTVStreamInPage(body, target)
	if err != nil {
		if looksGated(body) {
			return "", fmt.Errorf("%s channel %q: the player host answered with a bot/ad-block gate", profile.ID, slug)
		}
		return "", fmt.Errorf("%s channel %q: %w", profile.ID, slug, err)
	}
	return u, nil
}

// firstBGTVStreamIn extracts the first usable HLS URL from a player page or a
// channel page, preferring https.
//
// A player page usually names the stream once, and a channel page names it in
// the player configuration, so the first match is the channel's own. HLS
// variants are skipped when a different URL is also present: the variant is a
// sub-playlist of the same stream, and answering with the parent is what makes
// the CDN's own expiry handling apply.
func firstBGTVStreamIn(body []byte) (string, error) {
	return firstBGTVStreamInPage(body, "")
}

// firstBGTVStreamInPage is firstBGTVStreamIn for a page fetched from pageURL, so
// a stream link written as a relative path can be resolved.
func firstBGTVStreamInPage(body []byte, pageURL string) (string, error) {
	var candidates []string
	seen := make(map[string]bool)
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || seen[raw] {
			return
		}
		seen[raw] = true
		candidates = append(candidates, raw)
	}
	for _, m := range bgTVFileRE.FindAllSubmatch(body, -1) {
		add(string(m[1]))
	}
	for _, m := range bgTVM3URE.FindAllSubmatch(body, -1) {
		add(string(m[1]))
	}

	var first, firstVariant string
	for _, raw := range candidates {
		candidate, _ := normaliseBGTVStreamURL(raw)
		if !strings.HasPrefix(candidate, "http://") && !strings.HasPrefix(candidate, "https://") {
			// A player sometimes writes the manifest as a path on its own host.
			if candidate == "" || pageURL == "" || !strings.HasPrefix(candidate, "/") {
				continue
			}
			if candidate = bgAbsURL(pageURL, candidate); candidate == "" {
				continue
			}
		}
		https := strings.HasPrefix(candidate, "https://")
		if u, err := url.Parse(candidate); err == nil && strings.Contains(u.Path, "/hls/") {
			if https && firstVariant == "" {
				firstVariant = candidate
			}
			continue
		}
		if !https {
			if first == "" {
				first = candidate
			}
			continue
		}
		return candidate, nil
	}
	if firstVariant != "" {
		return firstVariant, nil
	}
	if first != "" {
		return first, nil
	}
	return "", errors.New("page contains no HLS URL")
}

func normaliseBGTVStreamURL(raw string) (string, bool) {
	candidate := strings.ReplaceAll(html.UnescapeString(strings.TrimSpace(raw)), `\/`, "/")
	u, err := url.Parse(candidate)
	if err != nil {
		return "", false
	}
	// A bare manifest path is legal in a player configuration and is resolved
	// against the page by the caller.
	if u.Host == "" && !strings.HasPrefix(candidate, "/") {
		return "", false
	}
	if u.Scheme != "" && u.Host != "" {
		if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
			return "", false
		}
	}
	return candidate, true
}

// bgTVExpiryOf reads the signed URL's expiry (the `e` parameter is a Unix timestamp);
// URLs without one are assumed to live for bgTVStreamDefaultTTL.
func bgTVExpiryOf(raw string, now time.Time) time.Time {
	u, err := url.Parse(raw)
	if err != nil {
		return now.Add(bgTVStreamDefaultTTL)
	}
	if e := strings.TrimSpace(u.Query().Get("e")); e != "" {
		if secs, err := strconv.ParseInt(e, 10, 64); err == nil && secs > 0 {
			if expiry := time.Unix(secs, 0); expiry.After(now) {
				return expiry
			}
		}
	}
	return now.Add(bgTVStreamDefaultTTL)
}

func fetchBGTVSite(ctx context.Context, client *http.Client, profile *bgSiteProfile, target string) ([]byte, error) {
	return fetchBGTVWithHeaders(ctx, client, profile.headers(), target)
}

func fetchBGTV(ctx context.Context, client *http.Client, target string) ([]byte, error) {
	var hdrs map[string]string
	if p := bgSiteByID(bgTVScraperID); p != nil {
		hdrs = p.headers()
	}
	return fetchBGTVWithHeaders(ctx, client, hdrs, target)
}

func fetchBGTVWithHeaders(ctx context.Context, client *http.Client, hdrs map[string]string, target string) ([]byte, error) {
	if client == nil {
		client = &http.Client{Timeout: bgTVFetchTimeout}
	}
	reqCtx, cancel := context.WithTimeout(ctx, bgTVFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable {
		return nil, fmt.Errorf("upstream is throttling requests (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream returned HTTP %d for %s", resp.StatusCode, target)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
}

// --- channel list cache -----------------------------------------------------

type bgTVListState struct {
	mu        sync.Mutex
	content   string
	fetchedAt time.Time
}

var bgTVListStateCache = &bgTVListState{}

func bgTVListSnapshot(allowStale bool) (string, bool) {
	bgTVListStateCache.mu.Lock()
	defer bgTVListStateCache.mu.Unlock()
	if bgTVListStateCache.content == "" {
		return "", false
	}
	age := time.Since(bgTVListStateCache.fetchedAt)
	if age < bgTVListTTL {
		return bgTVListStateCache.content, true
	}
	if allowStale && age < bgTVListStaleTTL {
		return bgTVListStateCache.content, true
	}
	return "", false
}

func bgTVListStore(content string) {
	bgTVListStateCache.mu.Lock()
	bgTVListStateCache.content = content
	bgTVListStateCache.fetchedAt = time.Now()
	bgTVListStateCache.mu.Unlock()
}

// --- signed stream URL cache ------------------------------------------------

type bgTVStreamEntry struct {
	url         string
	expiresAt   time.Time
	renewsAt    time.Time
	fetchedAt   time.Time
	attemptedAt time.Time
}

type bgTVStreamState struct {
	mu sync.Mutex
	m  map[string]bgTVStreamEntry
}

var bgTVStreamCache = &bgTVStreamState{m: make(map[string]bgTVStreamEntry)}

func bgTVStreamGet(slug string) (bgTVStreamEntry, bool) {
	bgTVStreamCache.mu.Lock()
	defer bgTVStreamCache.mu.Unlock()
	entry, ok := bgTVStreamCache.m[slug]
	return entry, ok
}

func bgTVStreamPut(slug string, entry bgTVStreamEntry) {
	bgTVStreamCache.mu.Lock()
	defer bgTVStreamCache.mu.Unlock()
	if bgTVStreamCache.m == nil {
		bgTVStreamCache.m = make(map[string]bgTVStreamEntry)
	}
	bgTVStreamCache.m[slug] = entry
}

// bgTVStreamTouch records an attempt so a failing channel is not hammered.
func bgTVStreamTouch(slug string, now time.Time) {
	bgTVStreamCache.mu.Lock()
	defer bgTVStreamCache.mu.Unlock()
	if entry, ok := bgTVStreamCache.m[slug]; ok {
		entry.attemptedAt = now
		bgTVStreamCache.m[slug] = entry
	}
}
