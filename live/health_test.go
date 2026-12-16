package live

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"anthology-dav/providers"
)

func TestProbeStreamURLClassifiesResponses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-VERSION:3\n"))
			}
		case "/no-head.m3u8":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nchunk.m3u8\n"))
		case "/html-error.m3u8":
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Stream offline</body></html>"))
			}
		case "/geo403.m3u8":
			w.WriteHeader(http.StatusForbidden)
		case "/geo451.m3u8":
			w.WriteHeader(http.StatusUnavailableForLegalReasons)
		case "/missing.m3u8":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	client := srv.Client()

	if e := ProbeStreamURL(ctx, client, srv.URL+"/ok.m3u8"); e.Status != HealthStatusOK {
		t.Fatalf("expected ok for /ok.m3u8, got %+v", e)
	}
	if e := ProbeStreamURL(ctx, client, srv.URL+"/no-head.m3u8"); e.Status != HealthStatusOK {
		t.Fatalf("expected ok via ranged GET fallback, got %+v", e)
	}
	if e := ProbeStreamURL(ctx, client, srv.URL+"/html-error.m3u8"); e.Status != HealthStatusDead {
		t.Fatalf("expected dead for HTML page, got %+v", e)
	}
	if e := ProbeStreamURL(ctx, client, srv.URL+"/geo403.m3u8"); e.Status != HealthStatusGeo {
		t.Fatalf("expected geo for 403, got %+v", e)
	}
	if e := ProbeStreamURL(ctx, client, srv.URL+"/geo451.m3u8"); e.Status != HealthStatusGeo {
		t.Fatalf("expected geo for 451, got %+v", e)
	}
	if e := ProbeStreamURL(ctx, client, srv.URL+"/missing.m3u8"); e.Status != HealthStatusDead {
		t.Fatalf("expected dead for 404, got %+v", e)
	}
	if e := ProbeStreamURL(ctx, client, "https://www.youtube.com/watch?v=dQw4w9WgXcQ"); e.Status != HealthStatusUnknown {
		t.Fatalf("expected unknown for YouTube URL, got %+v", e)
	}
}

func TestSortStreamSourcesByHealthPrioritizesWorkingHTTPS(t *testing.T) {
	resetStreamHealthForTest()
	defer resetStreamHealthForTest()

	now := time.Now().Unix()
	healthMu.Lock()
	healthEntries["https://dead.example/live.m3u8"] = StreamHealthEntry{URL: "https://dead.example/live.m3u8", Status: HealthStatusDead, CheckedAt: now}
	healthEntries["https://geo.example/live.m3u8"] = StreamHealthEntry{URL: "https://geo.example/live.m3u8", Status: HealthStatusGeo, CheckedAt: now}
	healthEntries["http://fast-http.example/live.m3u8"] = StreamHealthEntry{URL: "http://fast-http.example/live.m3u8", Status: HealthStatusOK, LatencyMs: 30, CheckedAt: now}
	healthEntries["https://slow-https.example/live.m3u8"] = StreamHealthEntry{URL: "https://slow-https.example/live.m3u8", Status: HealthStatusOK, LatencyMs: 220, CheckedAt: now}
	healthEntries["https://fast-https.example/live.m3u8"] = StreamHealthEntry{URL: "https://fast-https.example/live.m3u8", Status: HealthStatusOK, LatencyMs: 65, CheckedAt: now}
	healthMu.Unlock()

	sources := []providers.StreamSource{
		{Name: "dead", URL: "https://dead.example/live.m3u8"},
		{Name: "unk1", URL: "https://unknown1.example/live.m3u8"},
		{Name: "geo", URL: "https://geo.example/live.m3u8"},
		{Name: "http", URL: "http://fast-http.example/live.m3u8"},
		{Name: "slow-https", URL: "https://slow-https.example/live.m3u8"},
		{Name: "unk2", URL: "https://unknown2.example/live.m3u8"},
		{Name: "fast-https", URL: "https://fast-https.example/live.m3u8"},
	}

	SortStreamSourcesByHealth(sources)

	want := []string{"fast-https", "slow-https", "http", "unk1", "unk2", "geo", "dead"}
	for i, w := range want {
		if sources[i].Name != w {
			t.Fatalf("index %d: want %s, got %s (full order: %+v)", i, w, sources[i].Name, sources)
		}
	}
}

func TestStreamHealthSyncAndDiskPersistence(t *testing.T) {
	resetStreamHealthForTest()
	defer resetStreamHealthForTest()

	tmpDir := t.TempDir()
	loadStreamHealthFromDisk(tmpDir)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			w.WriteHeader(http.StatusOK)
		case "/geo.m3u8":
			w.WriteHeader(http.StatusUnavailableForLegalReasons)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	channels := []Channel{
		{
			ID:        "tv:TestOne.bg",
			Name:      "Test One",
			StreamURL: srv.URL + "/bad.m3u8",
			Backups:   []string{srv.URL + "/good.m3u8"},
		},
		{
			ID:        "tv:TestGeo.bg",
			Name:      "Test Geo",
			StreamURL: srv.URL + "/geo.m3u8",
		},
	}

	summary := runStreamHealthCheckSync(context.Background(), channels, true, srv.Client())
	if summary.OKCount != 1 || summary.GeoCount != 1 || summary.DeadCount != 1 {
		t.Fatalf("unexpected summary counts: %+v", summary)
	}

	badges := BuildChannelHealthMap(channels)
	if badges["tv:TestOne.bg"].Status != HealthStatusOK {
		t.Fatalf("expected tv:TestOne.bg ok (working backup), got %+v", badges["tv:TestOne.bg"])
	}
	if badges["tv:TestGeo.bg"].Status != HealthStatusGeo {
		t.Fatalf("expected tv:TestGeo.bg geo, got %+v", badges["tv:TestGeo.bg"])
	}

	if _, err := os.Stat(filepath.Join(tmpDir, streamHealthFileName)); err != nil {
		t.Fatalf("expected persisted stream_health.json: %v", err)
	}

	// Reload from disk into clean memory.
	resetStreamHealthForTest()
	loadStreamHealthFromDisk(tmpDir)
	reloaded := GetStreamHealthSnapshot()
	if len(reloaded.Entries) != 3 || reloaded.Summary.OKCount != 1 {
		t.Fatalf("unexpected reloaded snapshot: %+v", reloaded)
	}
}

func TestSaveAndRemoveCustomM3UFile(t *testing.T) {
	tmpDir := t.TempDir()
	SetDataDir(tmpDir)

	if _, err := SaveCustomM3UFile("Bad", "not a playlist"); err == nil {
		t.Fatal("expected error for missing #EXTINF")
	}

	src, err := SaveCustomM3UFile("My BG FTA", "#EXTM3U\n#EXTINF:-1,City TV\nhttps://tv.city.bg/play/tshls/citytv/index.m3u8\n")
	if err != nil {
		t.Fatalf("SaveCustomM3UFile failed: %v", err)
	}
	if src.Kind != "file" || src.FileName == "" {
		t.Fatalf("unexpected source: %+v", src)
	}
	fullPath := filepath.Join(tmpDir, "m3u", src.FileName)
	if _, err := os.Stat(fullPath); err != nil {
		t.Fatalf("expected saved file at %s: %v", fullPath, err)
	}

	cfg := GetExtraSourcesConfig()
	cfg.CustomSources = append(cfg.CustomSources, src)
	if err := SetExtraSourcesConfig(cfg); err != nil {
		t.Fatalf("SetExtraSourcesConfig failed: %v", err)
	}

	updated, removed, err := RemoveCustomSourceByID(src.ID)
	if err != nil || !removed || len(updated.CustomSources) != 0 {
		t.Fatalf("RemoveCustomSourceByID failed: removed=%v err=%v cfg=%+v", removed, err, updated)
	}
	if _, err := os.Stat(fullPath); !os.IsNotExist(err) {
		t.Fatalf("expected file deleted after RemoveCustomSourceByID")
	}
}
