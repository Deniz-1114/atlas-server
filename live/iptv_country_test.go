package live

import (
	"strings"
	"testing"
)

func TestIptvCountryIDsAndURLs(t *testing.T) {
	// The id rule has to be exactly this, or a country enabled in the app would
	// resolve to nothing in the engine.
	if got := IptvCountryPresetID("BG"); got != "iptv_bg" {
		t.Fatalf("preset id: %s", got)
	}
	if got := IptvCountryPresetID(" cy "); got != "iptv_cy" {
		t.Fatalf("preset id should trim and lower: %s", got)
	}

	src := IptvCountrySource("iptv_bg")
	if src.ID != "iptv_bg" || src.Kind != "builtin" || !src.Enabled {
		t.Fatalf("unexpected source: %+v", src)
	}
	if src.Name != "iptv-org Bulgaristan" {
		t.Fatalf("unexpected name: %s", src.Name)
	}
	if src.URL != "https://raw.githubusercontent.com/iptv-org/iptv/master/streams/bg.m3u" {
		t.Fatalf("unexpected url: %s", src.URL)
	}
}

func TestIptvCountryRejectsUnknownIDs(t *testing.T) {
	// An id that is not a known country must not turn into a request: the
	// repository holds provider-split playlists (uk_pluto.m3u) and non-playlist
	// files, and guessing is how a source ends up pointing at the wrong thing.
	for _, id := range []string{"iptv_zz", "iptv_uk2", "iptv_", "iptv_b", "iptv_bgg", "iptv_bg.m3u", "bgtv_gledai", "", "iptv_BG_x"} {
		if IsIptvCountryPreset(id) {
			t.Fatalf("%q must not be a country preset", id)
		}
		if src := IptvCountrySource(id); src.ID != "" || src.URL != "" {
			t.Fatalf("%q produced a source: %+v", id, src)
		}
	}
	for _, id := range []string{"iptv_bg", "iptv_tr", "iptv_uk", "iptv_us", "IPtv_TR"} {
		if !IsIptvCountryPreset(id) {
			t.Fatalf("%q should be a country preset", id)
		}
	}
	// The removed BG playlists are gone, but the country ids cover them again.
	if !IsIptvCountryPreset("iptv_bg") || !IsIptvCountryPreset("iptv_cy") {
		t.Fatal("bg and cy should be selectable as iptv-org countries")
	}
}

func TestIptvCountryListIsWellFormed(t *testing.T) {
	for code := range iptvCountryCodes {
		if len(code) != 2 || code != strings.ToLower(code) {
			t.Fatalf("bad country code %q", code)
		}
	}
	// A handful that must always be there: the ones the app ships visibly.
	for _, code := range []string{"tr", "az", "bg", "cy", "de", "fr", "us", "ru", "gr", "ro", "rs", "ua"} {
		if !iptvCountryCodes[code] {
			t.Fatalf("missing country %q", code)
		}
	}
	if len(iptvCountryCodes) < 190 {
		t.Fatalf("expected the full iptv-org country set, got %d", len(iptvCountryCodes))
	}
}

func TestIptvCountryPresetsSurviveSanitize(t *testing.T) {
	cfg := sanitizeExtraConfig(ExtraSourcesConfig{
		EnabledBuiltins: []string{"iptv_tr", "iptv_bg", "iptv_zz", "bgtv_seirsanduk", "iptv_bg"},
	})
	joined := strings.Join(cfg.EnabledBuiltins, ",")
	if joined != "iptv_tr,iptv_bg,bgtv_seirsanduk" {
		t.Fatalf("unexpected enabled builtins: %q", joined)
	}
	// Countries are opt-in: none of them may come back from the defaults.
	for _, id := range DefaultExtraSourcesConfig().EnabledBuiltins {
		if IsIptvCountryPreset(id) {
			t.Fatalf("country preset %q enabled by default", id)
		}
	}
}

// The country playlists ship no tvg-lang and no group, so without the country
// the merge would file a German channel as Turkish in a generic bucket.
func TestIptvCountryPlaylistMergeUsesItsCountry(t *testing.T) {
	playlist := "#EXTM3U\n" +
		"#EXTINF:-1 tvg-id=\"123tv.de@SD\",1-2-3 TV\n" +
		"https://example.com/de1.m3u8\n"

	merged, _, added, _ := MergeExtraM3U(nil, "iptv-org Almanya", playlist, true, true, "de")
	if added != 1 || len(merged) != 1 {
		t.Fatalf("expected one channel, got added=%d len=%d", added, len(merged))
	}
	if merged[0].Lang != "de" {
		t.Fatalf("lang: %s", merged[0].Lang)
	}
	if merged[0].Group != "Uluslararası · Almanya" {
		t.Fatalf("group: %s", merged[0].Group)
	}

	// Without a country the old behaviour is untouched.
	plain, _, _, _ := MergeExtraM3U(nil, "Some M3U", playlist, true, true)
	if plain[0].Lang != "tr" || plain[0].Group != "Ekstra · Some M3U" {
		t.Fatalf("non-country merge changed: lang=%s group=%s", plain[0].Lang, plain[0].Group)
	}

	// A group the playlist actually states is kept: only generic/empty buckets
	// are relabelled.
	withGroup := "#EXTM3U\n#EXTINF:-1 tvg-id=\"x.de@SD\" group-title=\"Drama\",X\nhttps://example.com/x.m3u8\n"
	kept, _, _, _ := MergeExtraM3U(nil, "iptv-org Almanya", withGroup, true, true, "de")
	if kept[0].Group != "Drama" {
		t.Fatalf("stated group was overwritten: %s", kept[0].Group)
	}
}
