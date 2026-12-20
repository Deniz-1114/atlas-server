package providers

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"anthology-dav/config"
)

// VixsrcProvider resolves streams from vixsrc.to by TMDB ID — the same ID-based
// embed model TMDB-Player uses (https://vixsrc.to/movie/{tmdb} and
// /tv/{tmdb}/{season}/{episode}). Extraction: the public JSON API returns an
// embed page path, that page's JS config carries {token, expires, url} for the
// HLS master playlist, and the master URL is signed with those params.
type VixsrcProvider struct{}

func init() {
	Register(&VixsrcProvider{})
}

func (p *VixsrcProvider) ID() string   { return "vixsrc" }
func (p *VixsrcProvider) Name() string { return "VixSrc" }

// VixsrcBaseURLOverride points the provider at a fixture server (tests only).
// Empty in production, where the base URL comes from remote config with a
// hard-coded fallback, because the site rotates domains (vixsrc.to, vixcloud.co).
var VixsrcBaseURLOverride string

func (p *VixsrcProvider) baseURL() string {
	if v := strings.TrimRight(strings.TrimSpace(VixsrcBaseURLOverride), "/"); v != "" {
		return v
	}
	b := config.RemoteString("urls.movies.vixsrc.base", "https://vixsrc.to")
	if b == "" {
		return "https://vixsrc.to"
	}
	return b
}

func (p *VixsrcProvider) GetCatalog(ctx context.Context, page int) ([]MediaItem, error) {
	return TMDBPopularCatalog(ctx, true, true, page)
}

func (p *VixsrcProvider) Search(ctx context.Context, query string) ([]MediaItem, error) {
	return TMDBSearchCatalog(ctx, query, true, true)
}

// GetDetails resolves TMDB metadata (titles, year, seasons/episodes) for a
// "movie:{id}" / "tv:{id}" media ID, mirroring the VidLink provider so the
// title-based resolution path (Search → GetDetails → ResolveStream) works the
// same way.
func (p *VixsrcProvider) GetDetails(ctx context.Context, mediaID string) (*MediaDetail, error) {
	mType := MediaTypeMovie
	rawID := mediaID
	if strings.HasPrefix(mediaID, "tv:") || strings.HasPrefix(mediaID, "series:") {
		mType = MediaTypeSeries
		parts := strings.SplitN(mediaID, ":", 2)
		if len(parts) == 2 {
			rawID = parts[1]
		}
	} else if strings.HasPrefix(mediaID, "movie:") {
		parts := strings.SplitN(mediaID, ":", 2)
		if len(parts) == 2 {
			rawID = parts[1]
		}
	}

	info, err := ResolveTMDBInfo(ctx, rawID, mType)
	if err != nil {
		return nil, err
	}
	title := info.TitleTR
	if title == "" {
		title = info.TitleOriginal
	}

	if info.MediaType == MediaTypeSeries {
		return &MediaDetail{
			MediaItem: MediaItem{
				ID:    mediaID,
				Title: title,
				Year:  info.Year,
				Type:  MediaTypeSeries,
			},
			Seasons: info.Seasons,
		}, nil
	}

	return &MediaDetail{
		MediaItem: MediaItem{
			ID:    mediaID,
			Title: title,
			Year:  info.Year,
			Type:  MediaTypeMovie,
		},
		StreamID: fmt.Sprintf("movie:%s", info.ID),
	}, nil
}

func (p *VixsrcProvider) GetEpisodes(ctx context.Context, mediaID string, season int) ([]Episode, error) {
	detail, err := p.GetDetails(ctx, mediaID)
	if err != nil {
		return nil, err
	}
	for _, s := range detail.Seasons {
		if s.Number == season {
			return s.Episodes, nil
		}
	}
	return nil, nil
}

var (
	// JS config shape: token: "...", expires: "..." (single or double quotes).
	vixsrcTokenRe   = regexp.MustCompile(`['"]token['"]\s*:\s*['"]([^'"]+)['"]`)
	vixsrcExpiresRe = regexp.MustCompile(`['"]expires['"]\s*:\s*['"]([^'"]+)['"]`)
	// Primary: url key inside the masterPlaylist config block (key may be
	// bare JS style or JSON-quoted; vixsrcNormalize quotes bare keys first).
	vixsrcPlaylistRe = regexp.MustCompile(`masterPlaylist[\s\S]{0,400}?url["']?\s*:\s*['"]([^'"]+)['"]`)
	// Fallbacks: url value that mentions playlist/m3u8, then any literal .m3u8.
	vixsrcPlaylistKeyRe = regexp.MustCompile(`['"]url['"]\s*:\s*['"]([^'"]*(?:playlist|m3u8)[^'"]*)['"]`)
	vixsrcM3U8Re        = regexp.MustCompile(`['"]((?:https?:)?[^'"]+\.m3u8[^'"]*)['"]`)
	// window.canPlayFHD = true / "canPlayFHD":true unlocks the 1080p ladder (h=1).
	vixsrcFHDRe = regexp.MustCompile(`['"]?canPlayFHD['"]?\s*[:=]\s*true`)
	// Bare JS object keys (followed by ':') get quoted so one strict set of
	// config regexes matches both JS-literal and JSON-embedded player config.
	vixsrcBareKeyRe = regexp.MustCompile(`([{,(]\s*)([A-Za-z_][A-Za-z0-9_]*)(\s*:)`)
	// Master playlist variants: #EXT-X-STREAM-INF:...RESOLUTION=WxH followed by URI.
	vixsrcVariantRe = regexp.MustCompile(`(?m)^#EXT-X-STREAM-INF:[^\r\n]*RESOLUTION=\d+x(\d+)[^\r\n]*\r?\n([^\r\n]+)`)
	// Subtitle renditions declared in the master playlist.
	vixsrcSubMediaRe = regexp.MustCompile(`^#EXT-X-MEDIA:TYPE=SUBTITLES`)
	vixsrcURIAttrRe  = regexp.MustCompile(`URI="([^"]+)"`)
	vixsrcNameAttrRe = regexp.MustCompile(`NAME="([^"]+)"`)
	vixsrcLangAttrRe = regexp.MustCompile(`LANGUAGE="([^"]+)"`)
	vixsrcNumericRe  = regexp.MustCompile(`^\d+$`)
)

// parseVixsrcStreamID accepts "movie:123", "tv:123:1:5", "series:123" and a
// bare numeric ID (treated as a movie).
func parseVixsrcStreamID(streamID string) (kind, tmdbID, season, episode string, err error) {
	kind, tmdbID, season, episode = "movie", strings.TrimSpace(streamID), "1", "1"
	parts := strings.Split(streamID, ":")
	if len(parts) >= 2 {
		kind = strings.ToLower(strings.TrimSpace(parts[0]))
		tmdbID = strings.TrimSpace(parts[1])
		if kind == "series" {
			kind = "tv"
		}
		if len(parts) >= 4 {
			season = strings.TrimSpace(parts[2])
			episode = strings.TrimSpace(parts[3])
		} else if len(parts) == 3 {
			season = strings.TrimSpace(parts[2])
		}
	}
	if kind != "movie" && kind != "tv" {
		err = fmt.Errorf("vixsrc: unsupported stream id %q", streamID)
		return
	}
	if !vixsrcNumericRe.MatchString(tmdbID) {
		err = fmt.Errorf("vixsrc: invalid tmdb id in %q", streamID)
		return
	}
	if !vixsrcNumericRe.MatchString(season) {
		season = "1"
	}
	if !vixsrcNumericRe.MatchString(episode) {
		episode = "1"
	}
	return
}

// vixsrcNormalizeConfig rewrites bare JS object keys to JSON style
// (`token:` → `"token":`) so the strict config regexes accept both shapes.
func vixsrcNormalizeConfig(html string) string {
	return vixsrcBareKeyRe.ReplaceAllString(html, `${1}"${2}"${3}`)
}

// findVixsrcPlaylistURL picks the master playlist URL out of the embed page's
// inline JS (in order of specificity).
func findVixsrcPlaylistURL(html string) string {
	if m := vixsrcPlaylistRe.FindStringSubmatch(html); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		return m[1]
	}
	if m := vixsrcPlaylistKeyRe.FindStringSubmatch(html); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		return m[1]
	}
	if m := vixsrcM3U8Re.FindStringSubmatch(html); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		return m[1]
	}
	return ""
}

// buildVixsrcMasterURL absolutizes the playlist URL and signs it with the
// page's token/expires (plus h=1 when FHD is offered and lang=en for the
// default track selection) — the exact query the site's own player sends.
func buildVixsrcMasterURL(raw, token, expires string, fhd bool, embedURL string) string {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), `\/`, "/")
	raw = strings.ReplaceAll(raw, `\u002F`, "/")
	raw = strings.ReplaceAll(raw, `\u002f`, "/")
	abs := ResolveRelativeURL(raw, embedURL)
	u, err := url.Parse(abs)
	if err != nil {
		return abs
	}
	q := u.Query()
	q.Set("token", token)
	q.Set("expires", expires)
	if fhd {
		q.Set("h", "1")
	}
	q.Set("lang", "en")
	u.RawQuery = q.Encode()
	return u.String()
}

// vixsrcQualityFromMaster returns the highest RESOLUTION declared by the master
// playlist, falling back to 1080p when FHD was unlocked but no variant line
// carries a resolution, else "Auto".
func vixsrcQualityFromMaster(master string, fhd bool) string {
	best := 0
	for _, m := range vixsrcVariantRe.FindAllStringSubmatch(master, -1) {
		if h, err := strconv.Atoi(m[1]); err == nil && h > best {
			best = h
		}
	}
	switch {
	case best >= 2000:
		return "2160p"
	case best >= 1400:
		return "1440p"
	case best >= 1000:
		return "1080p"
	case best >= 700:
		return "720p"
	case best >= 500:
		return "540p"
	case best >= 400:
		return "480p"
	case best > 0:
		return fmt.Sprintf("%dp", best)
	case fhd:
		return "1080p"
	}
	return "Auto"
}

// vixsrcDirectSubtitles collects subtitle renditions that point at raw .vtt/.srt
// files. HLS subtitle *playlists* are skipped on purpose: ResolveSubtitle
// fetches subtitle URLs as single documents, while playlist renditions still
// reach capable players through the proxied master manifest.
func vixsrcDirectSubtitles(master, masterURL string) []Subtitle {
	var subs []Subtitle
	seen := make(map[string]bool)
	for _, line := range strings.Split(master, "\n") {
		line = strings.TrimSpace(line)
		if !vixsrcSubMediaRe.MatchString(line) {
			continue
		}
		um := vixsrcURIAttrRe.FindStringSubmatch(line)
		if um == nil {
			continue
		}
		subURL := ResolveRelativeURL(strings.ReplaceAll(um[1], `\/`, "/"), masterURL)
		if subURL == "" || seen[subURL] {
			continue
		}
		lower := strings.ToLower(subURL)
		isDirect := strings.HasSuffix(lower, ".vtt") || strings.HasSuffix(lower, ".srt") ||
			strings.Contains(lower, ".vtt?") || strings.Contains(lower, ".srt?")
		if !isDirect {
			continue
		}
		seen[subURL] = true
		format := "vtt"
		if strings.Contains(lower, ".srt") {
			format = "srt"
		}
		lang, label := "en", "English"
		if lm := vixsrcLangAttrRe.FindStringSubmatch(line); len(lm) > 1 && lm[1] != "" {
			lang = strings.ToLower(lm[1])
			label = lm[1]
		}
		if nm := vixsrcNameAttrRe.FindStringSubmatch(line); len(nm) > 1 && nm[1] != "" {
			label = nm[1]
		}
		subs = append(subs, Subtitle{
			ID:       fmt.Sprintf("vixsrc_sub_%d", len(subs)+1),
			Language: lang,
			Label:    label,
			Format:   format,
			URL:      subURL,
		})
	}
	return subs
}

// ResolveStream implements the TMDB-Player-style chain:
//  1. GET {base}/api/movie/{id} (or /api/tv/{id}/{s}/{e}) → {"src":"/embed/..."}
//  2. GET the embed page → JS config {token, expires, url}
//  3. sign the master playlist URL and validate it (also yields quality/subs)
//  4. hand the HLS source to SelectBestStream (probe + subtitle merge)
func (p *VixsrcProvider) ResolveStream(ctx context.Context, streamID string) (*StreamResult, error) {
	kind, tmdbID, season, episode, err := parseVixsrcStreamID(streamID)
	if err != nil {
		return nil, err
	}

	pagePath := fmt.Sprintf("/movie/%s", tmdbID)
	apiPath := fmt.Sprintf("/api/movie/%s", tmdbID)
	if kind == "tv" {
		pagePath = fmt.Sprintf("/tv/%s/%s/%s", tmdbID, season, episode)
		apiPath = fmt.Sprintf("/api/tv/%s/%s/%s", tmdbID, season, episode)
	}

	base := p.baseURL()
	pageURL := base + pagePath
	pageHeaders := DefaultHeaders(pageURL)

	// 1. Public API → embed page path.
	var apiResp struct {
		Src string `json:"src"`
	}
	if err := FetchJSON(ctx, base+apiPath, pageHeaders, &apiResp); err != nil {
		return nil, fmt.Errorf("vixsrc: api lookup failed for %s: %w", streamID, err)
	}
	embedPath := strings.TrimSpace(apiResp.Src)
	if embedPath == "" {
		return nil, fmt.Errorf("vixsrc: api returned no src for %s", streamID)
	}
	embedURL := ResolveRelativeURL(embedPath, base+"/")

	// 2. Embed page → signed-playlist params from the player config.
	html, status, err := FetchString(ctx, embedURL, pageHeaders)
	if err != nil {
		return nil, fmt.Errorf("vixsrc: embed fetch failed: %w", err)
	}
	if status >= 400 {
		return nil, fmt.Errorf("vixsrc: embed returned HTTP %d", status)
	}

	html = vixsrcNormalizeConfig(html)
	tm := vixsrcTokenRe.FindStringSubmatch(html)
	em := vixsrcExpiresRe.FindStringSubmatch(html)
	rawPlaylist := findVixsrcPlaylistURL(html)
	if tm == nil || em == nil || rawPlaylist == "" {
		return nil, fmt.Errorf("vixsrc: playlist params not found in embed page for %s", streamID)
	}
	token, expires := tm[1], em[1]

	// Fail fast on an already-expired embed token so the resolver can move on.
	if exp, err := strconv.ParseInt(expires, 10, 64); err == nil {
		if exp > 1_000_000_000_000 {
			exp /= 1000
		}
		if exp < time.Now().Unix()+30 {
			return nil, fmt.Errorf("vixsrc: embed token expired for %s", streamID)
		}
	}

	fhd := vixsrcFHDRe.MatchString(html)
	masterURL := buildVixsrcMasterURL(rawPlaylist, token, expires, fhd, embedURL)

	// 3. Validate the signed master URL and read quality/subtitle renditions.
	master, _, err := FetchString(ctx, masterURL, pageHeaders)
	if err != nil {
		return nil, fmt.Errorf("vixsrc: master playlist fetch failed: %w", err)
	}
	if !strings.Contains(master, "#EXTM3U") {
		return nil, fmt.Errorf("vixsrc: master playlist response is not HLS for %s", streamID)
	}
	quality := vixsrcQualityFromMaster(master, fhd)
	subs := vixsrcDirectSubtitles(master, masterURL)

	// 4. Single ID-accurate source; SelectBestStream probes it before serving.
	source := StreamSource{
		Name:      "VixSrc",
		Title:     fmt.Sprintf("VixSrc • [Orijinal Ses] • %s HLS", quality),
		URL:       masterURL,
		Quality:   quality,
		Format:    "hls",
		IsHLS:     true,
		AudioType: AudioTypeOriginal,
		AudioLang: "en",
		Headers: map[string]string{
			"Referer":    pageURL,
			"Origin":     base,
			"User-Agent": config.DefaultUserAgent,
		},
		Subtitles: subs,
	}
	return SelectBestStream([]StreamSource{source})
}
