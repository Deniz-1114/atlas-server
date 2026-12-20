package providers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHDFilmCehennemiParseCardsAndSeries(t *testing.T) {
	p := &HDFilmCehennemiProvider{}
	html := `
	<article>
		<div class="image"><div class="thumbnail">
			<a href="https://www.hdfilmcehennemi.land/film/matrix-4-dirilis-2021-izle/">
				<img src="https://www.hdfilmcehennemi.land/wp-content/uploads/2023/11/matrix-4.webp" alt="Matrix: Diriliş" />
			</a>
		</div></div>
		<div class="details">
			<div class="title">
				<a href="https://www.hdfilmcehennemi.land/film/matrix-4-dirilis-2021-izle/">
					Matrix: Diriliş - The Matrix Resurrections
				</a>
			</div>
			<div class="meta">
				<span class="rating">IMDb 5.6</span>
				<span class="year">2021</span>
			</div>
		</div>
	</article>
	<article>
		<div class="details">
			<div class="title">
				<a href="https://www.hdfilmcehennemi.land/dizi/breaking-bad-izle-6/">Breaking Bad</a>
			</div>
			<div class="meta"><span class="year">2008</span></div>
		</div>
	</article>`

	items := p.parseCards(html)
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	if items[0].Year != "2021" {
		t.Fatalf("expected year 2021 (not 2023 from image path), got %q", items[0].Year)
	}
	if items[0].Title != "Matrix: Diriliş - The Matrix Resurrections" {
		t.Fatalf("unexpected title: %q", items[0].Title)
	}
	if items[0].Type != MediaTypeMovie {
		t.Fatalf("expected movie type, got %s", items[0].Type)
	}
	if items[1].Type != MediaTypeSeries {
		t.Fatalf("expected series type, got %s", items[1].Type)
	}
}

func TestHDFilmCehennemiMockResolveAndDetails(t *testing.T) {
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dizi/test-show/":
			w.Write([]byte(`<h1>Test Show</h1>
				<a href="` + srvURL + `/bolum/test-show-1-sezon-2-bolum-izle/">1x02</a>`))
		case "/film/test-movie/":
			w.Write([]byte(`<h1>Test Movie</h1>
				<script>window.videoAjax = { ajaxurl: '` + srvURL + `/wp-admin/admin-ajax.php', nonce: 'abc123' };</script>
				<a href="javascript:;" data-post-id="99" data-player-name="SetPlay" data-part-key="">SetPlay</a>`))
		case "/wp-admin/admin-ajax.php":
			if err := r.ParseForm(); err != nil {
				t.Fatalf("parse form: %v", err)
			}
			if r.FormValue("action") != "get_video_url" || r.FormValue("nonce") != "abc123" || r.FormValue("post_id") != "99" {
				http.Error(w, "bad params", http.StatusBadRequest)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"url": srvURL + "/setplay/embed"},
			})
		case "/setplay/embed":
			target := srvURL + "/fastplay/player"
			key := "secretkey"
			enc := make([]byte, len(target))
			for i := 0; i < len(target); i++ {
				enc[i] = target[i] ^ key[i%len(key)]
			}
			n := base64.StdEncoding.EncodeToString(enc)
			o := base64.StdEncoding.EncodeToString([]byte(key))
			w.Write([]byte(`<script>SPG.cerceve("b2","` + n + `","` + o + `");</script>`))
		case "/fastplay/player":
			w.Write([]byte(`<script>const cfg = { src: "/manifests/test/master.m3u8", "sp": "spval", "spT": 1700000000 };</script>`))
		case "/manifests/test/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=2000000,RESOLUTION=1920x1080\n1080p.m3u8\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	p := &HDFilmCehennemiProvider{}

	det, err := p.GetDetails(context.Background(), srvURL+"/dizi/test-show/")
	if err != nil {
		t.Fatalf("GetDetails error: %v", err)
	}
	if det.Type != MediaTypeSeries || len(det.Seasons) != 1 || len(det.Seasons[0].Episodes) != 1 {
		t.Fatalf("unexpected series details: %+v", det)
	}
	ep := det.Seasons[0].Episodes[0]
	if ep.Season != 1 || ep.Number != 2 {
		t.Fatalf("expected S01E02, got S%02dE%02d", ep.Season, ep.Number)
	}

	res, err := p.ResolveStream(context.Background(), srvURL+"/film/test-movie/")
	if err != nil {
		t.Fatalf("ResolveStream error: %v", err)
	}
	if !strings.HasSuffix(res.Primary.URL, "/manifests/test/master.m3u8") {
		t.Fatalf("unexpected stream URL: %s", res.Primary.URL)
	}
	if res.Primary.Headers["X-Sp"] == "" {
		t.Fatalf("expected X-Sp header from FastPlay")
	}
}

func TestHDFilmCehennemiEpisodePathWithSeasonDirectory(t *testing.T) {
	const episodeURL = "https://www.hdfilmcehennemi.is/dizi/beast-games/sezon-1/bolum-1-hd44/"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<h1>Beast Games</h1><a href="` + episodeURL + `">1. Bölüm</a><a href="/dizi/beast-games/sezon-1/bolum-2-hd44/">2. Bölüm</a>`))
	}))
	defer srv.Close()

	p := &HDFilmCehennemiProvider{}
	episodes, err := p.GetEpisodes(context.Background(), srv.URL+"/dizi/beast-games/", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(episodes) != 2 || episodes[0].Season != 1 || episodes[0].Number != 1 || episodes[0].StreamID != episodeURL {
		t.Fatalf("unexpected episodes: %+v", episodes)
	}
	if episodes[1].StreamID != srv.URL+"/dizi/beast-games/sezon-1/bolum-2-hd44/" || episodes[1].Number != 2 {
		t.Fatalf("unexpected relative episode: %+v", episodes[1])
	}
}
