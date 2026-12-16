package live

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	extraSourcesFileName = "extra_sources.json"
	extraCacheTTL        = 15 * time.Minute
	maxExtraM3UBytes     = 6 * 1024 * 1024
)

// ExtraSource represents a built-in public FTA playlist, a remote M3U URL, or an imported local .m3u file.
type ExtraSource struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`                // "builtin", "url", or "file"
	URL      string `json:"url,omitempty"`       // For "builtin" / "url"
	FileName string `json:"file_name,omitempty"` // For "file" (stored strictly under <dataDir>/m3u/)
	Enabled  bool   `json:"enabled"`
}

// ExtraSourcesConfig controls how additional M3U playlists, regional EPG feeds, and auto-refresh are configured.
type ExtraSourcesConfig struct {
	IncludeNewChannels bool          `json:"include_new_channels"`
	EnabledBuiltins    []string      `json:"enabled_builtins"`
	CustomSources      []ExtraSource `json:"custom_sources"`
	EnabledEPGRegions  []string      `json:"enabled_epg_regions,omitempty"`
	CustomEPGURLs      []string      `json:"custom_epg_urls,omitempty"`
	AutoRefreshHours   int           `json:"auto_refresh_hours,omitempty"`
	AutoHealthCheck    bool          `json:"auto_health_check,omitempty"`
}

// SourceMergeResult reports the outcome of loading and merging a single extra playlist.
type SourceMergeResult struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Enabled       bool   `json:"enabled"`
	BackupsAdded  int    `json:"backups_added"`
	ChannelsAdded int    `json:"channels_added"`
	TotalEntries  int    `json:"total_entries"`
	FromCache     bool   `json:"from_cache,omitempty"`
	Error         string `json:"error,omitempty"`
	UpdatedAt     int64  `json:"updated_at,omitempty"`
}

// CatalogStats summarizes the base and merged live TV catalog.
type CatalogStats struct {
	BaseChannels       int                 `json:"base_channels"`
	ExtraChannels      int                 `json:"extra_channels"`
	ExtraBackups       int                 `json:"extra_backups"`
	TotalChannels      int                 `json:"total_channels"`
	ActiveSources      int                 `json:"active_sources"`
	IncludeNewChannels bool                `json:"include_new_channels"`
	Sources            []SourceMergeResult `json:"sources"`
}

var builtinPresets = []ExtraSource{
	{
		ID:      "iptv_org_tr",
		Name:    "iptv-org TR",
		Kind:    "builtin",
		URL:     "https://raw.githubusercontent.com/iptv-org/iptv/master/streams/tr.m3u",
		Enabled: true,
	},
	{
		ID:      "freetv_tr",
		Name:    "Free-TV TR",
		Kind:    "builtin",
		URL:     "https://raw.githubusercontent.com/Free-TV/IPTV/master/playlists/playlist_turkey.m3u8",
		Enabled: true,
	},
	{
		ID:      "freetv_az",
		Name:    "Free-TV AZ",
		Kind:    "builtin",
		URL:     "https://raw.githubusercontent.com/Free-TV/IPTV/master/playlists/playlist_azerbaijan.m3u8",
		Enabled: true,
	},
	{
		ID:      "iptv_org_az",
		Name:    "iptv-org AZ",
		Kind:    "builtin",
		URL:     "https://raw.githubusercontent.com/iptv-org/iptv/master/streams/az.m3u",
		Enabled: false,
	},
	{
		// Scrapes Seir Sanduk: ~65 Bulgarian channels whose signed HLS URLs are
		// renewed on demand (see bgtv.go). On by default because it is the only
		// Bulgarian source that needs no login and covers channels the public
		// playlists miss.
		ID:      bgTVScraperID,
		Name:    "BG Live TV · Seirsanduk",
		Kind:    "scrape",
		URL:     bgTVUpstream,
		Enabled: true,
	},
}

// BuiltinExtraSources returns a copy of the curated public free-to-air playlist presets.
func BuiltinExtraSources() []ExtraSource {
	out := make([]ExtraSource, len(builtinPresets))
	copy(out, builtinPresets)
	return out
}

// DefaultExtraSourcesConfig returns the default extra-playlist settings.
func DefaultExtraSourcesConfig() ExtraSourcesConfig {
	enabled := make([]string, 0, len(builtinPresets))
	for _, p := range builtinPresets {
		if p.Enabled {
			enabled = append(enabled, p.ID)
		}
	}
	// iptv-org country presets all start disabled: there are ~200 of them and the
	// app's country picker is where they get turned on.
	return ExtraSourcesConfig{
		IncludeNewChannels: true,
		EnabledBuiltins:    enabled,
		CustomSources:      []ExtraSource{},
		EnabledEPGRegions:  []string{},
		CustomEPGURLs:      []string{},
		AutoRefreshHours:   12,
		AutoHealthCheck:    false,
	}
}

var (
	extraMu    sync.RWMutex
	extraDir   string
	extraCfg   = DefaultExtraSourcesConfig()
	lastStats  = CatalogStats{IncludeNewChannels: true, Sources: []SourceMergeResult{}}
	extraSetup bool

	reAtQuality    = regexp.MustCompile(`@[A-Za-z0-9]+$`)
	reCountryTLD   = regexp.MustCompile(`\.[a-z]{2}$`)
	reParenMeta    = regexp.MustCompile(`(?i)\s*\([^)]*\b(?:\d{3,4}[pi]|hd|fhd|uhd|sd|4k|geo|backup|alt|live|fps|kbit|mbps)\b[^)]*\)`)
	reBracketMeta  = regexp.MustCompile(`\s*\[[^\]]*\]`)
	reCircleGlyphs = regexp.MustCompile(`[ⒼⓈⓎⓋⓇ]+`)
	reSafeIDChars  = regexp.MustCompile(`[^a-zA-Z0-9._-]`)
	reMultiSpace   = regexp.MustCompile(`\s+`)
)

// Exact normalized channel aliases for safe merging across different M3U naming conventions.
var channelMatchAliases = map[string]string{
	"360":                "tv360",
	"360tv":              "tv360",
	"24tv":               "kanal24",
	"tr24tv":             "kanal24",
	"tv24":               "kanal24",
	"a2tv":               "a2",
	"nowtv":              "now",
	"trtspor1":           "trtspor",
	"trtspor2":           "trtsporyildiz",
	"haberturktv":        "haberturk",
	"benguturktv":        "benguturk",
	"flashhabertv":       "flashhaber",
	"tgrtbelgeseltv":     "tgrtbelgesel",
	"powerturktv":        "powerturk",
	"number1tv":          "nr1",
	"numberonetv":        "nr1",
	"krttv":              "krt",
	"trt3":               "tbmmtv",
	"trt3spor":           "trtspor",
	"ntvhaber":           "ntv",
	"trteba":             "trtebaortaokul",
	"bloomberghtekonomi": "bloomberght",
	"trt2kultursanat":    "trt2",
	"azertv":             "aztv",
	"xezertv":            "xezertv",
	"kralpoptv":          "kralpop",
	"tlctv":              "tlc",
	"sozcu":              "sozcutv",
	"ulke":               "ulketv",
	"tgrt":               "tgrthaber",
	"fenerbahcetv":       "fbtv",

	// Bulgarian FTA channels (iptv-org ids / site names -> one canonical key)
	"bnt1":               "bnt1",
	"bnt1hd":             "bnt1",
	"bnt1bulgaria":       "bnt1",
	"bnt2":               "bnt2",
	"bnt2hd":             "bnt2",
	"bnt3":               "bnt3",
	"bnt3hd":             "bnt3",
	"bnt4":               "bnt4",
	"bnt4hd":             "bnt4",
	"bntworld":           "bnt4",
	"btv":                "btv",
	"btvhd":              "btv",
	"btvaction":          "btvaction",
	"btvactionhd":        "btvaction",
	"btvcinema":          "btvcinema",
	"btvcomedy":          "btvcomedy",
	"btvcomedyhd":        "btvcomedy",
	"btvlady":            "btvlady",
	"btvstory":           "btvstory",
	"novatv":             "nova",
	"novatvhd":           "nova",
	"novanews":           "novanews",
	"novasport":          "novasport",
	"kinonova":           "kinonova",
	"diemasport1":        "diemasport",
	"city":               "citytv",
	"tv1bg":              "tv1",
	"tv1bulgaria":        "tv1",
	"euronewsbulgaria":   "euronewsbulgaria",
	"euronewsbg":         "euronewsbulgaria",
}

// SetDataDir configures the base directory used to store extra_sources.json, imported m3u files, and remote cache.
func SetDataDir(dir string) {
	clean := strings.TrimSpace(dir)
	if clean == "" {
		return
	}
	_ = os.MkdirAll(filepath.Join(clean, "m3u"), 0755)
	_ = os.MkdirAll(filepath.Join(clean, "m3u_cache"), 0755)

	extraMu.Lock()
	extraDir = clean
	if !extraSetup {
		extraCfg = DefaultExtraSourcesConfig()
		extraSetup = true
	}
	cfgPath := filepath.Join(clean, extraSourcesFileName)
	if raw, err := os.ReadFile(cfgPath); err == nil {
		var loaded ExtraSourcesConfig
		if json.Unmarshal(raw, &loaded) == nil {
			extraCfg = sanitizeExtraConfig(loaded)
		}
	}
	extraMu.Unlock()

	loadStreamHealthFromDisk(clean)
	loadChannelPrefsFromDisk(clean)
	notifySchedulerConfigChanged()
}

// GetExtraSourcesConfig returns the current extra-playlist configuration.
func GetExtraSourcesConfig() ExtraSourcesConfig {
	extraMu.RLock()
	defer extraMu.RUnlock()
	return cloneExtraConfig(extraCfg)
}

// SetExtraSourcesConfig validates, persists, and activates a new extra-playlist configuration.
func SetExtraSourcesConfig(cfg ExtraSourcesConfig) error {
	clean := sanitizeExtraConfig(cfg)

	extraMu.Lock()
	extraCfg = clean
	extraSetup = true
	dir := extraDir
	extraMu.Unlock()

	if dir != "" {
		raw, err := json.MarshalIndent(clean, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, extraSourcesFileName), raw, 0644); err != nil {
			return err
		}
	}

	InvalidateCatalogCache()
	notifySchedulerConfigChanged()
	return nil
}

// GetCatalogStats returns a snapshot of the most recent catalog merge summary.
func GetCatalogStats() CatalogStats {
	extraMu.RLock()
	defer extraMu.RUnlock()
	cp := lastStats
	cp.Sources = make([]SourceMergeResult, len(lastStats.Sources))
	copy(cp.Sources, lastStats.Sources)
	return cp
}

// IsValidExtraHTTPURL returns true if raw is a valid http:// or https:// URL with a non-empty host.
func IsValidExtraHTTPURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n") {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme == "http" || scheme == "https"
}

func randomSourceHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// SaveCustomM3UFile validates and writes an uploaded M3U playlist strictly under <dataDir>/m3u/.
func SaveCustomM3UFile(label string, content string) (ExtraSource, error) {
	if len(content) == 0 {
		return ExtraSource{}, fmt.Errorf("empty playlist")
	}
	if len(content) > maxExtraM3UBytes {
		return ExtraSource{}, fmt.Errorf("playlist exceeds 6 MB limit")
	}
	if !strings.Contains(strings.ToUpper(content), "#EXTINF") {
		return ExtraSource{}, fmt.Errorf("playlist does not contain valid #EXTINF entries")
	}

	extraMu.RLock()
	dir := extraDir
	extraMu.RUnlock()
	if dir == "" {
		return ExtraSource{}, fmt.Errorf("server data directory is not configured")
	}

	m3uDir := filepath.Join(dir, "m3u")
	if err := os.MkdirAll(m3uDir, 0755); err != nil {
		return ExtraSource{}, err
	}

	id := "file_" + randomSourceHex(5)
	fileName := id + ".m3u"
	if err := os.WriteFile(filepath.Join(m3uDir, fileName), []byte(content), 0644); err != nil {
		return ExtraSource{}, err
	}

	cleanLabel := strings.TrimSpace(label)
	cleanLabel = strings.TrimSuffix(cleanLabel, ".m3u8")
	cleanLabel = strings.TrimSuffix(cleanLabel, ".m3u")
	cleanLabel = strings.TrimSpace(cleanLabel)
	if cleanLabel == "" {
		cleanLabel = "Local M3U"
	}
	if len(cleanLabel) > 48 {
		cleanLabel = cleanLabel[:48]
	}

	return ExtraSource{
		ID:       id,
		Name:     cleanLabel,
		Kind:     "file",
		FileName: fileName,
		Enabled:  true,
	}, nil
}

// DeleteCustomM3UFile deletes a local custom M3U file strictly inside <dataDir>/m3u/.
func DeleteCustomM3UFile(fileName string) {
	base := filepath.Base(strings.TrimSpace(fileName))
	if base == "" || base == "." || base == ".." {
		return
	}
	extraMu.RLock()
	dir := extraDir
	extraMu.RUnlock()
	if dir == "" {
		return
	}
	_ = os.Remove(filepath.Join(dir, "m3u", base))
}

// RemoveCustomSourceByID removes a custom extra source by ID, deleting its local file if applicable.
func RemoveCustomSourceByID(id string) (ExtraSourcesConfig, bool, error) {
	target := strings.TrimSpace(id)
	if target == "" {
		return GetExtraSourcesConfig(), false, nil
	}
	cfg := GetExtraSourcesConfig()
	next := make([]ExtraSource, 0, len(cfg.CustomSources))
	removed := false
	var fileToDelete string
	for _, s := range cfg.CustomSources {
		if s.ID == target {
			removed = true
			if s.Kind == "file" && s.FileName != "" {
				fileToDelete = s.FileName
			}
			continue
		}
		next = append(next, s)
	}
	if !removed {
		return cfg, false, nil
	}
	cfg.CustomSources = next
	if err := SetExtraSourcesConfig(cfg); err != nil {
		return cfg, false, err
	}
	if fileToDelete != "" {
		DeleteCustomM3UFile(fileToDelete)
	}
	return GetExtraSourcesConfig(), true, nil
}

func cloneExtraConfig(cfg ExtraSourcesConfig) ExtraSourcesConfig {
	out := ExtraSourcesConfig{
		IncludeNewChannels: cfg.IncludeNewChannels,
		EnabledBuiltins:    make([]string, len(cfg.EnabledBuiltins)),
		CustomSources:      make([]ExtraSource, len(cfg.CustomSources)),
		EnabledEPGRegions:  make([]string, len(cfg.EnabledEPGRegions)),
		CustomEPGURLs:      make([]string, len(cfg.CustomEPGURLs)),
		AutoRefreshHours:   NormalizeAutoRefreshHours(cfg.AutoRefreshHours),
		AutoHealthCheck:    cfg.AutoHealthCheck,
	}
	copy(out.EnabledBuiltins, cfg.EnabledBuiltins)
	copy(out.CustomSources, cfg.CustomSources)
	copy(out.EnabledEPGRegions, cfg.EnabledEPGRegions)
	copy(out.CustomEPGURLs, cfg.CustomEPGURLs)
	return out
}

func sanitizeExtraConfig(cfg ExtraSourcesConfig) ExtraSourcesConfig {
	validBuiltins := make(map[string]bool, len(builtinPresets)+len(iptvCountryCodes))
	for _, p := range builtinPresets {
		validBuiltins[p.ID] = true
	}
	for code := range iptvCountryCodes {
		validBuiltins[IptvCountryPresetID(code)] = true
	}

	seenBuiltin := make(map[string]bool)
	enabled := make([]string, 0, len(cfg.EnabledBuiltins))
	for _, id := range cfg.EnabledBuiltins {
		id = strings.TrimSpace(id)
		if validBuiltins[id] && !seenBuiltin[id] {
			seenBuiltin[id] = true
			enabled = append(enabled, id)
		}
	}

	seenCustom := make(map[string]bool)
	customs := make([]ExtraSource, 0, len(cfg.CustomSources))
	for i, src := range cfg.CustomSources {
		kind := strings.ToLower(strings.TrimSpace(src.Kind))
		if kind != "url" && kind != "file" {
			continue
		}
		id := safeSourceID(src.ID)
		if id == "" {
			id = fmt.Sprintf("custom_%d", i+1)
		}
		if seenCustom[id] {
			continue
		}
		name := strings.TrimSpace(src.Name)
		if kind == "url" {
			u := strings.TrimSpace(src.URL)
			if !isValidHTTPURL(u) {
				continue
			}
			if name == "" {
				name = fallbackNameFromURL(u)
			}
			src.URL = u
			src.FileName = ""
		} else {
			base := filepath.Base(strings.TrimSpace(src.FileName))
			if base == "" || base == "." || base == "/" || base == ".." {
				continue
			}
			if name == "" {
				name = strings.TrimSuffix(base, filepath.Ext(base))
			}
			src.FileName = base
			src.URL = ""
		}
		seenCustom[id] = true
		src.ID = id
		src.Name = name
		src.Kind = kind
		customs = append(customs, src)
	}

	seenEPGRegion := make(map[string]bool)
	epgRegions := make([]string, 0, len(cfg.EnabledEPGRegions))
	for _, r := range cfg.EnabledEPGRegions {
		r = strings.ToLower(strings.TrimSpace(r))
		if (r == "az" || r == "bg" || r == "cy") && !seenEPGRegion[r] {
			seenEPGRegion[r] = true
			epgRegions = append(epgRegions, r)
		}
	}

	seenEPGURL := make(map[string]bool)
	customEPG := make([]string, 0, len(cfg.CustomEPGURLs))
	for _, rawU := range cfg.CustomEPGURLs {
		u := strings.TrimSpace(rawU)
		low := strings.ToLower(u)
		if isValidHTTPURL(u) && !seenEPGURL[low] {
			seenEPGURL[low] = true
			customEPG = append(customEPG, u)
		}
	}

	return ExtraSourcesConfig{
		IncludeNewChannels: cfg.IncludeNewChannels,
		EnabledBuiltins:    enabled,
		CustomSources:      customs,
		EnabledEPGRegions:  epgRegions,
		CustomEPGURLs:      customEPG,
		AutoRefreshHours:   NormalizeAutoRefreshHours(cfg.AutoRefreshHours),
		AutoHealthCheck:    cfg.AutoHealthCheck,
	}
}

func safeSourceID(raw string) string {
	s := reSafeIDChars.ReplaceAllString(strings.TrimSpace(raw), "_")
	s = strings.Trim(s, "._-")
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

func isValidHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Host != ""
}

func fallbackNameFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "Custom M3U"
	}
	base := filepath.Base(strings.TrimRight(u.Path, "/"))
	if base != "" && base != "." && base != "/" {
		return base
	}
	if u.Host != "" {
		return u.Host
	}
	return "Custom M3U"
}

func cleanDisplayName(raw string) string {
	s := strings.TrimSpace(raw)
	s = reCircleGlyphs.ReplaceAllString(s, "")
	s = reBracketMeta.ReplaceAllString(s, "")
	s = reParenMeta.ReplaceAllString(s, "")
	s = reMultiSpace.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return strings.TrimSpace(raw)
	}
	return s
}

func normalizeExtraKey(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "tv:"), "TV:")
	s = reAtQuality.ReplaceAllString(s, "")
	s = cleanDisplayName(s)
	low := strings.ToLower(s)
	low = reCountryTLD.ReplaceAllString(low, "")
	k := CleanKey(low)
	if k == "" {
		return ""
	}
	k = StripQualitySuffix(k)
	if alias, ok := channelMatchAliases[k]; ok {
		return alias
	}
	return k
}

func channelKeys(ch Channel) []string {
	candidates := []string{
		normalizeExtraKey(ch.ID),
		normalizeExtraKey(ch.Key),
		normalizeExtraKey(ch.Name),
	}
	out := make([]string, 0, 3)
	seen := make(map[string]bool, 3)
	for _, k := range candidates {
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

func isFilteredBuiltinProxy(rawURL string) bool {
	low := strings.ToLower(strings.TrimSpace(rawURL))
	return strings.Contains(low, "vavoo.to") || strings.Contains(low, "vavoo-iptv")
}

// countryGroupLabel is how a country's channels are grouped in the catalog.
func countryGroupLabel(code string) string {
	if name, ok := iptvCountryNames[code]; ok {
		return name
	}
	return strings.ToUpper(code)
}

func isGenericGroup(g string) bool {
	low := strings.ToLower(strings.TrimSpace(g))
	return low == "" ||
		low == "diğer kanallar" ||
		low == "genel kanallar" ||
		low == "undefined" ||
		low == "general" ||
		low == "other" ||
		low == "turkey" ||
		low == "azerbaijan" ||
		low == "cyprus"
}

type parsedExtraEntry struct {
	tvgID   string
	tvgName string
	name    string
	group   string
	logo    string
	lang    string
	urls    []string
}

func parseExtraM3UEntries(content string) []parsedExtraEntry {
	lines := strings.Split(content, "\n")
	entries := make([]parsedExtraEntry, 0, 128)

	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "#EXTINF") {
			continue
		}

		group := ""
		if m := reGroupTitle.FindStringSubmatch(line); len(m) > 1 {
			group = strings.TrimSpace(m[1])
		}
		tvgID := ""
		if m := reTvgID.FindStringSubmatch(line); len(m) > 1 {
			tvgID = strings.TrimSpace(m[1])
		}
		tvgName := ""
		if m := reTvgName.FindStringSubmatch(line); len(m) > 1 {
			tvgName = strings.TrimSpace(m[1])
		}
		logo := ""
		if m := reTvgLogo.FindStringSubmatch(line); len(m) > 1 {
			logo = strings.TrimSpace(m[1])
		}
		lang := "tr"
		if m := reTvgLang.FindStringSubmatch(line); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
			lang = strings.TrimSpace(m[1])
		}

		name := ""
		if m := reExtinfName.FindStringSubmatch(line); len(m) > 1 {
			name = strings.TrimSpace(m[1])
		} else if idx := strings.LastIndex(line, ","); idx != -1 {
			name = strings.TrimSpace(line[idx+1:])
		}
		if name == "" {
			name = tvgName
		}
		if name == "" {
			continue
		}

		urls := make([]string, 0, 2)
		for j := i + 1; j < len(lines); j++ {
			u := strings.TrimSpace(lines[j])
			if u == "" || strings.HasPrefix(u, "#EXTVLCOPT") || strings.HasPrefix(u, "#EXTGRP") || strings.HasPrefix(u, "#KODIPROP") {
				continue
			}
			if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
				urls = append(urls, u)
				break
			}
			if strings.HasPrefix(u, "#EXTINF") {
				break
			}
		}

		for _, re := range []*regexp.Regexp{reTvgBackup, reTvgBackup2} {
			if m := re.FindStringSubmatch(line); len(m) > 1 {
				for _, part := range strings.Split(m[1], "|") {
					if trimmed := strings.TrimSpace(part); strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
						urls = append(urls, trimmed)
					}
				}
			}
		}
		if m := reTvgSrc.FindStringSubmatch(line); len(m) > 1 {
			parts := strings.Split(m[1], "|")
			for idx := 0; idx+1 < len(parts); idx += 2 {
				sURL := strings.TrimSpace(parts[idx+1])
				if strings.HasPrefix(sURL, "http://") || strings.HasPrefix(sURL, "https://") {
					urls = append(urls, sURL)
				}
			}
		}

		if len(urls) == 0 {
			continue
		}
		entries = append(entries, parsedExtraEntry{
			tvgID:   tvgID,
			tvgName: tvgName,
			name:    name,
			group:   group,
			logo:    logo,
			lang:    lang,
			urls:    urls,
		})
	}

	return entries
}

// MergeExtraM3U merges streams from an extra M3U playlist into a copy of base channels.
// Matching channels receive additional deduplicated NamedSources; unmatched channels are
// appended when includeNew is true.
func MergeExtraM3U(base []Channel, label, rawM3U string, includeNew bool, filterBuiltinProxies bool, countryCodes ...string) ([]Channel, int, int, int) {
	// countryCode is optional: when a playlist is one known iptv-org country we
	// can label its channels with the right language and group instead of the
	// Turkish defaults that free-to-air imports otherwise inherit.
	countryCode := ""
	if len(countryCodes) > 0 {
		countryCode = strings.ToLower(strings.TrimSpace(countryCodes[0]))
	}
	out := make([]Channel, len(base))
	for i, ch := range base {
		cp := ch
		if len(ch.Backups) > 0 {
			cp.Backups = append([]string(nil), ch.Backups...)
		}
		if len(ch.NamedSources) > 0 {
			cp.NamedSources = append([]NamedSource(nil), ch.NamedSources...)
		}
		out[i] = cp
	}

	keyToIndex := make(map[string]int, len(out)*2)
	existingIDs := make(map[string]int, len(out))
	channelURLs := make([]map[string]bool, len(out))

	for i, ch := range out {
		existingIDs[strings.ToLower(ch.ID)]++
		for _, k := range channelKeys(ch) {
			if _, exists := keyToIndex[k]; !exists {
				keyToIndex[k] = i
			}
		}
		seen := make(map[string]bool, 1+len(ch.Backups)+len(ch.NamedSources))
		if u := strings.TrimSpace(ch.StreamURL); u != "" {
			seen[u] = true
		}
		for _, b := range ch.Backups {
			if u := strings.TrimSpace(b); u != "" {
				seen[u] = true
			}
		}
		for _, ns := range ch.NamedSources {
			if u := strings.TrimSpace(ns.URL); u != "" {
				seen[u] = true
			}
		}
		channelURLs[i] = seen
	}

	entries := parseExtraM3UEntries(rawM3U)
	sourceLabel := strings.TrimSpace(label)
	if sourceLabel == "" {
		sourceLabel = "Extra M3U"
	}

	backupsAdded := 0
	channelsAdded := 0

	for _, e := range entries {
		validURLs := make([]string, 0, len(e.urls))
		for _, rawU := range e.urls {
			u := strings.TrimSpace(rawU)
			if !isValidHTTPURL(u) {
				continue
			}
			if filterBuiltinProxies && isFilteredBuiltinProxy(u) {
				continue
			}
			validURLs = append(validURLs, u)
		}
		if len(validURLs) == 0 {
			continue
		}

		// Exact normalized key lookup (no substring matching, to avoid conflating distinct channels).
		matchIdx := -1
		entryKeys := []string{
			normalizeExtraKey(e.tvgID),
			normalizeExtraKey(e.tvgName),
			normalizeExtraKey(e.name),
		}
		for _, k := range entryKeys {
			if k == "" {
				continue
			}
			if idx, ok := keyToIndex[k]; ok {
				matchIdx = idx
				break
			}
		}

		if matchIdx >= 0 {
			// Backstop for channels that come from a Bulgarian playlist with no
			// tvg-logo of its own: never leave them on the generic tile.
			if out[matchIdx].Logo == "" || out[matchIdx].Logo == DefaultLogo {
				if fill := bgChannelLogo(e.tvgID, e.tvgName, e.name); fill != "" {
					out[matchIdx].Logo = fill
				}
			}
			seen := channelURLs[matchIdx]
			for _, u := range validURLs {
				if seen[u] {
					continue
				}
				seen[u] = true
				out[matchIdx].NamedSources = append(out[matchIdx].NamedSources, NamedSource{
					Name: sourceLabel,
					URL:  u,
				})
				backupsAdded++
			}
			continue
		}

		if !includeNew {
			continue
		}

		displayName := cleanDisplayName(e.name)
		rawID := strings.TrimSpace(reAtQuality.ReplaceAllString(e.tvgID, ""))
		if rawID == "" {
			rawID = cleanDisplayName(e.tvgName)
		}
		if rawID == "" {
			rawID = displayName
		}
		chID := rawID
		if !strings.HasPrefix(strings.ToLower(chID), "tv:") {
			chID = "tv:" + chID
		}
		lowID := strings.ToLower(chID)
		if count, exists := existingIDs[lowID]; exists {
			existingIDs[lowID] = count + 1
			chID = fmt.Sprintf("%s_%d", chID, count+1)
		} else {
			existingIDs[lowID] = 1
		}

		group := strings.TrimSpace(e.group)
		cleanGroup := CleanGroupName(group)
		if isGenericGroup(group) {
			if countryCode != "" {
				group = "Uluslararası · " + countryGroupLabel(countryCode)
			} else {
				group = "Ekstra · " + sourceLabel
			}
			cleanGroup = group
		}

		logo := strings.TrimSpace(e.logo)
		if logo == "" {
			// iptv-org / Free-TV BG playlists ship no tvg-logo, so look the channel
			// up in the embedded Bulgarian logo table before giving up.
			logo = bgChannelLogo(e.tvgID, e.tvgName, rawID, displayName)
		}
		if logo == "" {
			logo = DefaultLogo
		}

		lang := e.lang
		// parseExtraM3UEntries defaults tvg-lang to "tr", and iptv-org country
		// playlists carry no tvg-lang at all, so an imported German channel would
		// otherwise be filed as Turkish. A playlist that is one country's list
		// states the language better than the absent tag does.
		if countryCode != "" {
			lang = countryCode
		}

		newCh := Channel{
			ID:         chID,
			Key:        CleanKey(strings.TrimPrefix(chID, "tv:")),
			Name:       displayName,
			Group:      group,
			CleanGroup: cleanGroup,
			Logo:       logo,
			Lang:       lang,
			StreamURL:  validURLs[0],
			IsSport:    reSportText.MatchString(group + " " + displayName + " " + chID),
		}

		seen := map[string]bool{validURLs[0]: true}
		for _, extraU := range validURLs[1:] {
			if seen[extraU] {
				continue
			}
			seen[extraU] = true
			newCh.NamedSources = append(newCh.NamedSources, NamedSource{
				Name: sourceLabel,
				URL:  extraU,
			})
			backupsAdded++
		}

		newIdx := len(out)
		out = append(out, newCh)
		channelURLs = append(channelURLs, seen)
		for _, k := range entryKeys {
			if k != "" {
				if _, exists := keyToIndex[k]; !exists {
					keyToIndex[k] = newIdx
				}
			}
		}
		channelsAdded++
	}

	return out, backupsAdded, channelsAdded, len(entries)
}

func fetchExtraSourceContent(ctx context.Context, src ExtraSource, dataDir string, forceRefresh bool) (string, bool, error) {
	if src.Kind == "scrape" && isBGScrapeSource(src.ID) {
		content, err := discoverBGScrapeSource(ctx, src.ID, &http.Client{Timeout: bgTVFetchTimeout})
		return content, false, err
	}
	if src.Kind == "file" {
		if dataDir == "" {
			return "", false, fmt.Errorf("data directory unavailable")
		}
		base := filepath.Base(strings.TrimSpace(src.FileName))
		fullPath := filepath.Join(dataDir, "m3u", base)
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			return "", false, err
		}
		return string(raw), false, nil
	}

	cachePath := ""
	if dataDir != "" {
		cachePath = filepath.Join(dataDir, "m3u_cache", safeSourceID(src.ID)+".m3u")
		if !forceRefresh {
			if info, err := os.Stat(cachePath); err == nil && time.Since(info.ModTime()) < extraCacheTTL {
				if raw, err := os.ReadFile(cachePath); err == nil && strings.Contains(string(raw), "#EXTINF") {
					return string(raw), true, nil
				}
			}
		}
	}

	timeout := 6 * time.Second
	if forceRefresh {
		timeout = 10 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, src.URL, nil)
	if err != nil {
		return readCachedFallback(cachePath, err)
	}
	req.Header.Set("User-Agent", DefaultUserAgent)

	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return readCachedFallback(cachePath, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return readCachedFallback(cachePath, fmt.Errorf("HTTP %d", resp.StatusCode))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxExtraM3UBytes))
	if err != nil {
		return readCachedFallback(cachePath, err)
	}
	txt := string(body)
	if !strings.Contains(txt, "#EXTINF") {
		return readCachedFallback(cachePath, fmt.Errorf("playlist has no #EXTINF entries"))
	}

	if cachePath != "" {
		_ = os.MkdirAll(filepath.Dir(cachePath), 0755)
		_ = os.WriteFile(cachePath, body, 0644)
	}
	return txt, false, nil
}

func readCachedFallback(cachePath string, origErr error) (string, bool, error) {
	if cachePath != "" {
		if raw, err := os.ReadFile(cachePath); err == nil && strings.Contains(string(raw), "#EXTINF") {
			return string(raw), true, nil
		}
	}
	return "", false, origErr
}

func mergeConfiguredExtraSources(ctx context.Context, base []Channel, forceRefresh bool) ([]Channel, CatalogStats) {
	extraMu.RLock()
	cfg := cloneExtraConfig(extraCfg)
	dir := extraDir
	extraMu.RUnlock()

	enabledBuiltinSet := make(map[string]bool, len(cfg.EnabledBuiltins))
	for _, id := range cfg.EnabledBuiltins {
		enabledBuiltinSet[id] = true
	}

	ordered := make([]ExtraSource, 0, len(builtinPresets)+len(cfg.EnabledBuiltins)+len(cfg.CustomSources))
	for _, p := range builtinPresets {
		cp := p
		cp.Enabled = enabledBuiltinSet[p.ID]
		ordered = append(ordered, cp)
	}
	// Enabled iptv-org country presets, in the order they were enabled. Only the
	// ones the engine knows about can appear here: sanitizeExtraConfig dropped
	// the rest.
	var countrySrcs []ExtraSource
	for _, id := range cfg.EnabledBuiltins {
		if isIptvCountryPreset(id) {
			countrySrcs = append(countrySrcs, IptvCountrySource(id))
		}
	}
	ordered = append(ordered, countrySrcs...)
	ordered = append(ordered, cfg.CustomSources...)

	type fetchedPayload struct {
		content   string
		fromCache bool
		err       error
	}
	payloads := make([]fetchedPayload, len(ordered))

	var wg sync.WaitGroup
	for i, src := range ordered {
		if !src.Enabled {
			continue
		}
		wg.Add(1)
		go func(idx int, s ExtraSource) {
			defer wg.Done()
			content, fromCache, err := fetchExtraSourceContent(ctx, s, dir, forceRefresh)
			payloads[idx] = fetchedPayload{
				content:   content,
				fromCache: fromCache,
				err:       err,
			}
		}(i, src)
	}
	wg.Wait()

	merged := base
	stats := CatalogStats{
		BaseChannels:       len(base),
		IncludeNewChannels: cfg.IncludeNewChannels,
		Sources:            make([]SourceMergeResult, 0, len(ordered)),
	}
	nowUnix := time.Now().Unix()

	for i, src := range ordered {
		res := SourceMergeResult{
			ID:      src.ID,
			Name:    src.Name,
			Kind:    src.Kind,
			Enabled: src.Enabled,
		}
		if !src.Enabled {
			stats.Sources = append(stats.Sources, res)
			continue
		}
		stats.ActiveSources++
		p := payloads[i]
		res.FromCache = p.fromCache
		if p.err != nil {
			res.Error = p.err.Error()
			log.Printf("[LIVE] Extra source %q failed: %v", src.Name, p.err)
			stats.Sources = append(stats.Sources, res)
			continue
		}

		// A country preset is one iptv-org country playlist, so the merge knows
		// which language and group its channels belong to.
		next, bakAdded, chAdded, totalEntries := MergeExtraM3U(
			merged,
			src.Name,
			p.content,
			cfg.IncludeNewChannels,
			src.Kind == "builtin",
			iptvCountryCodeOf(src.ID),
		)
		merged = next
		res.BackupsAdded = bakAdded
		res.ChannelsAdded = chAdded
		res.TotalEntries = totalEntries
		res.UpdatedAt = nowUnix
		stats.ExtraBackups += bakAdded
		stats.ExtraChannels += chAdded
		stats.Sources = append(stats.Sources, res)
	}

	stats.TotalChannels = len(merged)
	if stats.ExtraBackups > 0 || stats.ExtraChannels > 0 {
		log.Printf("[LIVE] Merged %d extra source(s): +%d backup streams, +%d channels (total: %d)",
			stats.ActiveSources, stats.ExtraBackups, stats.ExtraChannels, stats.TotalChannels)
	}

	extraMu.Lock()
	lastStats = stats
	extraMu.Unlock()

	return merged, stats
}
