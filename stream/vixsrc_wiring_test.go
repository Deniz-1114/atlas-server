package stream

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"anthology-dav/config"
	"anthology-dav/providers"
	"anthology-dav/vfs"
)

// TestVixsrcDirectResolve proves the TMDB-Player-style wiring: a movie request
// with only a TMDB ID must hit VixSrc's /api → embed → signed-master chain
// through resolveFromProvider's direct-ID branch, with no title search.
func TestVixsrcDirectResolve(t *testing.T) {
	expires := time.Now().Unix() + 3600
	mux := http.NewServeMux()
	mux.HandleFunc("/api/movie/693134", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"src":"/embed/abc"}`)
	})
	mux.HandleFunc("/embed/abc", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<html><script>
window.playerConfig = {
    canPlayFHD: true,
    masterPlaylist: { url: "\/hls\/master.m3u8", token: "tok123", expires: "%d" }
};
</script></html>`, expires)
	})
	mux.HandleFunc("/hls/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=5000000,RESOLUTION=1920x1080\n1080/index.m3u8\n")
	})
	srv := httptest.NewServer(mux)
	providers.VixsrcBaseURLOverride = srv.URL
	t.Cleanup(func() {
		providers.VixsrcBaseURLOverride = ""
		srv.Close()
	})

	prov, ok := providers.GetByID("vixsrc")
	if !ok {
		t.Fatalf("vixsrc provider not registered")
	}

	mr := NewMultiResolver(NewProxyHandler(config.Get(), vfs.NewMemoryCache()))
	res, err := mr.resolveFromProvider(context.Background(), prov, "movie", 693134, "Dune: Part Two", "", "2024", nil, 1, 1)
	if err != nil {
		t.Fatalf("resolveFromProvider failed: %v", err)
	}
	if res == nil || res.Primary.URL == "" {
		t.Fatalf("empty stream result")
	}
	for _, want := range []string{"/hls/master.m3u8", "token=tok123", "h=1"} {
		if !strings.Contains(res.Primary.URL, want) {
			t.Errorf("stream URL %q missing %q", res.Primary.URL, want)
		}
	}
	if res.Primary.Quality != "1080p" {
		t.Errorf("quality = %q, want 1080p", res.Primary.Quality)
	}
}

// TestVixsrcInCandidateProviders ensures the provider participates in
// auto-resolution for both movies and series.
func TestVixsrcInCandidateProviders(t *testing.T) {
	for _, mediaType := range []string{"movie", "series"} {
		found := false
		for _, id := range CandidateProvidersForType(mediaType) {
			if id == "vixsrc" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("vixsrc missing from CandidateProvidersForType(%q)", mediaType)
		}
	}
}
