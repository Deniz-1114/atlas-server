package live

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChannelPrefsHideRenameFavoriteAndPersist(t *testing.T) {
	dir := t.TempDir()
	SetDataDir(dir)
	defer resetChannelPrefsForTest()

	base := []Channel{
		{ID: "tv:A.tr", Name: "Channel A", Group: "Ulusal", CleanGroup: "Ulusal"},
		{ID: "tv:B.tr", Name: "Channel B [Geo-blocked]", Group: "Ulusal", CleanGroup: "Ulusal"},
		{ID: "tv:C.tr", Name: "Channel C", Group: "Spor", CleanGroup: "Spor"},
	}

	if _, err := UpdateChannelPref("tv:C.tr", ChannelPref{Favorite: true, CustomName: "My Sport HD", CustomGroup: "VIP"}); err != nil {
		t.Fatalf("UpdateChannelPref C failed: %v", err)
	}
	if _, err := UpdateChannelPref("tv:A.tr", ChannelPref{Hidden: true}); err != nil {
		t.Fatalf("UpdateChannelPref A failed: %v", err)
	}

	// Visible list hides A and puts favorite C first with custom name & group
	vis := ApplyChannelPrefs(base, false)
	if len(vis) != 2 {
		t.Fatalf("expected 2 visible channels, got %d", len(vis))
	}
	if vis[0].ID != "tv:C.tr" || vis[0].Name != "My Sport HD" || vis[0].CleanGroup != "VIP" || !vis[0].Favorite || vis[0].OriginalName != "Channel C" {
		t.Fatalf("unexpected favorite channel override: %+v", vis[0])
	}
	if vis[1].ID != "tv:B.tr" {
		t.Fatalf("expected second channel B, got %+v", vis[1])
	}

	// Include hidden returns all 3 with Hidden=true on A
	all := ApplyChannelPrefs(base, true)
	if len(all) != 3 {
		t.Fatalf("expected 3 total channels, got %d", len(all))
	}

	// Bulk hide geo hides Channel B [Geo-blocked]
	affected, err := ApplyBulkChannelPrefAction(base, "hide_geo")
	if err != nil || affected != 1 {
		t.Fatalf("expected hide_geo to affect 1 channel, got %d (err=%v)", affected, err)
	}

	// Reload from disk verifies persistence
	resetChannelPrefsForTest()
	loadChannelPrefsFromDisk(dir)
	summary := GetChannelPrefsSummary()
	if summary.HiddenCount != 2 || summary.FavoriteCount != 1 || summary.RenamedCount != 1 {
		t.Fatalf("unexpected persisted prefs summary: %+v", summary)
	}

	// Unhide all keeps favorite/rename intact
	unhidden, err := ApplyBulkChannelPrefAction(base, "unhide_all")
	if err != nil || unhidden != 2 {
		t.Fatalf("expected unhide_all=2, got %d (err=%v)", unhidden, err)
	}
	if s := GetChannelPrefsSummary(); s.HiddenCount != 0 || s.FavoriteCount != 1 {
		t.Fatalf("expected 0 hidden & 1 favorite after unhide_all, got %+v", s)
	}
}

func TestRegionalEPGNormalizationAndEffectiveRegions(t *testing.T) {
	if got := normEPGKey("БНТ 1 HD"); got != "bnt1" {
		t.Fatalf("expected Cyrillic БНТ 1 HD -> bnt1, got %q", got)
	}
	if got := normEPGKey("Xəzər TV.az"); got != "xezertv" {
		t.Fatalf("expected Azerbaijani Xəzər TV.az -> xezertv, got %q", got)
	}
	if got := normEPGKey("BNT1.bg"); got != "bnt1" {
		t.Fatalf("expected BNT1.bg -> bnt1, got %q", got)
	}

	cfg := ExtraSourcesConfig{
		EnabledBuiltins:   []string{"iptv_org_tr", bgTVScraperID},
		EnabledEPGRegions: []string{"cy"},
	}
	regions := EffectiveEPGRegions(cfg)
	joined := strings.Join(regions, ",")
	if joined != "tr,bg,cy" {
		t.Fatalf("expected effective EPG regions tr,bg,cy, got %q", joined)
	}

	// Verify offline XMLTV fetch maps Cyrillic BG channel when present in catalog
	dir := t.TempDir()
	SetDataDir(dir)
	defer func() {
		SetEPGSourcesForTest(nil)
		_ = SetExtraSourcesConfig(DefaultExtraSourcesConfig())
	}()

	src, err := SaveCustomM3UFile("bg_test", "#EXTM3U\n#EXTINF:-1 tvg-id=\"BNT1.bg\" group-title=\"Bulgaria\",BNT 1\nhttps://example.com/bnt1.m3u8\n")
	if err != nil {
		t.Fatalf("SaveCustomM3UFile failed: %v", err)
	}
	if err := SetExtraSourcesConfig(ExtraSourcesConfig{
		IncludeNewChannels: true,
		EnabledBuiltins:    []string{},
		CustomSources:      []ExtraSource{src},
	}); err != nil {
		t.Fatalf("SetExtraSourcesConfig failed: %v", err)
	}

	now := time.Now().UTC()
	t1 := now.Add(-10 * time.Minute).Format("20060102150405 +0000")
	t2 := now.Add(50 * time.Minute).Format("20060102150405 +0000")
	xmlBody := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<tv>
  <channel id="bnt1_feed"><display-name>БНТ 1</display-name></channel>
  <programme start="%s" stop="%s" channel="bnt1_feed"><title>По света и у нас</title></programme>
</tv>`, t1, t2)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, xmlBody)
	}))
	defer ts.Close()

	SetEPGCacheDir(filepath.Join(dir, "epg"))
	SetEPGSourcesForTest([]string{ts.URL})
	st := RefreshEPG(context.Background())
	if st.ChannelsMatched < 1 {
		t.Fatalf("expected matched BG channel in EPG status, got %+v", st)
	}
	sched := GetChannelSchedule(context.Background(), "tv:BNT1.bg", 5)
	if len(sched) != 1 || sched[0].Title != "По света и у нас" {
		t.Fatalf("expected BNT1.bg schedule match, got %+v", sched)
	}
}

func TestAutoRefreshSchedulerNormalizationAndCancel(t *testing.T) {
	cases := map[int]int{-5: 0, 0: 0, 1: 6, 6: 6, 8: 12, 12: 12, 18: 24, 99: 24}
	for in, want := range cases {
		if got := NormalizeAutoRefreshHours(in); got != want {
			t.Fatalf("NormalizeAutoRefreshHours(%d) = %d, want %d", in, got, want)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	StartAutoRefreshLoop(ctx)
	time.Sleep(30 * time.Millisecond)
	cancel()
	time.Sleep(30 * time.Millisecond)
}

func TestBackupExportImportAndTraversalGuard(t *testing.T) {
	srcDir := t.TempDir()
	SetDataDir(srcDir)
	defer func() {
		resetChannelPrefsForTest()
		_ = SetExtraSourcesConfig(DefaultExtraSourcesConfig())
	}()

	savedSrc, err := SaveCustomM3UFile("LocalList", "#EXTM3U\n#EXTINF:-1,My Channel\nhttps://example.com/ch.m3u8\n")
	if err != nil {
		t.Fatalf("SaveCustomM3UFile failed: %v", err)
	}
	if err := SetExtraSourcesConfig(ExtraSourcesConfig{
		IncludeNewChannels: false,
		EnabledBuiltins:    []string{"freetv_tr", bgTVScraperID},
		CustomSources:      []ExtraSource{savedSrc},
		EnabledEPGRegions:  []string{"cy"},
		CustomEPGURLs:      []string{"https://example.com/custom.xml.gz"},
		AutoRefreshHours:   6,
		AutoHealthCheck:    true,
	}); err != nil {
		t.Fatalf("SetExtraSourcesConfig failed: %v", err)
	}
	_, _ = UpdateChannelPref("tv:TRT1.tr", ChannelPref{Favorite: true, CustomName: "TRT 1 Main"})
	_ = os.WriteFile(filepath.Join(srcDir, "library.json"), []byte(`{"items":[]}`), 0644)

	bundle, err := ExportBackupBundle(srcDir)
	if err != nil {
		t.Fatalf("ExportBackupBundle failed: %v", err)
	}
	if bundle.Version != BackupBundleVersion || bundle.App != BackupBundleApp {
		t.Fatalf("unexpected bundle metadata: %+v", bundle)
	}
	if len(bundle.M3UFiles) != 1 {
		t.Fatalf("expected 1 backed-up M3U file, got %d", len(bundle.M3UFiles))
	}

	// Reject path traversal filenames on import
	badBundle := bundle
	badBundle.M3UFiles = map[string]string{"../evil.m3u": "#EXTM3U\n#EXTINF:-1,Bad\nhttps://example.com/x.m3u8\n"}
	if _, err := ImportBackupBundle(t.TempDir(), badBundle); err == nil {
		t.Fatalf("expected error for path traversal M3U filename")
	}

	// Valid round-trip into a brand new directory
	rawJSON, _ := json.Marshal(bundle)
	var decoded ServerBackupBundle
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal bundle failed: %v", err)
	}
	dstDir := t.TempDir()
	summary, err := ImportBackupBundle(dstDir, decoded)
	if err != nil {
		t.Fatalf("ImportBackupBundle failed: %v", err)
	}
	if summary.BuiltinsEnabled != 2 || summary.M3UFilesRestored != 1 || summary.ChannelPrefsCount != 1 || !summary.LibraryRestored || summary.AutoRefreshHours != 6 {
		t.Fatalf("unexpected restore summary: %+v", summary)
	}
	restoredCfg := GetExtraSourcesConfig()
	if restoredCfg.IncludeNewChannels || len(restoredCfg.CustomEPGURLs) != 1 || !restoredCfg.AutoHealthCheck {
		t.Fatalf("unexpected restored config: %+v", restoredCfg)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "m3u", savedSrc.FileName)); err != nil {
		t.Fatalf("expected restored m3u file on disk: %v", err)
	}
}
