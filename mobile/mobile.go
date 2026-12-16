// Package mobile exposes gomobile-compatible bindings for running anthology-dav on Android.
package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"anthology-dav/auth"
	"anthology-dav/live"
	"anthology-dav/media"
	"anthology-dav/server"
	"anthology-dav/web"
)

const (
	maxLogLines     = 2000
	maxLogLineBytes = 2048
)

type logRingBuffer struct {
	mu      sync.Mutex
	lines   []string
	pending bytes.Buffer
}

func (b *logRingBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	for _, ch := range p {
		if ch == '\n' {
			b.appendLineLocked(b.pending.String())
			b.pending.Reset()
		} else if ch != '\r' && b.pending.Len() < maxLogLineBytes {
			b.pending.WriteByte(ch)
		}
	}
	return len(p), nil
}

func (b *logRingBuffer) appendLineLocked(line string) {
	line = strings.TrimRight(line, " \t")
	if line == "" {
		return
	}
	if len(b.lines) >= maxLogLines {
		copy(b.lines, b.lines[1:])
		b.lines[len(b.lines)-1] = line
	} else {
		b.lines = append(b.lines, line)
	}
}

func (b *logRingBuffer) Snapshot() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	count := len(b.lines)
	hasPending := b.pending.Len() > 0
	if count == 0 && !hasPending {
		return ""
	}
	out := make([]string, 0, count+1)
	out = append(out, b.lines...)
	if hasPending {
		if tail := strings.TrimRight(b.pending.String(), " \t"); tail != "" {
			out = append(out, tail)
		}
	}
	return strings.Join(out, "\n")
}

func (b *logRingBuffer) Clear() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = nil
	b.pending.Reset()
}

var (
	mu            sync.Mutex
	instance      *server.Instance
	startedAt     time.Time
	ipAllowlist   string
	authRateLimit = true
	adminToken    string
	tlsEnabled    bool
	extraMediaDir string
	logOnce       sync.Once
	logBuf        = &logRingBuffer{}
)

func ensureLogHook() {
	logOnce.Do(func() {
		log.SetOutput(io.MultiWriter(os.Stderr, logBuf))
	})
}

// StartServer starts the embedded Anthology HTTP/WebDAV engine on the given host and port.
// dataDir should point to Android's context.filesDir (e.g. /data/user/0/app.atlas.server/files).
func StartServer(dataDir string, host string, port int64) error {
	return StartServerWithAuth(dataDir, host, port, "", "")
}

// StartServerWithAuth starts the embedded server and optionally requires HTTP Basic Auth
// for requests arriving over the LAN. Loopback requests remain accessible locally.
func StartServerWithAuth(dataDir string, host string, port int64, username string, password string) error {
	ensureLogHook()

	mu.Lock()
	defer mu.Unlock()

	if instance != nil && instance.IsRunning() {
		return nil
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if port <= 0 {
		port = 8085
	}
	pubURL := ""
	if host == "127.0.0.1" || host == "localhost" {
		scheme := "http"
		if tlsEnabled {
			scheme = "https"
		}
		pubURL = fmt.Sprintf("%s://127.0.0.1:%d", scheme, port)
	}

	inst, err := server.Start(server.Options{
		Host:           host,
		Port:           int(port),
		DataDir:        dataDir,
		PublicURL:      pubURL,
		AccessUsername: username,
		AccessPassword: password,
		AdminToken:     adminToken,
		IPAllowlist:    ipAllowlist,
		AuthRateLimit:  authRateLimit,
		TLSEnabled:     tlsEnabled,
		ExtraMediaDir:  extraMediaDir,
	})
	if err != nil {
		log.Printf("[ERR] Failed to start server on %s:%d: %v", host, port, err)
		return err
	}
	instance = inst
	startedAt = time.Now()
	return nil
}

// StopServer stops the embedded Anthology server if running.
func StopServer() error {
	ensureLogHook()

	mu.Lock()
	inst := instance
	instance = nil
	startedAt = time.Time{}
	mu.Unlock()
	if inst != nil {
		err := inst.Stop()
		if err != nil {
			log.Printf("[WARN] Server stop returned error: %v", err)
		} else {
			log.Printf("[INFO] Server stopped cleanly.")
		}
		return err
	}
	return nil
}

// IsRunning returns true if the embedded server is currently listening.
func IsRunning() bool {
	mu.Lock()
	inst := instance
	mu.Unlock()
	return inst != nil && inst.IsRunning()
}

// GetBaseURL returns the server's primary local URL (e.g. http://127.0.0.1:8085).
func GetBaseURL() string {
	mu.Lock()
	inst := instance
	mu.Unlock()
	if inst == nil {
		return ""
	}
	return inst.BaseURL()
}

// GetLANURL returns the LAN-accessible URL when bound to 0.0.0.0.
func GetLANURL() string {
	mu.Lock()
	inst := instance
	mu.Unlock()
	if inst == nil {
		return ""
	}
	return inst.LANURL()
}

// GetUptimeSeconds returns the number of seconds the server has been running, or 0 if stopped.
func GetUptimeSeconds() int64 {
	mu.Lock()
	inst := instance
	start := startedAt
	mu.Unlock()
	if inst == nil || !inst.IsRunning() || start.IsZero() {
		return 0
	}
	secs := int64(time.Since(start).Seconds())
	if secs < 0 {
		return 0
	}
	return secs
}

// GetLogs returns the most recent server log lines separated by newlines.
func GetLogs() string {
	return logBuf.Snapshot()
}

// ClearLogs clears the in-memory server log buffer.
func ClearLogs() {
	logBuf.Clear()
}

// AppendLog writes a single lifecycle message into the shared server log buffer.
func AppendLog(message string) {
	msg := strings.TrimSpace(message)
	if msg == "" {
		return
	}
	ensureLogHook()
	log.Printf("[SERVICE] %s", msg)
}

// ConfigureExtraSources persists and activates extra M3U playlist settings (JSON-encoded live.ExtraSourcesConfig).
func ConfigureExtraSources(dataDir string, configJSON string) error {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		live.SetDataDir(dataDir)
	}
	var cfg live.ExtraSourcesConfig
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		return fmt.Errorf("invalid extra sources config: %w", err)
	}
	return live.SetExtraSourcesConfig(cfg)
}

// ReloadLiveCatalog forces a fresh fetch/merge of the base catalog and all enabled extra M3U sources,
// returning a JSON-encoded live.CatalogStats snapshot.
func ReloadLiveCatalog(dataDir string) string {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		live.SetDataDir(dataDir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
	defer cancel()
	_, stats := live.ReloadChannels(ctx)
	raw, err := json.Marshal(stats)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// GetClients returns the connected-player log as a JSON-encoded live.ClientsSnapshot.
func GetClients() string {
	raw, err := json.Marshal(live.GetClientsSnapshot())
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// ResetClients clears the connected-player log.
func ResetClients() {
	live.ResetClients()
}

// GetChannelSources returns a channel's selectable stream sources as JSON.
func GetChannelSources(dataDir string, channelID string) string {
	if strings.TrimSpace(dataDir) != "" {
		live.SetDataDir(dataDir)
	}
	ch := live.FindChannel(context.Background(), channelID)
	if ch == nil {
		return "{}"
	}
	choices := live.ChannelSourceChoices(*ch)
	raw, err := json.Marshal(map[string]any{
		"status":    "ok",
		"id":        ch.ID,
		"name":      ch.Name,
		"group":     ch.CleanGroup,
		"preferred": ch.PreferredSource,
		"sources":   choices,
		// "Has alternatives" is the only thing worth listing 500 channels for: a
		// channel with one URL has nothing to choose, so the picker can hide it.
		"alternatives": len(choices) > 1,
	})
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// ChannelPickerEntry is one row of the app's channel list, for choosing which
// channel's source to pin. It carries the id so the app never has to know one.
type ChannelPickerEntry struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Group    string `json:"group"`
	Logo     string `json:"logo"`
	Lang     string `json:"lang"`
	Favorite bool   `json:"favorite"`
	Pinned   bool   `json:"pinned"`
	// Sources is how many stream URLs the channel carries; fewer than two means
	// there is nothing to pick between.
	Sources int `json:"sources"`
}

// ListChannelsForPicker powers the app's channel search. It is called once each
// time the picker opens, so it does the cheap thing: read the catalog that is
// already loaded, string-match it, and cap the result.
//
// withAlternatives keeps only channels that actually have more than one URL,
// which is the interesting set when the question is "which source".
func ListChannelsForPicker(dataDir string, query string, withAlternatives bool, limit int) string {
	if strings.TrimSpace(dataDir) != "" {
		live.SetDataDir(dataDir)
	}
	ctx := context.Background()
	channels := live.GetVisibleChannels(ctx)
	if limit <= 0 || limit > 500 {
		limit = 200
	}

	q := strings.ToLower(strings.TrimSpace(query))
	terms := strings.Fields(q)

	out := make([]ChannelPickerEntry, 0, 64)
	for i := range channels {
		ch := &channels[i]
		if withAlternatives && len(live.ChannelSourceChoices(*ch)) < 2 && ch.PreferredSource == "" {
			continue
		}
		if len(terms) > 0 {
			haystack := strings.ToLower(ch.Name + " " + ch.ID + " " + ch.CleanGroup + " " + ch.CustomName)
			matched := true
			for _, t := range terms {
				if !strings.Contains(haystack, t) {
					matched = false
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, ChannelPickerEntry{
			ID:       ch.ID,
			Name:     ch.Name,
			Group:    ch.CleanGroup,
			Logo:     ch.Logo,
			Lang:     ch.Lang,
			Favorite: ch.Favorite,
			Pinned:   ch.PreferredSource != "",
			Sources:  len(live.ChannelSourceChoices(*ch)),
		})
		if len(out) >= limit {
			break
		}
	}

	raw, err := json.Marshal(map[string]any{
		"status":   "ok",
		"query":    q,
		"total":    len(channels),
		"returned": len(out),
		"channels": out,
	})
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// GetExtraSourcesStats returns the most recent live.CatalogStats snapshot encoded as JSON.
func GetExtraSourcesStats() string {
	stats := live.GetCatalogStats()
	raw, err := json.Marshal(stats)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// GetExtraSourcesConfig returns the current persisted live.ExtraSourcesConfig encoded as JSON.
func GetExtraSourcesConfig(dataDir string) string {
	if strings.TrimSpace(dataDir) != "" {
		live.SetDataDir(dataDir)
	}
	cfg := live.GetExtraSourcesConfig()
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// StartStreamHealthCheck triggers a non-blocking background stream health scan and returns JSON summary.
func StartStreamHealthCheck(dataDir string, force bool) string {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		live.SetDataDir(dataDir)
	}
	summary := live.StartStreamHealthCheck(force)
	raw, err := json.Marshal(summary)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// GetStreamHealthSummary returns the current/last stream health check summary encoded as JSON.
func GetStreamHealthSummary() string {
	summary := live.GetStreamHealthSummary()
	raw, err := json.Marshal(summary)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// RefreshEPG forces a reload of active XMLTV EPG feeds (TR + matched/enabled AZ/BG/CY + custom URLs) and returns JSON status.
func RefreshEPG(dataDir string) string {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		live.SetDataDir(dataDir)
		live.SetEPGCacheDir(dataDir + "/epg")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	st := live.RefreshEPG(ctx)
	raw, err := json.Marshal(st)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// GetEPGStatus returns the current XMLTV EPG status encoded as JSON.
func GetEPGStatus() string {
	st := live.GetEPGStatus()
	raw, err := json.Marshal(st)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// GetSchedulerStatus returns the background auto-refresh scheduler status encoded as JSON.
func GetSchedulerStatus() string {
	st := live.GetSchedulerStatus()
	raw, err := json.Marshal(st)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// GetChannelPrefs returns every stored channel override as JSON, keyed by
// channel id. The app needs the whole map so pinning a source does not wipe the
// channel's other overrides.
func GetChannelPrefs(dataDir string) string {
	if strings.TrimSpace(dataDir) != "" {
		live.SetDataDir(dataDir)
	}
	raw, err := json.Marshal(live.GetChannelPrefs())
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// SetChannelPref stores one channel's overrides from a JSON live.ChannelPref.
func SetChannelPref(dataDir string, channelID string, prefJSON string) error {
	if strings.TrimSpace(dataDir) != "" {
		live.SetDataDir(dataDir)
	}
	var pref live.ChannelPref
	if err := json.Unmarshal([]byte(prefJSON), &pref); err != nil {
		return fmt.Errorf("invalid channel pref: %w", err)
	}
	_, err := live.UpdateChannelPref(channelID, pref)
	return err
}

// GetChannelPrefsSummary returns counts of hidden, favorite, renamed, and regrouped channels as JSON.
func GetChannelPrefsSummary(dataDir string) string {
	if strings.TrimSpace(dataDir) != "" {
		live.SetDataDir(dataDir)
	}
	st := live.GetChannelPrefsSummary()
	raw, err := json.Marshal(st)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// ExportBackupJSON exports persistent server state (extra_sources, channel_prefs, local .m3u files, library, watchlist) as JSON.
func ExportBackupJSON(dataDir string) (string, error) {
	bundle, err := live.ExportBackupBundle(dataDir)
	if err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// ImportBackupJSON validates and restores a ServerBackupBundle JSON string into dataDir and returns a summary JSON string.
func ImportBackupJSON(dataDir, bundleJSON string) (string, error) {
	ensureLogHook()
	var bundle live.ServerBackupBundle
	if err := json.Unmarshal([]byte(bundleJSON), &bundle); err != nil {
		return "", err
	}
	summary, err := live.ImportBackupBundle(dataDir, bundle)
	if err != nil {
		return "", err
	}
	if summary.RadioStationsRestored {
		media.SetDataDir(dataDir)
		media.ReloadRadioState()
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		return "{}", nil
	}
	return string(raw), nil
}

// SetLANSecurityConfig validates and stores the optional LAN IP/CIDR allowlist and Basic Auth rate-limit flag.
// Changes take effect on the next StartServerWithAuth / restart.
func SetLANSecurityConfig(allowlist string, rateLimit bool) error {
	if _, err := auth.ParseIPAllowlist(allowlist); err != nil {
		return err
	}
	mu.Lock()
	ipAllowlist = strings.TrimSpace(allowlist)
	authRateLimit = rateLimit
	mu.Unlock()
	return nil
}

// SetRadioCountry configures which country feeds the built-in internet radio
// catalog (ISO 3166-1 alpha-2, e.g. "TR"; "all"/"INT" for worldwide). Changing
// it drops the cached catalog and kicks a background refresh.
func SetRadioCountry(country string) {
	clean := strings.TrimSpace(country)
	if clean == "" {
		clean = "TR"
	}
	media.SetDefaultRadioCountry(clean)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		_, _ = media.RefreshRadioCatalog(ctx, true)
	}()
}

// GetRadioCountry returns the configured radio catalog country code.
func GetRadioCountry() string {
	return media.DefaultRadioCountry()
}

// RefreshRadioCatalog forces a re-fetch of the internet radio directory and
// returns its status JSON.
func RefreshRadioCatalog(dataDir string) string {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		media.SetDataDir(dataDir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	count, err := media.RefreshRadioCatalog(ctx, true)
	info := media.RadioCatalogInfo()
	info["count"] = count
	if err != nil {
		info["error"] = err.Error()
	}
	raw, marshalErr := json.Marshal(info)
	if marshalErr != nil {
		return "{}"
	}
	return string(raw)
}

// BrowseRadioStations searches the internet radio directory. country may be
// empty (uses the configured default), q and tag may be empty.
func BrowseRadioStations(dataDir string, country string, tag string, query string, limit int64) (string, error) {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		media.SetDataDir(dataDir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cc := strings.TrimSpace(country)
	if cc == "" {
		cc = media.DefaultRadioCountry()
	}
	found, err := media.SearchRadioBrowser(ctx, cc, tag, query, int(limit))
	if err != nil {
		return "", err
	}
	stations := media.SearchResultStations(found)
	raw, marshalErr := json.Marshal(stations)
	if marshalErr != nil {
		return "[]", nil
	}
	return string(raw), nil
}

// ImportRadioStation adds a directory station (by stationuuid) to the saved list.
func ImportRadioStation(dataDir string, uuid string) (string, error) {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		media.SetDataDir(dataDir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	st, err := media.ImportRadioBrowserStation(ctx, uuid)
	if err != nil {
		return "", err
	}
	raw, marshalErr := json.Marshal(st)
	if marshalErr != nil {
		return "{}", nil
	}
	return string(raw), nil
}

// ReportRadioClick reports a play to the directory for popularity ranking.
func ReportRadioClick(uuid string) {
	media.ReportRadioBrowserClick(context.Background(), uuid)
}

// SetUIPrefs live-syncs the Android app's theme ("dark"|"light"), palette ("coral"|"ocean"|"forest"|"violet"),
// and default language ("tr"|"en") to the embedded Web UI without restarting the server.
func SetUIPrefs(themeMode string, colorPalette string, language string) {
	web.SetDefaultUIPrefs(themeMode, colorPalette, language)
}

// SetAdminToken sets the optional admin API token required on mutating API and WebDAV requests
// from non-loopback clients (pass empty string to disable). Takes effect on next server start/restart.
func SetAdminToken(token string) {
	mu.Lock()
	adminToken = strings.TrimSpace(token)
	mu.Unlock()
}

// SetTLSConfig enables or disables optional HTTPS/TLS for the next server start/restart.
func SetTLSConfig(enabled bool) {
	mu.Lock()
	tlsEnabled = enabled
	mu.Unlock()
}

// SetExtraMediaDir configures an optional read-only extra directory scanned for local audio/video files.
func SetExtraMediaDir(dir string) {
	clean := strings.TrimSpace(dir)
	mu.Lock()
	extraMediaDir = clean
	mu.Unlock()
	media.SetExtraMediaDir(clean)
}

// GetTLSCertInfo returns JSON metadata about the current TLS certificate inside <dataDir>/tls/.
func GetTLSCertInfo(dataDir string) string {
	info := server.GetTLSCertInfo(dataDir)
	raw, err := json.Marshal(info)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// RegenerateTLSCert generates a fresh self-signed ECDSA P-256 certificate covering loopback
// plus detected LAN/Tailscale IPs and any optional comma-separated extraIPs.
func RegenerateTLSCert(dataDir string, extraIPsCSV string) (string, error) {
	ensureLogHook()
	var extras []string
	for _, tok := range strings.Split(extraIPsCSV, ",") {
		if t := strings.TrimSpace(tok); t != "" {
			extras = append(extras, t)
		}
	}
	_, info, err := server.RegenerateSelfSignedCert(dataDir, extras)
	if err != nil {
		return "", err
	}
	log.Printf("[TLS] Regenerated self-signed certificate (SHA-256 %s, %d SANs)", info.FingerprintSHA256, len(info.SANs))
	raw, err := json.Marshal(info)
	if err != nil {
		return "{}", nil
	}
	return string(raw), nil
}

// ImportTLSCert validates and stores a custom PEM certificate and private key pair.
func ImportTLSCert(dataDir string, certPEM string, keyPEM string) (string, error) {
	ensureLogHook()
	info, err := server.ImportCustomTLSCert(dataDir, certPEM, keyPEM)
	if err != nil {
		return "", err
	}
	log.Printf("[TLS] Imported custom TLS certificate (SHA-256 %s)", info.FingerprintSHA256)
	raw, err := json.Marshal(info)
	if err != nil {
		return "{}", nil
	}
	return string(raw), nil
}

// GetTLSCertPEM returns the public PEM certificate (never the private key) for exporting/trusting.
func GetTLSCertPEM(dataDir string) (string, error) {
	return server.ReadTLSCertPEM(dataDir)
}

// ListLocalMedia returns a JSON array of indexed local audio and video files.
func ListLocalMedia(dataDir string) string {
	if strings.TrimSpace(dataDir) != "" {
		media.SetDataDir(dataDir)
	}
	items := media.ListItems("")
	raw, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// DeleteLocalMedia removes a managed media file inside <dataDir>/media by its item ID.
func DeleteLocalMedia(dataDir string, id string) error {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		media.SetDataDir(dataDir)
	}
	return media.DeleteManagedItem(id)
}

// ListRadioStations returns a JSON array of built-in and custom internet radio stations.
func ListRadioStations(dataDir string) string {
	if strings.TrimSpace(dataDir) != "" {
		media.SetDataDir(dataDir)
	}
	stations := media.ListRadioStations()
	raw, err := json.Marshal(stations)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// AddRadioStation validates and persists a custom internet radio stream, returning its JSON object.
func AddRadioStation(dataDir string, name string, streamURL string, genre string, country string) (string, error) {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		media.SetDataDir(dataDir)
	}
	st, err := media.AddCustomRadioStation(name, streamURL, genre, country, "")
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return "{}", nil
	}
	return string(raw), nil
}

// SetRadioStationEnabled enables or disables a built-in or custom internet radio station.
func SetRadioStationEnabled(dataDir string, id string, enabled bool) error {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		media.SetDataDir(dataDir)
	}
	_, err := media.UpdateRadioStation(id, &enabled, "", "", "", "")
	return err
}

// DeleteRadioStation removes a user-added internet radio station.
func DeleteRadioStation(dataDir string, id string) error {
	ensureLogHook()
	if strings.TrimSpace(dataDir) != "" {
		media.SetDataDir(dataDir)
	}
	return media.DeleteCustomRadioStation(id)
}
