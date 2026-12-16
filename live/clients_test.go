package live

import (
	"context"
	"testing"
	"time"
)

func TestDescribeClientRecognisesPlayers(t *testing.T) {
	cases := []struct {
		agent    string
		name     string
		platform string
	}{
		{"VLC/3.0.20 LibVLC/3.0.20", "VLC", ""},
		{"TiviMate/4.7.0 (Linux;Android 13) ExoPlayerLib/2.18.1", "TiviMate", "Android"},
		{"Kodi/20.2 (Windows NT 10.0; Win64; x64) App_Bitness/64", "Kodi", "Windows"},
		{"Infuse/7.6 (iPhone; iOS 17.1)", "Infuse", "iOS"},
		{"Lavf/60.16.100", "FFmpeg/ffplay", ""},
		{"okhttp/4.9.3", "Android uygulaması", ""},
		{"", "Bilinmeyen istemci", ""},
	}
	for _, c := range cases {
		name, platform := DescribeClient(c.agent)
		if name != c.name || platform != c.platform {
			t.Errorf("%q -> (%q,%q), want (%q,%q)", c.agent, name, platform, c.name, c.platform)
		}
	}
}

func TestNoteClientRequestTracksPlaybackAndChannel(t *testing.T) {
	ResetClients()
	sess := NoteClientRequest("192.168.1.20", "TiviMate/4.7.0 (Linux;Android 13)", "/live/stream", "tv:TRT1.tr", "TRT 1")
	if sess.ID == "" || sess.Client != "TiviMate" {
		t.Fatalf("unexpected session: %+v", sess)
	}
	if sess.ChannelID != "tv:TRT1.tr" || sess.ChannelName != "TRT 1" {
		t.Fatalf("channel not recorded: %+v", sess)
	}

	// A second request from the same address+agent must update, not duplicate.
	NoteClientRequest("192.168.1.20", "TiviMate/4.7.0 (Linux;Android 13)", "/live/stream", "tv:TRT1.tr", "TRT 1")
	// A different player on the same address is its own client.
	NoteClientRequest("192.168.1.20", "VLC/3.0.20 LibVLC/3.0.20", "/live/stream", "tv:TRT1.tr", "TRT 1")

	snap := GetClientsSnapshot()
	if snap.TotalCount != 2 || snap.ActiveCount != 2 {
		t.Fatalf("expected 2 active clients, got %+v", snap)
	}
	for _, c := range snap.Clients {
		if c.RequestCount < 1 {
			t.Fatalf("request count not tracked: %+v", c)
		}
	}
	// Active first, and the most recent first within that.
	if snap.Clients[0].Client != "VLC" {
		t.Fatalf("expected most recently seen first, got %q", snap.Clients[0].Client)
	}
}

func TestGetClientsSnapshotDropsQuietClients(t *testing.T) {
	ResetClients()
	NoteClientRequest("10.0.0.5", "VLC/3.0.20", "/live/stream", "", "")
	clientsMu.Lock()
	for _, entry := range clientSessions {
		entry.lastSeen = time.Now().Add(-clientKeepAfter - time.Minute)
	}
	clientsMu.Unlock()

	snap := GetClientsSnapshot()
	if snap.TotalCount != 0 {
		t.Fatalf("a client quiet for longer than the keep window must be dropped: %+v", snap)
	}
}

func TestChannelSourceChoicesPinsFirstAndDedupes(t *testing.T) {
	ch := Channel{
		StreamURL:       "https://example.com/main.m3u8",
		Backups:         []string{"https://example.com/backup.m3u8", "https://example.com/main.m3u8"},
		NamedSources:    []NamedSource{{Name: "iptv-org BG", URL: "https://example.com/named.m3u8"}},
		PreferredSource: "https://example.com/backup.m3u8",
	}
	got := ChannelSourceChoices(ch)
	if len(got) != 3 {
		t.Fatalf("expected 3 de-duplicated choices, got %d: %+v", len(got), got)
	}
	if got[0].URL != "https://example.com/backup.m3u8" || !got[0].Pinned {
		t.Fatalf("the pinned source must come first and be flagged: %+v", got[0])
	}
	if got[1].URL != "https://example.com/main.m3u8" {
		t.Fatalf("primary source missing: %+v", got)
	}
	if got[2].Label != "iptv-org BG" {
		t.Fatalf("named source keeps its label: %+v", got[2])
	}
}

func TestChannelPrefKeepsOnlyValidPinnedSource(t *testing.T) {
	// The pin picks a stream, so anything that is not a fetchable URL is dropped.
	if p := sanitizeChannelPref(ChannelPref{PreferredSource: "not a url"}); p.PreferredSource != "" {
		t.Fatalf("junk pin kept: %q", p.PreferredSource)
	}
	if p := sanitizeChannelPref(ChannelPref{PreferredSource: " https://example.com/a.m3u8 "}); p.PreferredSource != "https://example.com/a.m3u8" {
		t.Fatalf("valid pin mangled: %q", p.PreferredSource)
	}
	// A pref that is only a pin is not empty, and clearing it makes it empty again.
	pinOnly := ChannelPref{PreferredSource: "https://example.com/a.m3u8"}
	if pinOnly.isEmpty() {
		t.Fatal("a pin-only pref must be stored")
	}
	if !(ChannelPref{}).isEmpty() {
		t.Fatal("an empty pref must stay empty")
	}
}

// The pinned source is stored as a channel pref, and FindChannel is what the
// stream path resolves through — so the pin has to survive that lookup or it is
// silently ignored (which is exactly what used to happen).
func TestFindChannelAppliesPinnedSource(t *testing.T) {
	resetChannelPrefsForTest()
	defer resetChannelPrefsForTest()

	const id = "tv:PinTest.bg"
	const pinned = "https://example.com/pinned.m3u8"
	// Seed the catalog cache directly: FindChannel reads it without fetching.
	globalCatalog.mu.Lock()
	globalCatalog.channels = []Channel{{ID: id, Name: "Pin Test", StreamURL: "https://example.com/main.m3u8"}}
	globalCatalog.fetched = time.Now()
	globalCatalog.mu.Unlock()
	defer InvalidateCatalogCache()

	if _, err := UpdateChannelPref(id, ChannelPref{PreferredSource: pinned}); err != nil {
		t.Fatalf("setting the pin failed: %v", err)
	}
	ch := FindChannel(context.Background(), id)
	if ch == nil {
		t.Fatal("channel not found")
	}
	if ch.PreferredSource != pinned {
		t.Fatalf("FindChannel dropped the pin: got %q, want %q", ch.PreferredSource, pinned)
	}
	// Pinning must not hide the channel from resolving.
	if ch.Hidden {
		t.Fatal("a pin-only pref must not mark the channel hidden")
	}
}
