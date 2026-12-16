package live

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// Offline tests for the shared BG site layer. Nothing here touches the network:
// the point is that the slug/URL handling is right, since that is what decides
// whether every channel resolves to its own stream.

func TestBGProfilesAreWellFormed(t *testing.T) {
	if len(bgSites) == 0 {
		t.Fatal("no BG sites registered")
	}
	seen := map[string]bool{}
	for _, p := range bgSites {
		if p.ID == "" || p.Label == "" || p.Host == "" || p.Group == "" {
			t.Fatalf("incomplete profile: %+v", p)
		}
		if seen[p.ID] {
			t.Fatalf("duplicate site id %q", p.ID)
		}
		seen[p.ID] = true
		if p.PagePath == nil || p.PlayerPath == nil || p.AnchorRE == nil {
			t.Fatalf("%s: missing builders or pattern", p.ID)
		}
		if !strings.HasPrefix(p.Host, "https://") {
			t.Fatalf("%s: host should be https, got %q", p.ID, p.Host)
		}
	}
}

func TestBGProfileURLs(t *testing.T) {
	seir := bgSiteByID(bgTVScraperID)
	if seir == nil {
		t.Fatal("seirsanduk profile missing")
	}
	if got := seir.pageURL("btv"); got != "https://www.seirsanduk.us/btv-online" {
		t.Fatalf("seirsanduk page url: %s", got)
	}
	if got := seir.playerURL("btv"); got != "https://www.seirsanduk.us/?id=btv" {
		t.Fatalf("seirsanduk player url: %s", got)
	}
}

func TestBGSlugExtraction(t *testing.T) {
	seir := bgSiteByID(bgTVScraperID)

	cases := []struct {
		name    string
		profile *bgSiteProfile
		url     string
		want    string
		ok      bool
	}{
		{"seirsanduk .us page", seir, "https://www.seirsanduk.us/btv-online", "btv", true},
		{"seirsanduk .us player", seir, "https://www.seirsanduk.us/?id=btv", "btv", true},
		{"seirsanduk .us trailing slash", seir, "https://www.seirsanduk.us/diema-sport-online/", "diema-sport", true},
		{"wrong host", seir, "https://example.com/btv-online", "", false},
		{"garbage", seir, "not a url", "", false},
	}
	for _, c := range cases {
		got, ok := c.profile.slugFromPageURL(c.url)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: got (%q,%v) want (%q,%v)", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestBGSiteForURLRouting(t *testing.T) {
	// A page URL must route to its own site, and a URL we do not own must route
	// nowhere at all: that is the bug class that made channels play another
	// channel's stream.
	if p := bgSiteForURL("https://www.seirsanduk.us/btv-online"); p == nil || p.Host != "https://www.seirsanduk.us" {
		t.Fatalf("current seirsanduk page routed to %v", p)
	}
	if p := bgSiteForURL("https://www.youtube.com/watch?v=x"); p != nil {
		t.Fatalf("unrelated host must not route, got %s", p.ID)
	}
	if isBGPage("https://example.com/x") {
		t.Fatal("isBGPage must reject unrelated urls")
	}
}

func TestBGListParsingSeirsandukShape(t *testing.T) {
	// The original pattern captures the slug in group 2 and the HTML in 3;
	// guard that the shared parser still handles that arity.
	html := `<a href="https://www.seirsanduk.us/btv-online"><img src="/i/btv.png">bTV</a>`
	profile := bgSiteByID(bgTVScraperID)
	got := parseBGTVSiteList([]byte(html), profile)
	if !strings.Contains(got, "tvg-id=\"bgtv_seirsanduk_btv\"") {
		t.Fatalf("seirsanduk-shaped anchors broke:\n%s", got)
	}
	if !strings.Contains(got, "https://www.seirsanduk.us/btv-online") {
		t.Fatalf("page url wrong:\n%s", got)
	}
}

func TestBGScrapeSourceRouting(t *testing.T) {
	if !isBGScrapeSource(bgTVScraperID) {
		t.Fatal("seirsanduk should be a scrape source")
	}
	if isBGScrapeSource("iptv_org_bg") {
		t.Fatal("an m3u preset must not be treated as a scrape source")
	}
	// An unknown id must fail rather than scrape the wrong host.
	if _, err := discoverBGScrapeSource(context.Background(), "nope", &http.Client{}); err == nil {
		t.Fatal("unknown source should error")
	}
}

func TestBGPresetsExistInGo(t *testing.T) {
	// The scraper must be in the preset table the server uses, enabled by
	// default, pointing at the profile's own host.
	var found bool
	for _, p := range builtinPresets {
		if p.ID == bgTVScraperID {
			found = true
			if p.Kind != "scrape" {
				t.Fatalf("seirsanduk kind should be scrape, got %q", p.Kind)
			}
			if !p.Enabled {
				t.Error("seirsanduk should be on by default")
			}
			if p.URL != bgTVUpstream {
				t.Fatalf("preset url %q should match the profile host", p.URL)
			}
		}
	}
	if !found {
		t.Fatal("seirsanduk preset missing from builtinPresets")
	}
	// The removed source must not linger anywhere.
	for _, p := range builtinPresets {
		if p.ID == "bgtv_gledai" {
			t.Fatal("the removed gledaitv preset is still in the table")
		}
	}
	if bgSiteByID("bgtv_gledai") != nil {
		t.Fatal("the removed gledaitv profile is still registered")
	}
}

func TestBGAnchorPatternsAreValid(t *testing.T) {
	for _, p := range bgSites {
		if _, err := regexp.Compile(p.AnchorRE.String()); err != nil {
			t.Fatalf("%s: anchor pattern invalid: %v", p.ID, err)
		}
	}
}
