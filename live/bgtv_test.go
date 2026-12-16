package live

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func resetBGTVState() {
	bgTVListStateCache.mu.Lock()
	bgTVListStateCache.content = ""
	bgTVListStateCache.fetchedAt = time.Time{}
	bgTVListStateCache.mu.Unlock()
	bgTVStreamCache.mu.Lock()
	bgTVStreamCache.m = make(map[string]bgTVStreamEntry)
	bgTVStreamCache.mu.Unlock()
}

func TestBuiltinPresetsIncludeSeirsandukScraper(t *testing.T) {
	var found *ExtraSource
	for i := range builtinPresets {
		if builtinPresets[i].ID == bgTVScraperID {
			found = &builtinPresets[i]
		}
	}
	if found == nil {
		t.Fatal("bgtv_seirsanduk preset is missing")
	}
	if found.Kind != "scrape" {
		t.Errorf("kind = %q, want scrape", found.Kind)
	}
	if !found.Enabled {
		t.Error("seirsanduk should be enabled by default: it is the only login-free BG source")
	}
	if !IsValidExtraHTTPURL(found.URL) {
		t.Errorf("preset URL %q is not a valid http(s) URL", found.URL)
	}
}

func TestParseBGTVChannelList(t *testing.T) {
	body := []byte(`<html>
<a href="/hd-bnt-1-hd-online"><img src="/images/tvlogo/bnt-1-hd.png">BNT 1 HD</a>
<a href="/hd-bnt-1-hd-online">duplicate</a>
<a href="/nova-hd-online"><img src="/images/tvlogo/nova.png">Nova &amp; News</a>
<a href="/index.php">no channel</a>
</html>`)
	got := parseBGTVChannelList(body, bgTVUpstream)
	if strings.Count(got, "#EXTINF") != 2 {
		t.Fatalf("expected duplicate slugs to be removed; got:\n%s", got)
	}
	for _, want := range []string{
		`tvg-id="bgtv_hd-bnt-1-hd"`,
		`tvg-name="BNT 1 HD"`,
		"Nova & News",
		"https://www.seirsanduk.us/hd-bnt-1-hd-online",
		`tvg-logo="https://www.seirsanduk.us/images/tvlogo/bnt-1-hd.png"`,
		`group-title="Bulgaria"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("playlist missing %q:\n%s", want, got)
		}
	}
}

func TestSeirsandukChannelIDAcceptsBothPageForms(t *testing.T) {
	cases := []struct {
		url  string
		want string
		ok   bool
	}{
		{"https://www.seirsanduk.us/hd-bnt-1-hd-online", "hd-bnt-1-hd", true},
		{"https://seirsanduk.us/nova-hd-online/", "nova-hd", true},
		{"https://www.seirsanduk.us/?id=hd-bnt-1-hd", "hd-bnt-1-hd", true},
		{"http://seirsanduk.us/?id=btv-hd", "btv-hd", true},
		{"https://example.com/nova-hd-online", "", false},
	}
	for _, tc := range cases {
		got, ok := seirsandukChannelID(tc.url)
		if ok != tc.ok || got != tc.want {
			t.Errorf("seirsandukChannelID(%q) = (%q, %v), want (%q, %v)", tc.url, got, ok, tc.want, tc.ok)
		}
		if isBGTVPage(tc.url) != tc.ok {
			t.Errorf("isBGTVPage(%q) = %v, want %v", tc.url, !tc.ok, tc.ok)
		}
	}
}

func TestScrapeBGTVStreamReadsJWPlayerFile(t *testing.T) {
	resetBGTVState()
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		if r.Header.Get("Referer") != bgTVReferer {
			t.Errorf("Referer = %q, want %q", r.Header.Get("Referer"), bgTVReferer)
		}
		if r.Header.Get("User-Agent") != bgTVUserAgent {
			t.Errorf("User-Agent = %q, want the site UA", r.Header.Get("User-Agent"))
		}
		_, _ = w.Write([]byte(`<script>jwplayer("p").setup({file:"https://cdn11.glebul.com/live/btv/index.m3u8?e=1770000000&hash=abc"});</script>`))
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	// scrapeBGTVStream builds its own target on the real host, so exercise the
	// extraction through the same helper it uses.
	body, err := fetchBGTV(context.Background(), srv.Client(), srv.URL+"/?id=btv-hd")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if gotPath != "/?id=btv-hd" {
		t.Errorf("requested %q", gotPath)
	}
	m := bgTVFileRE.FindSubmatch(body)
	if m == nil {
		t.Fatal("jwplayer file: URL not extracted")
	}
	stream, ok := normaliseBGTVStreamURL(string(m[1]))
	if !ok {
		t.Fatal("extracted stream URL was rejected")
	}
	if stream != "https://cdn11.glebul.com/live/btv/index.m3u8?e=1770000000&hash=abc" {
		t.Errorf("stream = %q", stream)
	}
	if _, ok := seirsandukChannelID(u.String()); ok {
		t.Error("test server URL should not be treated as a seirsanduk page")
	}
}

func TestNormaliseBGTVStreamURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{`https:\/\/cdn11.glebul.com\/live\/bnt1\/index.m3u8?e=1&hash=x`, "https://cdn11.glebul.com/live/bnt1/index.m3u8?e=1&hash=x"},
		{"https://mx86.glebul.com/a/b.m3u8", "https://mx86.glebul.com/a/b.m3u8"},
	}
	for _, tc := range cases {
		got, ok := normaliseBGTVStreamURL(tc.in)
		if !ok || got != tc.want {
			t.Errorf("normaliseBGTVStreamURL(%q) = (%q, %v), want %q", tc.in, got, ok, tc.want)
		}
	}
	for _, bad := range []string{"", "not a url", "live/a/index.m3u8", "ftp://host/a.m3u8"} {
		if got, ok := normaliseBGTVStreamURL(bad); ok {
			t.Errorf("normaliseBGTVStreamURL(%q) = %q, want rejection", bad, got)
		}
	}
	// A player may write the manifest as a path on its own host; it is kept and
	// resolved against the page by the caller.
	if got, ok := normaliseBGTVStreamURL("/live/a/index.m3u8"); !ok || got != "/live/a/index.m3u8" {
		t.Errorf("a bare manifest path should be returned unresolved, got (%q,%v)", got, ok)
	}
}

// A manifest written as a path must be resolved against the page it came from,
// and a relative path with no page is not usable.
func TestBGFirstStreamResolvesRelativeManifest(t *testing.T) {
	body := []byte(`<script>var p={file:"/live/btv/index.m3u8?e=5&hash=z"};</script>`)
	got, err := firstBGTVStreamInPage(body, "https://www.seirsanduk.us/?id=btv")
	if err != nil {
		t.Fatalf("relative manifest not resolved: %v", err)
	}
	if got != "https://www.seirsanduk.us/live/btv/index.m3u8?e=5&hash=z" {
		t.Errorf("resolved stream = %q", got)
	}
	if _, err := firstBGTVStreamIn(body); err == nil {
		t.Error("without a page a relative manifest must not be returned")
	}
	// The escaped-slash form and an unquoted URL are both common.
	body = []byte(`<script>src=https:\/\/mx86.glebul.com\/live\/a\/index.m3u8</script>`)
	if got, err := firstBGTVStreamIn(body); err != nil || !strings.Contains(got, "mx86.glebul.com/live/a/index.m3u8") {
		t.Errorf("escaped/unquoted manifest not read: %q %v", got, err)
	}
}

func TestBGTVExpiryOfReadsSignedExpiry(t *testing.T) {
	now := time.Unix(1_760_000_000, 0)
	exp := now.Add(90 * time.Minute).Unix()
	got := bgTVExpiryOf("https://cdn11.glebul.com/a/index.m3u8?e="+strconv.FormatInt(exp, 10)+"&hash=x", now)
	if got.Unix() != exp {
		t.Errorf("expiry = %d, want %d", got.Unix(), exp)
	}
	// No/invalid expiry parameter falls back to the default TTL.
	if got := bgTVExpiryOf("https://cdn11.glebul.com/a/index.m3u8", now); !got.Equal(now.Add(bgTVStreamDefaultTTL)) {
		t.Errorf("fallback expiry = %v", got)
	}
	if got := bgTVExpiryOf("https://cdn11.glebul.com/a/index.m3u8?e=4102444800", now); got.Unix() != 4102444800 {
		t.Errorf("future-dated expiry = %v", got)
	}
}

func TestBGTVSignedURLCacheRenewsBeforeExpiry(t *testing.T) {
	resetBGTVState()
	now := time.Now()
	// The cache is keyed per site; a bare slug would never be found.
	bgTVStreamPut(bgTVScraperID+":btv-hd", bgTVStreamEntry{
		url:       "https://cdn11.glebul.com/btv/index.m3u8?e=1&hash=a",
		expiresAt: now.Add(90 * time.Minute),
		renewsAt:  now.Add(80 * time.Minute),
		fetchedAt: now,
	})
	// A fresh entry must be served without touching the network.
	got, err := refreshBGTVStream(context.Background(), nil, bgTVChannelPage(bgTVUpstream, "btv-hd"))
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if !strings.Contains(got, "hash=a") {
		t.Errorf("cached URL not reused, got %q", got)
	}
}

func TestBGTVListCacheServesWithinTTL(t *testing.T) {
	resetBGTVState()
	bgTVListStore("#EXTM3U\n#EXTINF:-1,Kanal\nhttps://www.seirsanduk.us/kanal-online\n")
	if _, ok := bgTVListSnapshot(false); !ok {
		t.Fatal("freshly stored channel list should be served from cache")
	}
	bgTVListStateCache.mu.Lock()
	bgTVListStateCache.fetchedAt = time.Now().Add(-bgTVListTTL - time.Minute)
	bgTVListStateCache.mu.Unlock()
	if _, ok := bgTVListSnapshot(false); ok {
		t.Error("expired list must not be served as fresh")
	}
	if _, ok := bgTVListSnapshot(true); !ok {
		t.Error("expired list should still be available as a stale fallback")
	}
	bgTVListStateCache.mu.Lock()
	bgTVListStateCache.fetchedAt = time.Now().Add(-bgTVListStaleTTL - time.Minute)
	bgTVListStateCache.mu.Unlock()
	if _, ok := bgTVListSnapshot(true); ok {
		t.Error("very old list must not be served at all")
	}
	resetBGTVState()
}

func TestSeirsandukChannelsMergeAsBackups(t *testing.T) {
	// A seirsanduk entry is named after the channel, so an existing channel from
	// another BG playlist should gain it as a mirror instead of a duplicate.
	base := []Channel{{ID: "tv:BNT1.bg", Name: "BNT 1", Key: "bnt1", StreamURL: "https://shift03.isp.bg/BNT1_HD/index.m3u8"}}
	extra := parseBGTVChannelList([]byte(`<a href="/hd-bnt-1-hd-online">BNT 1</a>`), bgTVUpstream)

	merged, backups, added, _ := MergeExtraM3U(base, "BG Live TV · Seirsanduk", extra, true, false)
	if added != 0 || backups != 1 {
		t.Fatalf("added/backups = %d/%d, want 0/1", added, backups)
	}
	if len(merged) != 1 || len(merged[0].NamedSources) != 1 {
		t.Fatalf("merged = %+v, want one channel with a mirror", merged)
	}
	if !strings.HasSuffix(merged[0].NamedSources[0].URL, "/hd-bnt-1-hd-online") {
		t.Errorf("mirror URL = %q, want the seirsanduk channel page", merged[0].NamedSources[0].URL)
	}
}
