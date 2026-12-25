package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"anthology-dav/config"
)

type HDFilmCehennemiProvider struct {
	providerID       string
	providerName     string
	remoteConfigPath string
	defaultBaseURL   string
	baseURLEnv       string
}

func init() {
	Register(&HDFilmCehennemiProvider{
		providerID:       "hdfilmcehennemi",
		providerName:     "HDFilmCehennemi (.is)",
		remoteConfigPath: "urls.movies.hdfilmcehennemi_is.base",
		defaultBaseURL:   "https://www.hdfilmcehennemi.is",
		baseURLEnv:       "HDFILMCEHENNEMI_BASE_URL",
	})
	Register(&HDFilmCehennemiProvider{
		providerID:       "hdfilmcehennemi_stremio",
		providerName:     "HDFilmCehennemi Stremio (.nl)",
		remoteConfigPath: "urls.movies.hdfilmcehennemi_stremio.base",
		defaultBaseURL:   "https://www.hdfilmcehennemi.nl",
		baseURLEnv:       "HDFILMCEHENNEMI_STREMIO_BASE_URL",
	})
}

func (p *HDFilmCehennemiProvider) ID() string {
	if p.providerID != "" {
		return p.providerID
	}
	return "hdfilmcehennemi"
}

func (p *HDFilmCehennemiProvider) Name() string {
	if p.providerName != "" {
		return p.providerName
	}
	return "HDFilmCehennemi (.is)"
}

func (p *HDFilmCehennemiProvider) baseURL() string {
	configPath := p.remoteConfigPath
	if configPath == "" {
		configPath = "urls.movies.hdfilmcehennemi_is.base"
	}
	fallback := p.defaultBaseURL
	if fallback == "" {
		fallback = "https://www.hdfilmcehennemi.is"
	}
	envName := p.baseURLEnv
	if envName == "" {
		envName = "HDFILMCEHENNEMI_BASE_URL"
	}
	if override := strings.TrimSpace(os.Getenv(envName)); override != "" {
		if parsed, err := url.Parse(override); err == nil && parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https") {
			return strings.TrimRight(override, "/")
		}
	}
	return config.RemoteString(configPath, fallback)
}

func (p *HDFilmCehennemiProvider) GetCatalog(ctx context.Context, page int) ([]MediaItem, error) {
	u := p.baseURL() + "/"
	if page > 1 {
		u = fmt.Sprintf("%s/page/%d/", p.baseURL(), page)
	}
	body, _, err := FetchString(ctx, u, DefaultHeaders(p.baseURL()+"/"))
	if err != nil {
		return nil, err
	}
	return p.parseCards(body), nil
}

func (p *HDFilmCehennemiProvider) Search(ctx context.Context, query string) ([]MediaItem, error) {
	u := fmt.Sprintf("%s/?s=%s", p.baseURL(), url.QueryEscape(query))
	body, _, err := FetchString(ctx, u, DefaultHeaders(p.baseURL()+"/"))
	if err == nil {
		if items := p.parseCards(body); len(items) > 0 {
			return items, nil
		}
	}

	// The maintained Stremio addon uses the site's AJAX search endpoint; its
	// results are HTML cards wrapped in JSON rather than a conventional page.
	ajaxURL := fmt.Sprintf("%s/search/?q=%s", p.baseURL(), url.QueryEscape(query))
	var ajaxResults struct {
		Results []string `json:"results"`
	}
	if FetchJSON(ctx, ajaxURL, map[string]string{
		"Referer":          p.baseURL() + "/",
		"X-Requested-With": "fetch",
		"Accept":           "application/json",
	}, &ajaxResults) == nil {
		if items := p.parseSearchSnippets(ajaxResults.Results); len(items) > 0 {
			return items, nil
		}
	}

	// Fallback: stmovie live search JSON endpoint if present
	liveURL := fmt.Sprintf("%s/wp-json/stmovie/search/?keyword=%s", p.baseURL(), url.QueryEscape(query))
	var liveResp map[string]struct {
		Title string `json:"title"`
		URL   string `json:"url"`
		Year  string `json:"extra"`
		Img   string `json:"img"`
	}
	if FetchJSON(ctx, liveURL, DefaultHeaders(p.baseURL()+"/"), &liveResp) == nil && len(liveResp) > 0 {
		var items []MediaItem
		for _, r := range liveResp {
			if r.URL == "" || r.Title == "" {
				continue
			}
			href := ResolveRelativeURL(r.URL, p.baseURL())
			mType := MediaTypeMovie
			if strings.Contains(href, "/dizi/") {
				mType = MediaTypeSeries
			}
			yr := ExtractYear(r.Year)
			if yr == "" {
				yr = ExtractYear(r.Title)
			}
			items = append(items, MediaItem{
				ID:        href,
				Title:     CleanMediaTitle(r.Title),
				Year:      yr,
				Type:      mType,
				PosterURL: ResolveRelativeURL(r.Img, p.baseURL()),
			})
		}
		if len(items) > 0 {
			return items, nil
		}
	}

	if err != nil {
		return nil, err
	}
	return nil, nil
}

var (
	hdfcArticleRe = regexp.MustCompile(`(?is)<article\b[^>]*>(.*?)</article>`)
	hdfcHrefRe    = regexp.MustCompile(`(?is)<a[^>]+href=["']([^"']+)["']`)
	hdfcTitleRe   = regexp.MustCompile(`(?is)<div[^>]*class=["'][^"']*title[^"']*["'][^>]*>.*?<a[^>]*>(.*?)</a>`)
	hdfcImgAltRe  = regexp.MustCompile(`(?is)<img[^>]+alt=["']([^"']+)["']`)
	hdfcImgSrcRe  = regexp.MustCompile(`(?is)<img[^>]+(?:data-src|src)=["']([^"']+)["']`)
	hdfcYearRe    = regexp.MustCompile(`(?is)<span[^>]*class=["'][^"']*year[^"']*["'][^>]*>\s*((?:19|20)\d{2})\s*</span>`)
	hdfcSkipPath  = regexp.MustCompile(`(?i)/(?:category|tur|yil|dil|imdb|yorum|apk|iletisim|hesabim|wp-login|film/?$|#menuItem)`)
)

func (p *HDFilmCehennemiProvider) parseCards(html string) []MediaItem {
	var items []MediaItem
	seen := make(map[string]bool)

	for _, am := range hdfcArticleRe.FindAllStringSubmatch(html, 80) {
		block := am[1]
		var href string
		for _, hm := range hdfcHrefRe.FindAllStringSubmatch(block, 4) {
			cand := strings.TrimSpace(hm[1])
			if cand == "" || hdfcSkipPath.MatchString(cand) {
				continue
			}
			if strings.Contains(cand, "/film/") || strings.Contains(cand, "/dizi/") || strings.HasPrefix(cand, p.baseURL()) {
				href = ResolveRelativeURL(cand, p.baseURL())
				break
			}
		}
		if href == "" || seen[href] {
			continue
		}
		seen[href] = true

		rawTitle := ""
		if tm := hdfcTitleRe.FindStringSubmatch(block); len(tm) > 1 {
			rawTitle = CleanHTMLText(tm[1])
		}
		if rawTitle == "" {
			if im := hdfcImgAltRe.FindStringSubmatch(block); len(im) > 1 {
				rawTitle = CleanHTMLText(im[1])
			}
		}
		title := CleanMediaTitle(rawTitle)
		if title == "" {
			continue
		}

		yr := ""
		if ym := hdfcYearRe.FindStringSubmatch(block); len(ym) > 1 {
			yr = ym[1]
		}
		if yr == "" {
			yr = ExtractYear(rawTitle)
		}
		if yr == "" {
			yr = ExtractYear(href)
		}

		poster := ""
		if pm := hdfcImgSrcRe.FindStringSubmatch(block); len(pm) > 1 && !strings.HasPrefix(pm[1], "data:") {
			poster = ResolveRelativeURL(pm[1], p.baseURL())
		}

		mType := MediaTypeMovie
		if strings.Contains(href, "/dizi/") {
			mType = MediaTypeSeries
		}

		items = append(items, MediaItem{
			ID:        href,
			Title:     title,
			Year:      yr,
			Type:      mType,
			PosterURL: poster,
		})
	}
	return items
}

func (p *HDFilmCehennemiProvider) parseSearchSnippets(snippets []string) []MediaItem {
	linkRe := regexp.MustCompile(`(?is)<a\b[^>]*href=["']([^"']+)["'][^>]*>`)
	titleRe := regexp.MustCompile(`(?is)<h[1-6][^>]*class=["'][^"']*title[^"']*["'][^>]*>(.*?)</h[1-6]>`)
	altRe := regexp.MustCompile(`(?is)<img[^>]+alt=["']([^"']+)["']`)
	yearRe := regexp.MustCompile(`(?is)class=["'][^"']*year[^"']*["'][^>]*>\s*((?:19|20)\d{2})`)
	typeRe := regexp.MustCompile(`(?is)class=["'][^"']*type[^"']*["'][^>]*>(.*?)</[^>]+>`)
	seen := make(map[string]bool)
	var items []MediaItem
	for _, snippet := range snippets {
		link := linkRe.FindStringSubmatch(snippet)
		if len(link) < 2 {
			continue
		}
		rawURL := strings.TrimSpace(link[1])
		parsed, err := url.Parse(rawURL)
		if err != nil {
			continue
		}
		if parsed.IsAbs() && !strings.Contains(strings.ToLower(parsed.Host), "hdfilmcehennemi") {
			continue
		}
		href := ResolveRelativeURL(rawURL, p.baseURL())
		if href == "" || seen[href] {
			continue
		}
		title := ""
		if match := titleRe.FindStringSubmatch(snippet); len(match) > 1 {
			title = CleanHTMLText(match[1])
		}
		if title == "" {
			if match := altRe.FindStringSubmatch(snippet); len(match) > 1 {
				title = CleanHTMLText(match[1])
			}
		}
		if title == "" {
			pathParts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
			if len(pathParts) > 0 {
				title = strings.TrimSuffix(strings.ReplaceAll(pathParts[len(pathParts)-1], "-", " "), " izle")
			}
		}
		title = CleanMediaTitle(title)
		if title == "" {
			continue
		}
		seen[href] = true

		item := MediaItem{ID: href, Title: title, Year: ExtractYear(title), Type: MediaTypeMovie}
		if match := yearRe.FindStringSubmatch(snippet); len(match) > 1 {
			item.Year = match[1]
		}
		if match := typeRe.FindStringSubmatch(snippet); len(match) > 1 && strings.Contains(strings.ToLower(CleanHTMLText(match[1])), "dizi") {
			item.Type = MediaTypeSeries
		} else if strings.Contains(strings.ToLower(parsed.Path), "/dizi/") {
			item.Type = MediaTypeSeries
		}
		items = append(items, item)
	}
	return items
}

func (p *HDFilmCehennemiProvider) GetDetails(ctx context.Context, mediaID string) (*MediaDetail, error) {
	u := ResolveRelativeURL(mediaID, p.baseURL())
	body, status, err := FetchString(ctx, u, DefaultHeaders(p.baseURL()+"/"))
	if (err != nil || status >= 400) && !strings.Contains(u, "/film/") {
		alt := strings.Replace(u, p.baseURL()+"/", p.baseURL()+"/film/", 1)
		if b2, st2, err2 := FetchString(ctx, alt, DefaultHeaders(p.baseURL()+"/")); err2 == nil && st2 < 400 {
			u = alt
			body = b2
			err = nil
		}
	}
	if err != nil {
		return nil, err
	}

	rawTitle := u
	reH1 := regexp.MustCompile(`(?is)<h1[^>]*>(.*?)</h1>`)
	if m := reH1.FindStringSubmatch(body); len(m) > 1 {
		rawTitle = CleanHTMLText(m[1])
	}
	title := CleanMediaTitle(rawTitle)
	if title == "" {
		title = u
	}

	reEps := regexp.MustCompile(`(?is)<a[^>]+href=["']([^"']*(?:/bolum/[^"']*|\d+-sezon-\d+-bolum[^"']*|sezon-\d+[^"']*bolum-\d+[^"']*))["'][^>]*>`)
	epMatches := reEps.FindAllStringSubmatch(body, -1)
	if len(epMatches) > 0 {
		seasonMap := make(map[int][]Episode)
		seenEp := make(map[string]bool)
		reSEBefore := regexp.MustCompile(`(\d+)-sezon-(\d+)-bolum`)
		reSEAfter := regexp.MustCompile(`sezon-(\d+)[^/]*bolum-(\d+)`)
		reSESeasonDirectory := regexp.MustCompile(`sezon-(\d+)(?:/[^/?#]*)*/[^/?#]*bolum-(\d+)`)
		for _, m := range epMatches {
			epURL := ResolveRelativeURL(m[1], u)
			if seenEp[epURL] {
				continue
			}
			var sNum, eNum int
			if se := reSEBefore.FindStringSubmatch(epURL); len(se) > 2 {
				fmt.Sscanf(se[1], "%d", &sNum)
				fmt.Sscanf(se[2], "%d", &eNum)
			} else if se := reSEAfter.FindStringSubmatch(epURL); len(se) > 2 {
				fmt.Sscanf(se[1], "%d", &sNum)
				fmt.Sscanf(se[2], "%d", &eNum)
			} else if se := reSESeasonDirectory.FindStringSubmatch(epURL); len(se) > 2 {
				fmt.Sscanf(se[1], "%d", &sNum)
				fmt.Sscanf(se[2], "%d", &eNum)
			}
			if sNum <= 0 || eNum <= 0 {
				continue
			}
			seenEp[epURL] = true
			seasonMap[sNum] = append(seasonMap[sNum], Episode{
				ID:       epURL,
				StreamID: epURL,
				Title:    fmt.Sprintf("%d. Sezon %d. Bölüm", sNum, eNum),
				Season:   sNum,
				Number:   eNum,
			})
		}
		if len(seasonMap) > 0 {
			var seasons []Season
			for sNum, eps := range seasonMap {
				seasons = append(seasons, Season{
					Number:   sNum,
					Name:     fmt.Sprintf("Season %02d", sNum),
					Episodes: eps,
				})
			}
			return &MediaDetail{
				MediaItem: MediaItem{ID: u, Title: title, Year: ExtractYear(rawTitle), Type: MediaTypeSeries},
				Seasons:   seasons,
			}, nil
		}
	}

	return &MediaDetail{
		MediaItem: MediaItem{
			ID:    u,
			Title: title,
			Year:  ExtractYear(rawTitle),
			Type:  MediaTypeMovie,
		},
		StreamID: u,
	}, nil
}

func (p *HDFilmCehennemiProvider) GetEpisodes(ctx context.Context, mediaID string, season int) ([]Episode, error) {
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

func (p *HDFilmCehennemiProvider) ResolveStream(ctx context.Context, streamID string) (*StreamResult, error) {
	u := ResolveRelativeURL(streamID, p.baseURL())
	body, status, err := FetchString(ctx, u, DefaultHeaders(p.baseURL()+"/"))
	if (err != nil || status >= 400) && !strings.Contains(u, "/film/") {
		alt := strings.Replace(u, p.baseURL()+"/", p.baseURL()+"/film/", 1)
		if b2, st2, err2 := FetchString(ctx, alt, DefaultHeaders(p.baseURL()+"/")); err2 == nil && st2 < 400 {
			u = alt
			body = b2
			err = nil
		}
	}
	if err != nil {
		return nil, err
	}

	var sources []StreamSource

	// 1. Collect any direct video/embed iframes
	var iframeURLs []string
	reEmbedIframe := regexp.MustCompile(`(?i)(?:src|data-src)=["']((?:https?:)?//[^"']+(?:video/embed|vidrame|vidmoxy|setplay|fastplay|bysezo|filemoon|n1mwq)[^"']*)["']`)
	for _, m := range reEmbedIframe.FindAllStringSubmatch(body, 10) {
		eu := ResolveRelativeURL(strings.ReplaceAll(m[1], `\/`, `/`), p.baseURL())
		if !slices.Contains(iframeURLs, eu) {
			iframeURLs = append(iframeURLs, eu)
		}
	}

	// 2. WordPress admin-ajax get_video_url (SetPlay / OldMovie player tabs)
	ajaxURL := p.baseURL() + "/wp-admin/admin-ajax.php"
	if am := regexp.MustCompile(`ajaxurl\s*[:=]\s*["']([^"']+)["']`).FindStringSubmatch(body); len(am) > 1 {
		ajaxURL = ResolveRelativeURL(strings.ReplaceAll(am[1], `\/`, `/`), p.baseURL())
	}

	var nonces []string
	reNonce := regexp.MustCompile(`(?i)(?:nonce\s*:\s*|data-nonce=)["']([a-z0-9]+)["']`)
	for _, nm := range reNonce.FindAllStringSubmatch(body, -1) {
		if !slices.Contains(nonces, nm[1]) {
			nonces = append(nonces, nm[1])
		}
	}

	type hdfcBtn struct {
		postID string
		player string
		key    string
	}
	var buttons []hdfcBtn
	reAnchor := regexp.MustCompile(`(?is)<a\b[^>]*data-post-id=["'](\d+)["'][^>]*>`)
	rePName := regexp.MustCompile(`data-player-name=["']([^"'$]+)["']`)
	rePKey := regexp.MustCompile(`data-part-key=["']([^"']*)["']`)
	for _, bm := range reAnchor.FindAllStringSubmatch(body, 12) {
		tag := bm[0]
		pid := bm[1]
		pname := ""
		if pm := rePName.FindStringSubmatch(tag); len(pm) > 1 {
			pname = strings.TrimSpace(pm[1])
		}
		if pname == "" {
			continue
		}
		pkey := ""
		if km := rePKey.FindStringSubmatch(tag); len(km) > 1 {
			pkey = strings.TrimSpace(km[1])
		}
		buttons = append(buttons, hdfcBtn{postID: pid, player: pname, key: pkey})
	}

	for _, btn := range buttons {
		if len(iframeURLs) >= 5 {
			break
		}
		for _, nonce := range nonces {
			form := url.Values{
				"action":      {"get_video_url"},
				"nonce":       {nonce},
				"post_id":     {btn.postID},
				"player_name": {btn.player},
				"part_key":    {btn.key},
			}
			headers := map[string]string{
				"Referer":          u,
				"Origin":           p.baseURL(),
				"X-Requested-With": "XMLHttpRequest",
				"Content-Type":     "application/x-www-form-urlencoded; charset=UTF-8",
				"User-Agent":       config.DefaultUserAgent,
			}
			bodyBytes, st, _, _, err := FetchBytes(ctx, http.MethodPost, ajaxURL, headers, strings.NewReader(form.Encode()))
			if err != nil || st != http.StatusOK {
				continue
			}
			var aj struct {
				Success bool `json:"success"`
				Data    struct {
					URL    string `json:"url"`
					Stream struct {
						URL string `json:"url"`
					} `json:"stream"`
				} `json:"data"`
			}
			if json.Unmarshal(bodyBytes, &aj) == nil && aj.Success {
				rawU := aj.Data.URL
				if rawU == "" {
					rawU = aj.Data.Stream.URL
				}
				if rawU != "" {
					cleanU := ResolveRelativeURL(strings.ReplaceAll(rawU, `\/`, `/`), p.baseURL())
					if !slices.Contains(iframeURLs, cleanU) {
						iframeURLs = append(iframeURLs, cleanU)
					}
					break
				}
			}
		}
	}

	reVidrameArr := regexp.MustCompile(`var\s+d\s*=\s*\[([\d,\s]+)\].*?var\s+k\s*=\s*["']([^"']+)["']`)
	reEE := regexp.MustCompile(`ee\s*\(\s*["']([^"']+)["']\s*\)`)
	reSPG := regexp.MustCompile(`SPG\.cerceve\(\s*(?:["'][^"']*["']\s*,\s*)?["']([^"']+)["']\s*,\s*["']([^"']+)["']\s*\)`)

	for _, iframeURL := range iframeURLs {
		embedHTML, _, err := FetchString(ctx, iframeURL, DefaultHeaders(u))
		if err != nil {
			continue
		}
		subs := ExtractSubtitles(embedHTML, iframeURL)
		aType := DetectAudioType(iframeURL + " " + embedHTML + " " + body)
		if aType == AudioTypeUnknown && len(subs) > 0 {
			aType = AudioTypeSub
		}
		inlineSources := extractHDFilmInlineStreams(embedHTML, iframeURL, aType, subs)
		if len(inlineSources) > 0 {
			sources = append(sources, inlineSources...)
			if len(sources) >= 4 {
				break
			}
			continue
		}
		dubTag := "1080p"
		if aType == AudioTypeDub {
			dubTag = "[TR Dublaj] • 1080p"
		} else if aType == AudioTypeSub || aType == AudioTypeOriginal {
			dubTag = "[TR Altyazı] • 1080p"
		}

		switch {
		case strings.Contains(iframeURL, "vidrame"):
			if vm := reVidrameArr.FindStringSubmatch(embedHTML); len(vm) > 2 {
				var nums []int
				for _, ns := range strings.Split(vm[1], ",") {
					if n, err := strconv.Atoi(strings.TrimSpace(ns)); err == nil {
						nums = append(nums, n)
					}
				}
				if decoded := DecodeVidrameXOR(nums, vm[2]); strings.HasPrefix(decoded, "http") {
					sources = append(sources, StreamSource{
						Name:      "HDFilmCehennemi Vidrame",
						Title:     "HDFilmCehennemi • Vidrame • " + dubTag,
						URL:       decoded,
						Quality:   "1080p",
						Format:    "hls",
						IsHLS:     true,
						AudioType: aType,
						Headers: map[string]string{
							"Referer":    iframeURL,
							"User-Agent": "ExoPlayerLib/2.19.1",
						},
						Subtitles: subs,
					})
				}
			}
		case strings.Contains(iframeURL, "vidmoxy"):
			if em := reEE.FindStringSubmatch(embedHTML); len(em) > 1 {
				if decoded := DecodeVidmoxy(em[1]); strings.HasPrefix(decoded, "http") {
					sources = append(sources, StreamSource{
						Name:      "HDFilmCehennemi Vidmoxy",
						Title:     "HDFilmCehennemi • Vidmoxy • " + dubTag,
						URL:       decoded,
						Quality:   "1080p",
						Format:    "hls",
						IsHLS:     true,
						AudioType: aType,
						Headers: map[string]string{
							"Referer":    iframeURL,
							"User-Agent": "ExoPlayerLib/2.19.1",
						},
						Subtitles: subs,
					})
				}
			}
		case strings.Contains(iframeURL, "setplay") || strings.Contains(iframeURL, "fastplay"):
			targetURL := iframeURL
			if sm := reSPG.FindStringSubmatch(embedHTML); len(sm) > 2 {
				if dec := SPGDecode(sm[1], sm[2]); strings.HasPrefix(dec, "http") {
					targetURL = dec
				}
			}
			manifestURL, fpSubs, finalRef, fpHeaders := ResolveFastPlay(ctx, targetURL, iframeURL)
			if manifestURL != "" {
				if fpHeaders == nil {
					fpHeaders = map[string]string{
						"Referer":    finalRef,
						"User-Agent": config.DefaultUserAgent,
					}
				}
				sources = append(sources, StreamSource{
					Name:      "HDFilmCehennemi FastPlay",
					Title:     "HDFilmCehennemi • FastPlay • " + dubTag,
					URL:       manifestURL,
					Quality:   "1080p",
					Format:    "hls",
					IsHLS:     true,
					AudioType: aType,
					Headers:   fpHeaders,
					Subtitles: append(subs, fpSubs...),
				})
			}
		default:
			if ldM := regexp.MustCompile(`"contentUrl"\s*:\s*"(https?://[^"]+)"`).FindStringSubmatch(embedHTML); len(ldM) > 1 {
				sources = append(sources, StreamSource{
					Name:      "HDFilmCehennemi CloseLoad",
					Title:     "HDFilmCehennemi • CloseLoad • " + dubTag,
					URL:       strings.ReplaceAll(ldM[1], `\/`, `/`),
					Quality:   "1080p",
					Format:    "hls",
					IsHLS:     true,
					AudioType: aType,
					Headers: map[string]string{
						"Referer":    iframeURL,
						"User-Agent": config.DefaultUserAgent,
					},
					Subtitles: subs,
				})
			} else {
				sources = append(sources, ExtractAnyIframe(ctx, iframeURL, u)...)
			}
		}
		if len(sources) >= 4 {
			break
		}
	}

	if len(sources) == 0 {
		sources = append(sources, ExtractAnyIframe(ctx, u, p.baseURL()+"/")...)
	}
	return SelectBestStream(sources)
}
