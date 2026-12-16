package live

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseEmbeddedCanliM3U(t *testing.T) {
	channels := ParseM3U(embeddedCanliM3U)
	if len(channels) < 300 {
		t.Fatalf("expected >= 300 channels from embedded canli_fallback.m3u, got %d", len(channels))
	}

	var foundTRT1, foundKool, foundSport bool
	for _, ch := range channels {
		if ch.ID == "tv:TRT1.tr" {
			foundTRT1 = true
			if len(ch.Backups) == 0 {
				t.Fatalf("expected TRT 1 to have tvg-backup")
			}
		}
		if ch.HasKool {
			foundKool = true
		}
		if ch.IsSport {
			foundSport = true
		}
	}
	if !foundTRT1 {
		t.Fatalf("expected tv:TRT1.tr in parsed catalog")
	}
	if !foundKool {
		t.Fatalf("expected at least one Kool.ws channel")
	}
	if !foundSport {
		t.Fatalf("expected at least one Sport channel")
	}
}

func TestKoolCatalogLookup(t *testing.T) {
	if !HasKoolKey("trt1") {
		t.Fatalf("expected kool_catalog.json to contain 'trt1'")
	}
	if k := GetKoolKeyByURLOrID("https://kool.ws/live/play/3195910351"); k != "atvavrupa" {
		t.Fatalf("expected 'atvavrupa', got %q", k)
	}
}

func TestSportMappingLookup(t *testing.T) {
	m := FindSportChannelMapping("tv:beinsports1.tr")
	if m == nil || m.Taraftarium != "bein-sports-1" || m.MahsunSports != "androstreamlivebs1" {
		t.Fatalf("unexpected sport mapping for beinsports1: %+v", m)
	}
	if key := ExtractCanonicalKey("Tabii Spor 3"); key != "tabiispor3" {
		t.Fatalf("expected 'tabiispor3', got %q", key)
	}
}

func TestResolveSingleKoolVariantAndProbe(t *testing.T) {
	mux := http.NewServeMux()
	var srvURL string
	mux.HandleFunc("/live/resolve", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"url": srvURL + "/live/stream.m3u8",
			"headers": map[string]string{
				"Referer": srvURL + "/",
			},
		})
	})
	mux.HandleFunc("/live/stream.m3u8", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Referer"), "127.0.0.1") {
			http.Error(w, "missing referer", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:4.0,\nseg0.ts\n"))
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()
	srvURL = ts.URL

	resolved := resolveSingleKoolVariant(context.Background(), srvURL, koolVariant{
		KoolID:  "3195910351",
		Pool:    "kool6",
		Quality: 720,
	})
	if resolved == nil || resolved.URL != srvURL+"/live/stream.m3u8" {
		t.Fatalf("expected resolved kool stream, got %+v", resolved)
	}

	mgr := NewManager()
	src := formatKoolStream(resolved, "ATV Avrupa")
	if !mgr.probeLiveStream(context.Background(), &src) {
		t.Fatalf("expected live probe to succeed for mocked HLS manifest")
	}
}
