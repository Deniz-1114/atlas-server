package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// vixsrcFixtureEmbed renders the embed page shape observed in production:
// inline JS player config with canPlayFHD, masterPlaylist{url}, token, expires.
func vixsrcFixtureEmbed(expires int64, playlistPath string) string {
	return fmt.Sprintf(`<!DOCTYPE html>
<html><head><title>VixSrc</title><script>
window.playerConfig = {
    canPlayFHD: true,
    masterPlaylist: {
        url: "%s",
        token: "fixture-token-abc",
        expires: "%d"
    }
};
</script></head><body><video class="jw-video" src="blob:https://fixture/player"></video></body></html>`,
		strings.ReplaceAll(playlistPath, "/", `\/`), expires)
}

const vixsrcFixtureMaster = `#EXTM3U
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="English",LANGUAGE="en",URI="subs/en.m3u8"
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="Türkçe",LANGUAGE="tr",URI="subs/tr.vtt"
#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080,CODECS="avc1.640028,mp4a.40.2"
1080/index.m3u8?token=fixture-token-abc&expires=1
#EXT-X-STREAM-INF:BANDWIDTH=1500000,RESOLUTION=1280x720
720/index.m3u8?token=fixture-token-abc&expires=1
`

// newVixsrcFixture spins a fake vixsrc.to (API → embed → master playlist) and
// points the provider at it.
func newVixsrcFixture(t *testing.T, handleAPI func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	expires := time.Now().Unix() + 3600
	mux := http.NewServeMux()
	if handleAPI != nil {
		mux.HandleFunc("/api/", handleAPI)
	}
	mux.HandleFunc("/embed/", func(w http.ResponseWriter, r *http.Request) {
		playlistPath := "/hls/master.m3u8"
		if strings.Contains(r.URL.Path, "tv") {
			playlistPath = "/hls/tv.m3u8"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, vixsrcFixtureEmbed(expires, playlistPath))
	})
	mux.HandleFunc("/hls/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		fmt.Fprint(w, vixsrcFixtureMaster)
	})
	srv := httptest.NewServer(mux)
	VixsrcBaseURLOverride = srv.URL
	t.Cleanup(func() {
		VixsrcBaseURLOverride = ""
		srv.Close()
	})
	return srv
}

func TestVixsrcResolveMovie(t *testing.T) {
	var apiHit bool
	srv := newVixsrcFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/movie/693134" {
			http.NotFound(w, r)
			return
		}
		apiHit = true
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"src":"/embed/abc123"}`)
	})

	p := &VixsrcProvider{}
	res, err := p.ResolveStream(context.Background(), "movie:693134")
	if err != nil {
		t.Fatalf("ResolveStream failed: %v", err)
	}
	if !apiHit {
		t.Fatalf("expected /api/movie/693134 to be called")
	}

	u := res.Primary.URL
	for _, want := range []string{
		"/hls/master.m3u8",
		"token=fixture-token-abc",
		"expires=",
		"h=1",
		"lang=en",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("stream URL %q missing %q", u, want)
		}
	}
	if res.Primary.Quality != "1080p" {
		t.Errorf("quality = %q, want 1080p", res.Primary.Quality)
	}
	if !res.Primary.IsHLS {
		t.Errorf("expected IsHLS")
	}
	wantReferer := srv.URL + "/movie/693134"
	if res.Primary.Headers["Referer"] != wantReferer {
		t.Errorf("Referer = %q, want %q", res.Primary.Headers["Referer"], wantReferer)
	}

	// Only direct .vtt/.srt renditions become subtitle entries; the .m3u8
	// rendition stays in the proxied master for players to select.
	if len(res.Subtitles) != 1 {
		t.Fatalf("subtitles = %d, want 1 (direct .vtt only): %+v", len(res.Subtitles), res.Subtitles)
	}
	sub := res.Subtitles[0]
	if sub.Language != "tr" || sub.Format != "vtt" {
		t.Errorf("subtitle = lang %q format %q, want tr/vtt", sub.Language, sub.Format)
	}
	if !strings.Contains(sub.URL, "/hls/subs/tr.vtt") {
		t.Errorf("subtitle URL = %q, want absolute /hls/subs/tr.vtt", sub.URL)
	}
}

func TestVixsrcResolveTV(t *testing.T) {
	srv := newVixsrcFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tv/1399/1/3" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"src":"/embed/tv-abc"}`)
	})
	_ = srv

	p := &VixsrcProvider{}
	res, err := p.ResolveStream(context.Background(), "tv:1399:1:3")
	if err != nil {
		t.Fatalf("ResolveStream failed: %v", err)
	}
	if !strings.Contains(res.Primary.URL, "/hls/tv.m3u8") {
		t.Errorf("URL = %q, want /hls/tv.m3u8", res.Primary.URL)
	}
	wantReferer := srv.URL + "/tv/1399/1/3"
	if res.Primary.Headers["Referer"] != wantReferer {
		t.Errorf("Referer = %q, want %q", res.Primary.Headers["Referer"], wantReferer)
	}
}

func TestVixsrcMissingParamsFails(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/movie/1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"src":"/embed/x"}`)
	})
	mux.HandleFunc("/embed/x", func(w http.ResponseWriter, r *http.Request) {
		// Page without token/expires/playlist (e.g. a Cloudflare challenge shell).
		fmt.Fprint(w, `<html><body>Just a moment...</body></html>`)
	})
	srv := httptest.NewServer(mux)
	VixsrcBaseURLOverride = srv.URL
	t.Cleanup(func() {
		VixsrcBaseURLOverride = ""
		srv.Close()
	})

	p := &VixsrcProvider{}
	_, err := p.ResolveStream(context.Background(), "movie:1")
	if err == nil {
		t.Fatalf("expected error for embed page without playlist params")
	}
	if !strings.Contains(err.Error(), "playlist params not found") {
		t.Errorf("error = %v, want 'playlist params not found'", err)
	}
}

func TestVixsrcExpiredTokenFails(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/movie/2", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"src":"/embed/x"}`)
	})
	mux.HandleFunc("/embed/x", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, vixsrcFixtureEmbed(time.Now().Unix()-600, "/hls/master.m3u8"))
	})
	srv := httptest.NewServer(mux)
	VixsrcBaseURLOverride = srv.URL
	t.Cleanup(func() {
		VixsrcBaseURLOverride = ""
		srv.Close()
	})

	p := &VixsrcProvider{}
	_, err := p.ResolveStream(context.Background(), "movie:2")
	if err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected expired-token error, got %v", err)
	}
}

func TestParseVixsrcStreamID(t *testing.T) {
	cases := []struct {
		in                   string
		kind, id, season, ep string
		wantErr              bool
	}{
		{in: "movie:693134", kind: "movie", id: "693134"},
		{in: "tv:1399:1:3", kind: "tv", id: "1399", season: "1", ep: "3"},
		{in: "series:1399:2:5", kind: "tv", id: "1399", season: "2", ep: "5"},
		{in: "693134", kind: "movie", id: "693134"},
		{in: "movie:../../etc", wantErr: true},
		{in: "nonsense:1", wantErr: true},
	}
	for _, c := range cases {
		kind, id, season, ep, err := parseVixsrcStreamID(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("%q: expected error", c.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: unexpected error %v", c.in, err)
			continue
		}
		if kind != c.kind || id != c.id {
			t.Errorf("%q: got kind=%s id=%s, want %s/%s", c.in, kind, id, c.kind, c.id)
		}
		wantSeason, wantEp := c.season, c.ep
		if wantSeason == "" {
			wantSeason = "1"
		}
		if wantEp == "" {
			wantEp = "1"
		}
		if season != wantSeason || ep != wantEp {
			t.Errorf("%q: got s=%s e=%s, want s=%s e=%s", c.in, season, ep, wantSeason, wantEp)
		}
	}
}
