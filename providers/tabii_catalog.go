package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	xhtml "golang.org/x/net/html"
)

const tabiiCatalogueURL = "https://corporate.tabii.com/catalogue"

// TabiiMovie is one movie listed in Tabii's public catalogue.
type TabiiMovie struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Year      string `json:"year,omitempty"`
	PosterURL string `json:"poster_url,omitempty"`
	URL       string `json:"url"`
}

var (
	tabiiYearRE = regexp.MustCompile(`\b(?:19|20)\d{2}\b`)
	tabiiCache  struct {
		sync.Mutex
		items  []TabiiMovie
		expires time.Time
	}
)

// ScrapeTabiiMovies fetches the public catalogue, follows same-site next links,
// and caches the result for 30 minutes to avoid repeatedly hitting Tabii.
func ScrapeTabiiMovies(ctx context.Context) ([]TabiiMovie, error) {
	tabiiCache.Lock()
	if tabiiCache.items != nil && time.Now().Before(tabiiCache.expires) {
		items := append([]TabiiMovie(nil), tabiiCache.items...)
		tabiiCache.Unlock()
		return items, nil
	}
	tabiiCache.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	seenPages, seenMovies := map[string]bool{}, map[string]bool{}
	var movies []TabiiMovie
	pageURL := tabiiCatalogueURL
	for page := 0; page < 40 && pageURL != ""; page++ {
		u, err := url.Parse(pageURL)
		if err != nil || u.Host != "corporate.tabii.com" || !strings.HasPrefix(u.Path, "/catalogue") {
			return nil, fmt.Errorf("invalid Tabii catalogue page link")
		}
		pageURL = u.String()
		if seenPages[pageURL] {
			break
		}
		seenPages[pageURL] = true
		body, status, err := FetchString(ctx, pageURL, DefaultHeaders("https://corporate.tabii.com/"))
		if err != nil {
			return nil, fmt.Errorf("fetch Tabii catalogue: %w", err)
		}
		if status < 200 || status >= 400 {
			return nil, fmt.Errorf("Tabii catalogue returned HTTP %d", status)
		}
		items, next, err := parseTabiiCataloguePage(body, pageURL)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			key := item.URL
			if key == "" {
				key = strings.ToLower(item.Title)
			}
			if key != "" && !seenMovies[key] {
				seenMovies[key] = true
				movies = append(movies, item)
			}
		}
		pageURL = next
	}

	if len(movies) == 0 {
		return nil, fmt.Errorf("no Tabii movie entries found in catalogue HTML")
	}
	tabiiCache.Lock()
	tabiiCache.items = make([]TabiiMovie, len(movies))
	copy(tabiiCache.items, movies)
	tabiiCache.expires = time.Now().Add(30 * time.Minute)
	tabiiCache.Unlock()
	return movies, nil
}

func parseTabiiCataloguePage(source, pageURL string) ([]TabiiMovie, string, error) {
	base, err := url.Parse(pageURL)
	if err != nil {
		return nil, "", err
	}
	root, err := xhtml.Parse(strings.NewReader(source))
	if err != nil {
		return nil, "", err
	}
	var movies []TabiiMovie
	var next string
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Data == "script" && strings.Contains(strings.ToLower(attr(n, "type")), "json") {
			var value any
			if json.Unmarshal([]byte(nodeText(n)), &value) == nil {
				movies = append(movies, moviesInJSON(value, base)...)
			}
		}
		if n.Type == xhtml.ElementNode && n.Data == "a" {
			href := attr(n, "href")
			label := strings.ToLower(attr(n, "aria-label") + " " + attr(n, "title") + " " + nodeText(n))
			isNext := strings.EqualFold(attr(n, "rel"), "next") ||
				strings.Contains(strings.ToLower(attr(n, "class")), "next") ||
				strings.Contains(label, "next") || strings.Contains(label, "sonraki") || strings.Contains(label, "ileri")
			if next == "" && isNext {
				next = catalogueLink(base, href)
			}
			kind := strings.ToLower(attr(n, "class") + " " + attr(n, "data-type") + " " + attr(n, "data-content-type"))
			if strings.Contains(kind, "movie") || strings.Contains(kind, "film") {
				if item, ok := movieCard(n, base); ok {
					movies = append(movies, item)
				}
			}
		}
		if n.Type == xhtml.ElementNode {
			kind := strings.ToLower(attr(n, "class") + " " + attr(n, "data-type") + " " + attr(n, "data-content-type"))
			if n.Data != "a" && (strings.Contains(kind, "movie") || strings.Contains(kind, "film")) {
				if item, ok := movieCard(n, base); ok {
					movies = append(movies, item)
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(root)
	return movies, next, nil
}

func moviesInJSON(value any, base *url.URL) []TabiiMovie {
	var out []TabiiMovie
	var walk func(any)
	walk = func(v any) {
		switch item := v.(type) {
		case []any:
			for _, child := range item {
				walk(child)
			}
		case map[string]any:
			kind := strings.ToLower(fmt.Sprint(first(item, "@type", "type", "mediaType", "media_type", "contentType", "contentTypeName", "programType", "category", "kind")))
			if strings.Contains(kind, "movie") || strings.Contains(kind, "film") {
				title := strings.TrimSpace(fmt.Sprint(first(item, "name", "title", "headline")))
				if title != "" && title != "<nil>" {
					movieURL := officialLink(base, fmt.Sprint(first(item, "url", "href", "detailUrl", "slug")))
					if movieURL == "" {
						movieURL = tabiiCatalogueURL
					}
					poster := first(item, "image", "poster", "posterUrl", "imageUrl")
					if images, ok := poster.([]any); ok && len(images) > 0 {
						poster = images[0]
					}
					if image, ok := poster.(map[string]any); ok {
						poster = first(image, "url", "contentUrl", "src")
					}
					posterURL := ""
					if posterString, ok := poster.(string); ok {
						posterURL = assetURL(base, posterString)
					}
					year := tabiiYearRE.FindString(fmt.Sprint(first(item, "year", "releaseYear", "datePublished")))
					id := strings.TrimSpace(fmt.Sprint(first(item, "id", "contentId", "slug")))
					if id == "" || id == "<nil>" {
						id = movieURL
					}
					out = append(out, TabiiMovie{ID: id, Title: html.UnescapeString(title), Year: year, PosterURL: posterURL, URL: movieURL})
				}
			}
			for _, child := range item {
				walk(child)
			}
		}
	}
	walk(value)
	return out
}

func movieCard(n *xhtml.Node, base *url.URL) (TabiiMovie, bool) {
	anchor := n
	if n.Data != "a" {
		anchor = find(n, func(node *xhtml.Node) bool { return node.Data == "a" })
	}
	if anchor == nil {
		return TabiiMovie{}, false
	}
	u := officialLink(base, attr(anchor, "href"))
	if u == "" {
		return TabiiMovie{}, false
	}
	img := find(n, func(node *xhtml.Node) bool { return node.Data == "img" })
	title, poster := attr(anchor, "title"), ""
	if img != nil {
		if title == "" {
			title = firstString(attr(img, "alt"), attr(img, "title"))
		}
		poster = firstString(attr(img, "src"), attr(img, "data-src"), attr(img, "data-lazy-src"))
	}
	if title == "" {
		title = firstString(attr(n, "data-title"), attr(n, "aria-label"), nodeText(n))
	}
	title = strings.TrimSpace(html.UnescapeString(title))
	if title == "" {
		return TabiiMovie{}, false
	}
	return TabiiMovie{ID: u, Title: title, Year: tabiiYearRE.FindString(nodeText(n)), PosterURL: assetURL(base, poster), URL: u}, true
}

func first(m map[string]any, keys ...string) any {
	for _, key := range keys {
		if value := m[key]; value != nil {
			return value
		}
	}
	return nil
}

func catalogueLink(base *url.URL, raw string) string {
	u := officialLink(base, raw)
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host != "corporate.tabii.com" || !strings.HasPrefix(parsed.Path, "/catalogue") {
		return ""
	}
	return u
}

func officialLink(base *url.URL, raw string) string {
	raw = strings.TrimSpace(html.UnescapeString(raw))
	if raw == "" || raw == "<nil>" || strings.HasPrefix(strings.ToLower(raw), "javascript:") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	resolved := base.ResolveReference(u)
	if resolved.Scheme != "https" || (resolved.Host != "tabii.com" && !strings.HasSuffix(resolved.Host, ".tabii.com")) {
		return ""
	}
	resolved.Fragment = ""
	return resolved.String()
}

func assetURL(base *url.URL, raw string) string {
	return officialLink(base, raw)
}

func firstString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func attr(n *xhtml.Node, key string) string {
	for _, attribute := range n.Attr {
		if strings.EqualFold(attribute.Key, key) {
			return attribute.Val
		}
	}
	return ""
}

func find(n *xhtml.Node, match func(*xhtml.Node) bool) *xhtml.Node {
	if match(n) {
		return n
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if found := find(child, match); found != nil {
			return found
		}
	}
	return nil
}

func nodeText(n *xhtml.Node) string {
	var text strings.Builder
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		if node.Type == xhtml.TextNode {
			text.WriteByte(' ')
			text.WriteString(node.Data)
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(text.String()), " ")
}
