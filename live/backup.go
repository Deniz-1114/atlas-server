package live

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"anthology-dav/config"
)

const (
	BackupBundleVersion = 1
	BackupBundleApp     = "atlas-server"
	maxTotalM3UBackup   = 16 * 1024 * 1024
)

// ServerBackupBundle is a portable JSON snapshot of Atlas Server settings, playlists, channel prefs, and library.
type ServerBackupBundle struct {
	Version         int                    `json:"version"`
	App             string                 `json:"app"`
	ExportedAt      int64                  `json:"exported_at"`
	ExtraSources    ExtraSourcesConfig     `json:"extra_sources"`
	ChannelPrefs    map[string]ChannelPref `json:"channel_prefs,omitempty"`
	M3UFiles        map[string]string      `json:"m3u_files,omitempty"`
	LibraryJSON     json.RawMessage        `json:"library_json,omitempty"`
	WatchlistJSON   json.RawMessage        `json:"watchlist_json,omitempty"`
	RadioStations   json.RawMessage        `json:"radio_stations,omitempty"`
	AndroidSettings json.RawMessage        `json:"android_settings,omitempty"`
}

// BackupRestoreSummary reports counts of restored artifacts from ImportBackupBundle.
type BackupRestoreSummary struct {
	BuiltinsEnabled       int  `json:"builtins_enabled"`
	CustomSources         int  `json:"custom_sources"`
	M3UFilesRestored      int  `json:"m3u_files_restored"`
	ChannelPrefsCount     int  `json:"channel_prefs_count"`
	CustomEPGURLs         int  `json:"custom_epg_urls"`
	LibraryRestored       bool `json:"library_restored"`
	WatchlistRestored     bool `json:"watchlist_restored"`
	RadioStationsRestored bool `json:"radio_stations_restored"`
	HasAndroidSettings    bool `json:"has_android_settings"`
	AutoRefreshHours      int  `json:"auto_refresh_hours"`
}

// ExportBackupBundle gathers persistent server state from dataDir into a portable ServerBackupBundle.
func ExportBackupBundle(dataDir string) (ServerBackupBundle, error) {
	dir := strings.TrimSpace(dataDir)
	if dir != "" {
		SetDataDir(dir)
	} else {
		extraMu.RLock()
		dir = extraDir
		extraMu.RUnlock()
	}

	bundle := ServerBackupBundle{
		Version:      BackupBundleVersion,
		App:          BackupBundleApp,
		ExportedAt:   time.Now().UTC().Unix(),
		ExtraSources: GetExtraSourcesConfig(),
		ChannelPrefs: GetChannelPrefs(),
		M3UFiles:     make(map[string]string),
	}

	if dir != "" {
		m3uDir := filepath.Join(dir, "m3u")
		if entries, err := os.ReadDir(m3uDir); err == nil {
			totalBytes := 0
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := filepath.Base(e.Name())
				low := strings.ToLower(name)
				if !strings.HasSuffix(low, ".m3u") && !strings.HasSuffix(low, ".m3u8") {
					continue
				}
				info, err := e.Info()
				if err != nil || info.Size() <= 0 || info.Size() > maxExtraM3UBytes {
					continue
				}
				if totalBytes+int(info.Size()) > maxTotalM3UBackup {
					break
				}
				if raw, err := os.ReadFile(filepath.Join(m3uDir, name)); err == nil {
					bundle.M3UFiles[name] = string(raw)
					totalBytes += len(raw)
				}
			}
		}

		if raw, err := os.ReadFile(filepath.Join(dir, "library.json")); err == nil && json.Valid(raw) {
			bundle.LibraryJSON = json.RawMessage(append([]byte(nil), raw...))
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "watchlist.json")); err == nil && json.Valid(raw) {
			bundle.WatchlistJSON = json.RawMessage(append([]byte(nil), raw...))
		}
		if raw, err := os.ReadFile(filepath.Join(dir, "radio_stations.json")); err == nil && json.Valid(raw) {
			bundle.RadioStations = json.RawMessage(append([]byte(nil), raw...))
		}
	}

	if len(bundle.M3UFiles) == 0 {
		bundle.M3UFiles = nil
	}
	if len(bundle.ChannelPrefs) == 0 {
		bundle.ChannelPrefs = nil
	}
	return bundle, nil
}

// ImportBackupBundle validates and restores a ServerBackupBundle into dataDir.
func ImportBackupBundle(dataDir string, bundle ServerBackupBundle) (BackupRestoreSummary, error) {
	var summary BackupRestoreSummary
	if bundle.Version != 0 && bundle.Version > BackupBundleVersion {
		return summary, fmt.Errorf("unsupported backup version: %d", bundle.Version)
	}
	if bundle.App != "" && bundle.App != BackupBundleApp {
		return summary, fmt.Errorf("invalid backup bundle app: %q", bundle.App)
	}

	dir := strings.TrimSpace(dataDir)
	if dir != "" {
		SetDataDir(dir)
	} else {
		extraMu.RLock()
		dir = extraDir
		extraMu.RUnlock()
	}

	// Restore local .m3u files strictly under <dataDir>/m3u/ with traversal & content checks.
	if dir != "" && len(bundle.M3UFiles) > 0 {
		m3uDir := filepath.Join(dir, "m3u")
		if err := os.MkdirAll(m3uDir, 0755); err != nil {
			return summary, err
		}
		totalBytes := 0
		for rawName, content := range bundle.M3UFiles {
			if strings.ContainsAny(rawName, `/\`) || strings.Contains(rawName, "..") {
				return summary, fmt.Errorf("unsafe playlist filename in backup: %q", rawName)
			}
			base := filepath.Base(strings.TrimSpace(rawName))
			low := strings.ToLower(base)
			if base == "" || base == "." || base == ".." || (!strings.HasSuffix(low, ".m3u") && !strings.HasSuffix(low, ".m3u8")) {
				return summary, fmt.Errorf("invalid playlist filename in backup: %q", rawName)
			}
			if len(content) == 0 || len(content) > maxExtraM3UBytes {
				return summary, fmt.Errorf("playlist %q exceeds 6 MB size limit or is empty", base)
			}
			if !strings.Contains(strings.ToUpper(content), "#EXTINF") {
				return summary, fmt.Errorf("playlist %q missing #EXTINF entries", base)
			}
			totalBytes += len(content)
			if totalBytes > maxTotalM3UBackup {
				return summary, fmt.Errorf("total imported playlist size exceeds 16 MB limit")
			}
			if err := os.WriteFile(filepath.Join(m3uDir, base), []byte(content), 0644); err != nil {
				return summary, err
			}
			summary.M3UFilesRestored++
		}
	}

	// Restore extra_sources.json (sanitizes preset IDs, URLs, file basenames, EPG regions/URLs, schedule).
	if err := SetExtraSourcesConfig(bundle.ExtraSources); err != nil {
		return summary, err
	}
	appliedCfg := GetExtraSourcesConfig()
	summary.BuiltinsEnabled = len(appliedCfg.EnabledBuiltins)
	summary.CustomSources = len(appliedCfg.CustomSources)
	summary.CustomEPGURLs = len(appliedCfg.CustomEPGURLs)
	summary.AutoRefreshHours = appliedCfg.AutoRefreshHours

	// Restore channel preferences (hide/favorite/rename/group).
	nextPrefs := bundle.ChannelPrefs
	if nextPrefs == nil {
		nextPrefs = make(map[string]ChannelPref)
	}
	if err := SetChannelPrefs(nextPrefs); err != nil {
		return summary, err
	}
	summary.ChannelPrefsCount = len(GetChannelPrefs())

	// Restore library.json and watchlist.json if included & valid JSON.
	if dir != "" && len(bundle.LibraryJSON) > 0 && string(bundle.LibraryJSON) != "null" {
		if !json.Valid(bundle.LibraryJSON) {
			return summary, fmt.Errorf("invalid library_json in backup")
		}
		target := filepath.Join(dir, "library.json")
		if err := os.WriteFile(target, bundle.LibraryJSON, 0644); err != nil {
			return summary, err
		}
		_ = config.Library().Load()
		summary.LibraryRestored = true
	}
	if dir != "" && len(bundle.WatchlistJSON) > 0 && string(bundle.WatchlistJSON) != "null" {
		if !json.Valid(bundle.WatchlistJSON) {
			return summary, fmt.Errorf("invalid watchlist_json in backup")
		}
		target := filepath.Join(dir, "watchlist.json")
		if err := os.WriteFile(target, bundle.WatchlistJSON, 0644); err != nil {
			return summary, err
		}
		summary.WatchlistRestored = true
	}
	if dir != "" && len(bundle.RadioStations) > 0 && string(bundle.RadioStations) != "null" {
		if !json.Valid(bundle.RadioStations) {
			return summary, fmt.Errorf("invalid radio_stations in backup")
		}
		target := filepath.Join(dir, "radio_stations.json")
		if err := os.WriteFile(target, bundle.RadioStations, 0644); err != nil {
			return summary, err
		}
		summary.RadioStationsRestored = true
	}

	summary.HasAndroidSettings = len(bundle.AndroidSettings) > 0 && string(bundle.AndroidSettings) != "null"
	return summary, nil
}
