package providers

import (
	"net/url"
	"strings"
	"testing"
)

func TestParseTabiiCataloguePageExtractsMoviesAndNextPage(t *testing.T) {
	page := `<!doctype html>
<html><head>
<script type="application/ld+json">{
  "@context":"https://schema.org",
  "@graph":[
    {"@type":"Movie","@id":"movie-1","name":"Bir Tabii Filmi","url":"/catalogue/film/bir-tabii-filmi","datePublished":"2024-05-01","image":"https://cdn.tabii.com/posters/movie-1.jpg"},
    {"@type":"TVSeries","name":"Bir Tabii Dizisi","url":"/catalogue/series/bir-tabii-dizisi"}
  ]
}</script>
</head><body>
<article class="catalogue-movie-card">
  <a href="/catalogue/film/ikinci-film"><img src="/images/second.jpg" alt="İkinci Film"></a>
  <span>2023</span>
</article>
<a rel="next" href="/catalogue?page=2">Next</a>
</body></html>`

	items, next, err := parseTabiiCataloguePage(page, tabiiCatalogueURL)
	if err != nil {
		t.Fatalf("parse catalogue: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d movies, want 2: %#v", len(items), items)
	}
	if items[0].Title != "Bir Tabii Filmi" || items[0].Year != "2024" || items[0].PosterURL != "https://cdn.tabii.com/posters/movie-1.jpg" {
		t.Errorf("JSON-LD movie parsed incorrectly: %#v", items[0])
	}
	if items[1].Title != "İkinci Film" || items[1].Year != "2023" {
		t.Errorf("HTML movie card parsed incorrectly: %#v", items[1])
	}
	if next != "https://corporate.tabii.com/catalogue?page=2" {
		t.Errorf("next page = %q, want catalogue page 2", next)
	}
}

func TestTabiiCatalogueLinkRejectsExternalHosts(t *testing.T) {
	base, err := url.Parse(tabiiCatalogueURL)
	if err != nil {
		t.Fatal(err)
	}
	if got := catalogueLink(base, "https://example.com/catalogue/movie"); got != "" {
		t.Fatalf("external catalogue link was accepted: %q", got)
	}
	if got := catalogueLink(base, "/catalogue/movie/one#details"); !strings.HasSuffix(got, "/catalogue/movie/one") {
		t.Fatalf("same-site link did not resolve cleanly: %q", got)
	}
	if got := officialLink(base, "https://www.tabii.com/tr/detail/123"); got == "" {
		t.Fatal("official tabii.com title page was rejected")
	}
}
