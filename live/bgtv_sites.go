package live

// Bulgarian live TV "sites": the shape shared by the BG streaming portals we
// scrape.
//
// Seir Sanduk uses this CMS shape. A channel is identified by a slug
// and is reachable at two different places:
//
//	the public page   https://<site>/watch-tv/<id>/<slug>-online   (seirsanduk: /<slug>-online)
//	the player        https://cdn.<site>/embed.php?my=<slug>       (seirsanduk: /?id=<slug>)
//
// Only the player carries an HLS URL, and it is signed and short-lived (an `e`
// expiry plus a `hash`). So the catalog stores the channel page -- stable for
// years -- and the stream is fetched at playback time and re-fetched shortly
// before it expires. Nothing about a stream URL is ever hardcoded: if a site
// changes its signing or its CDN, the next resolve simply picks up the new URL.
//
// Adding a site means filling in a bgSiteProfile; the scraping, caching,
// expiry handling and refresh-on-play are shared.

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// bgSiteProfile describes one CMS instance.
type bgSiteProfile struct {
	// ID is the builtin-preset id and the prefix on channel ids, e.g. "bgtv".
	ID string
	// Label is the human source name shown in the UI.
	Label string
	// Group is the group-title written into the generated M3U.
	Group string
	// Host is the public site, scheme included, no trailing slash.
	Host string
	// CDNHost serves the player page, when it differs from Host.
	CDNHost string
	// PagePath builds the public channel page path for a slug.
	PagePath func(slug string) string
	// PlayerPath builds the player page path for a slug.
	PlayerPath func(slug string) string
	// ListPath is the page that lists channels, used for discovery.
	ListPath string
	// AnchorRE matches a channel link on a listing page. Group 2 must be the
	// slug and group 3 the inner HTML of the link (used for the name and logo).
	AnchorRE *regexp.Regexp
}

var bgSites = []bgSiteProfile{
	{
		ID:         "bgtv_seirsanduk",
		Label:      "BG Live TV · Seirsanduk",
		Group:      "Bulgaria",
		Host:       "https://www.seirsanduk.us",
		ListPath:   "/",
		PagePath: func(slug string) string {
			return "/" + strings.Trim(slug, "/") + "-online"
		},
		PlayerPath: func(slug string) string {
			return "/?id=" + url.QueryEscape(slug)
		},
		AnchorRE: regexp.MustCompile(`(?is)<a\b[^>]*href=["']([^"']*/([a-z0-9-]+)-online/?)[\"'][^>]*>(.*?)</a>`),
	},
}

// bgSiteByID returns the profile for a preset id.
func bgSiteByID(id string) *bgSiteProfile {
	for i := range bgSites {
		if bgSites[i].ID == id {
			return &bgSites[i]
		}
	}
	return nil
}

// bgSiteForURL reports which site a channel page belongs to.
func bgSiteForURL(raw string) *bgSiteProfile {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	for i := range bgSites {
		if bgHostMatches(&bgSites[i], host) {
			return &bgSites[i]
		}
	}
	return nil
}

// pageURL is the absolute public channel page for a slug.
func (p *bgSiteProfile) pageURL(slug string) string {
	return strings.TrimRight(p.Host, "/") + p.PagePath(slug)
}

// playerURL is the absolute player page for a slug.
func (p *bgSiteProfile) playerURL(slug string) string {
	if p.PlayerPath == nil {
		return ""
	}
	base := p.Host
	if p.CDNHost != "" {
		base = p.CDNHost
	}
	return strings.TrimRight(base, "/") + p.PlayerPath(slug)
}

// referer is what the player page and the CDN expect to see.
func (p *bgSiteProfile) referer() string {
	return strings.TrimRight(p.Host, "/") + "/"
}

// headers builds the request headers a site requires. The set is deliberately
// browser-like: these portals sit behind bot filters that answer a bare request
// with the homepage or with an "are you human" page instead of the channel.
func (p *bgSiteProfile) headers() map[string]string {
	return map[string]string{
		"User-Agent":                bgTVUserAgent,
		"Referer":                   p.referer(),
		"Accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		"Accept-Language":           "bg-BG,bg;q=0.9,en-US;q=0.8,en;q=0.7",
		"Upgrade-Insecure-Requests": "1",
		"Sec-Fetch-Site":            "same-site",
		"Sec-Fetch-Mode":            "navigate",
		"Sec-Fetch-Dest":            "iframe",
	}
}

// headersFor builds the request headers for one target on this site. A CDN host
// rejects a request whose Referer is the site's own page, so the Referer follows
// the host being fetched: a browser loads the player from the CDN, and the CDN's
// own root is then what the stream is fetched with.
func (p *bgSiteProfile) headersFor(target string) map[string]string {
	return p.headersWithReferer(target, "")
}

// headersWithReferer is headersFor with an explicit Referer: the page that
// embeds the target - the channel page for a player, the player for a stream.
// That is what a browser sends and what the ad/bot filters look at.
func (p *bgSiteProfile) headersWithReferer(target, referer string) map[string]string {
	hdrs := p.headers()
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil || u.Hostname() == "" {
		if referer != "" {
			hdrs["Referer"] = referer
		}
		return hdrs
	}
	host := strings.ToLower(u.Hostname())
	siteHost := hostOf(p.Host)
	if siteHost != "" && host != siteHost {
		hdrs["Referer"] = "https://" + host + "/"
		hdrs["Origin"] = "https://" + host
		hdrs["Sec-Fetch-Site"] = "cross-site"
	}
	if referer != "" {
		hdrs["Referer"] = referer
	}
	return hdrs
}

// hostOf returns the lowercased hostname of an absolute URL, or "".
func hostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// slugFromPageURL extracts the channel slug from a channel page or player URL
// belonging to this site.
func (p *bgSiteProfile) slugFromPageURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", false
	}
	if !bgHostMatches(p, u.Hostname()) {
		return "", false
	}
	// Player forms carry the slug as a query parameter.
	for _, key := range []string{"my", "id"} {
		if v := strings.TrimSpace(u.Query().Get(key)); v != "" {
			return v, true
		}
	}
	// Public pages end in /<slug>-online.
	path := strings.TrimRight(u.Path, "/")
	name := path[strings.LastIndex(path, "/")+1:]
	if strings.HasSuffix(name, "-online") {
		if slug := strings.TrimSuffix(name, "-online"); slug != "" {
			return slug, true
		}
	}
	return "", false
}

// bgHostMatches reports whether host belongs to the profile.
func bgHostMatches(p *bgSiteProfile, host string) bool {
	host = strings.ToLower(host)
	for _, h := range []string{p.Host, p.CDNHost} {
		if h == "" {
			continue
		}
		hu, err := url.Parse(h)
		if err != nil {
			continue
		}
		if strings.EqualFold(hu.Hostname(), host) {
			return true
		}
	}
	return false
}

// isBGPage reports whether a catalog URL is one of our channel pages, so the
// resolver knows to refresh it instead of playing it directly.
func isBGPage(raw string) bool {
	return bgSiteForURL(raw) != nil
}

// channelPageURL returns the absolute channel page for a catalog entry, given
// the stored relative page path.
func bgChannelPageURL(profile *bgSiteProfile, stored string) string {
	if stored == "" {
		return ""
	}
	if strings.HasPrefix(stored, "http://") || strings.HasPrefix(stored, "https://") {
		return stored
	}
	return strings.TrimRight(profile.Host, "/") + "/" + strings.TrimLeft(stored, "/")
}

// bgIsTLSClientError is a tiny helper so a CDN that answers a handshake
// failure is not retried pointlessly within the same resolve.
func bgIsTLSClientError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "tls") || strings.Contains(msg, "handshake")
}

// bgClient is the shared HTTP client for site scraping.
func bgClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout}
}

// ctxWithTimeout is a small convenience for the profile path.
func ctxWithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, d)
}

// bgAbsURL resolves href against page.
func bgAbsURL(page, href string) string {
	base, err := url.Parse(strings.TrimSpace(page))
	if err != nil {
		return ""
	}
	ref, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return ""
	}
	return base.ResolveReference(ref).String()
}

// isBGScrapeSource reports whether a preset id is a scraped BG site.
func isBGScrapeSource(id string) bool {
	return bgSiteByID(id) != nil
}

// discoverBGScrapeSource lists channels for one scraped site.
func discoverBGScrapeSource(ctx context.Context, id string, client *http.Client) (string, error) {
	profile := bgSiteByID(id)
	if profile == nil {
		return "", errNotBGTVPage
	}
	return discoverBGTVSiteM3U(ctx, profile, client)
}

// bgGateRE matches the page a CDN returns instead of a player when the request
// does not look like a real browser session: an ad-block wall, a bot check, a
// security interstitial. Recognising it turns "the page has no stream" into the
// actual reason.
var bgGateRE = regexp.MustCompile(`(?i)(адблокер|adblock|ad-?blocker|just a moment|checking your browser|cf-browser-verification|security verification|are you a robot|captcha)`)

// looksGated reports whether a body is a gate page rather than a player.
func looksGated(body []byte) bool {
	return len(body) > 0 && bgGateRE.Match(body)
}
