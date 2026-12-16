package live

import (
	"context"
	_ "embed"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"anthology-dav/config"
)

//go:embed canli_fallback.m3u
var embeddedCanliM3U string

const (
	DefaultM3URemote = "https://raw.githubusercontent.com/falsisdev/anthology/main/providers/M3U/Liste/canli.m3u"
	DefaultLogo      = "https://raw.githubusercontent.com/falsisdev/anthology/main/assets/canli/default_tv.png"
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML like Gecko) Chrome/124.0.0.0 Safari/537.36"
	catalogTTL       = 5 * time.Minute
)

// NamedSource represents a named alternative stream from tvg-src="Name|URL|...".
type NamedSource struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Channel represents a parsed Live TV channel from Anthology's canli.m3u.
type Channel struct {
	ID            string        `json:"id"`
	Key           string        `json:"key"`
	Name          string        `json:"name"`
	Group         string        `json:"group"`
	CleanGroup    string        `json:"clean_group"`
	Logo          string        `json:"logo"`
	Lang          string        `json:"lang"`
	StreamURL     string        `json:"stream_url,omitempty"`
	Backups       []string      `json:"backups,omitempty"`
	NamedSources  []NamedSource `json:"named_sources,omitempty"`
	IsSport       bool          `json:"is_sport"`
	HasKool       bool          `json:"has_kool"`
	OriginalName  string        `json:"original_name,omitempty"`
	OriginalGroup string        `json:"original_group,omitempty"`
	Hidden        bool          `json:"hidden,omitempty"`
	Favorite      bool          `json:"favorite,omitempty"`
	CustomName    string        `json:"custom_name,omitempty"`
	CustomGroup   string        `json:"custom_group,omitempty"`
	// PreferredSource is the user's pinned stream for this channel (set through a
	// ChannelPref, applied in ApplyChannelPrefs). Empty means unpinned.
	PreferredSource string `json:"preferred_source,omitempty"`
}

var (
	reGroupTitle = regexp.MustCompile(`(?i)group-title="([^"]+)"`)
	reTvgID      = regexp.MustCompile(`(?i)tvg-id="([^"]+)"`)
	reTvgName    = regexp.MustCompile(`(?i)tvg-name="([^"]+)"`)
	reTvgLogo    = regexp.MustCompile(`(?i)tvg-logo="([^"]+)"`)
	reTvgLang    = regexp.MustCompile(`(?i)tvg-lang="([^"]+)"`)
	reTvgBackup  = regexp.MustCompile(`(?i)tvg-backup="([^"]+)"`)
	reTvgBackup2 = regexp.MustCompile(`(?i)tvg-backup2="([^"]+)"`)
	reTvgSrc     = regexp.MustCompile(`(?i)tvg-src="([^"]+)"`)
	reExtinfName = regexp.MustCompile(`"\s*,\s*(.+)$`)
	reSportText  = regexp.MustCompile(`(?i)bein|sport|tivibu|trt\s*spor|a\s*spor|eurosport|nba|f1|exxen|tabii\s*spor|smart\s*spor|spor\s*kanallar|cbc\s*sport|idman|s\s*sport`)
	reQualSuffix = regexp.MustCompile(`(?:fhd|uhd|4k|hd|sd|tr)$`)
	reNonAlnum   = regexp.MustCompile(`[^a-z0-9]`)
)

// CleanKey normalizes a channel ID or name for fuzzy/canonical lookup.
func CleanKey(s string) string {
	s = strings.ReplaceAll(s, "İ", "I")
	s = strings.ReplaceAll(s, "ı", "i")
	s = strings.ReplaceAll(s, "Ş", "s")
	s = strings.ReplaceAll(s, "ş", "s")
	s = strings.ReplaceAll(s, "Ğ", "g")
	s = strings.ReplaceAll(s, "ğ", "g")
	s = strings.ReplaceAll(s, "Ü", "u")
	s = strings.ReplaceAll(s, "ü", "u")
	s = strings.ReplaceAll(s, "Ö", "o")
	s = strings.ReplaceAll(s, "ö", "o")
	s = strings.ReplaceAll(s, "Ç", "c")
	s = strings.ReplaceAll(s, "ç", "c")
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, ".tr")
	return reNonAlnum.ReplaceAllString(s, "")
}

// StripQualitySuffix strips trailing quality/country tokens like fhd/uhd/4k/hd/sd/tr.
func StripQualitySuffix(k string) string {
	stripped := reQualSuffix.ReplaceAllString(k, "")
	if stripped == "" {
		return k
	}
	return stripped
}

// CleanGroupName converts group-title (e.g. "🇹🇷 ULUSAL KANALLAR") into a clean folder-safe display label.
func CleanGroupName(group string) string {
	g := strings.TrimSpace(group)
	if g == "" {
		return "Genel Kanallar"
	}
	// Strip leading regional indicator emojis / non-ASCII symbols before the first ASCII/Turkish letter or digit.
	runes := []rune(g)
	start := 0
	for start < len(runes) {
		r := runes[start]
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || strings.ContainsRune("ÇĞİÖŞÜçğıöşü", r) {
			break
		}
		start++
	}
	cleaned := strings.TrimSpace(string(runes[start:]))
	if cleaned == "" {
		return "Genel Kanallar"
	}
	return cleaned
}

func isKoolPlaceholder(u string) bool {
	low := strings.ToLower(u)
	return strings.Contains(low, "kool.ws/live/play/") || (strings.Contains(low, "/live/") && strings.Contains(low, "anthology-live"))
}

// ParseM3U parses an Anthology canli.m3u string into structured Channel entries.
func ParseM3U(content string) []Channel {
	lines := strings.Split(content, "\n")
	channels := make([]Channel, 0, 400)
	seenIDs := make(map[string]int)

	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "#EXTINF") {
			continue
		}

		group := "Diğer Kanallar"
		if m := reGroupTitle.FindStringSubmatch(line); len(m) > 1 {
			group = strings.TrimSpace(m[1])
		}

		channelName := ""
		if m := reExtinfName.FindStringSubmatch(line); len(m) > 1 {
			channelName = strings.TrimSpace(m[1])
		} else if idx := strings.LastIndex(line, ","); idx != -1 {
			channelName = strings.TrimSpace(line[idx+1:])
		}
		if channelName == "" {
			continue
		}

		rawID := ""
		if m := reTvgID.FindStringSubmatch(line); len(m) > 1 {
			rawID = strings.TrimSpace(m[1])
		} else if m := reTvgName.FindStringSubmatch(line); len(m) > 1 {
			rawID = strings.TrimSpace(m[1])
		} else {
			rawID = channelName
		}

		channelID := rawID
		if !strings.HasPrefix(strings.ToLower(channelID), "tv:") {
			channelID = "tv:" + channelID
		}
		// Ensure uniqueness if duplicate tvg-ids exist in M3U
		if count, exists := seenIDs[strings.ToLower(channelID)]; exists {
			seenIDs[strings.ToLower(channelID)] = count + 1
			channelID = channelID + "_" + string(rune('a'+count))
		} else {
			seenIDs[strings.ToLower(channelID)] = 1
		}

		logo := DefaultLogo
		if m := reTvgLogo.FindStringSubmatch(line); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
			logo = strings.TrimSpace(m[1])
		}

		lang := "tr"
		if m := reTvgLang.FindStringSubmatch(line); len(m) > 1 && strings.TrimSpace(m[1]) != "" {
			lang = strings.TrimSpace(m[1])
		}

		streamURL := ""
		for j := i + 1; j < len(lines); j++ {
			u := strings.TrimSpace(lines[j])
			if u == "" || strings.HasPrefix(u, "#EXTVLCOPT") {
				continue
			}
			if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
				streamURL = u
				break
			}
			if strings.HasPrefix(u, "#EXTINF") {
				break
			}
		}

		var backups []string
		for _, re := range []*regexp.Regexp{reTvgBackup, reTvgBackup2} {
			if m := re.FindStringSubmatch(line); len(m) > 1 {
				for _, part := range strings.Split(m[1], "|") {
					if trimmed := strings.TrimSpace(part); trimmed != "" {
						backups = append(backups, trimmed)
					}
				}
			}
		}

		var namedSrcs []NamedSource
		if m := reTvgSrc.FindStringSubmatch(line); len(m) > 1 {
			parts := strings.Split(m[1], "|")
			for idx := 0; idx+1 < len(parts); idx += 2 {
				sName := strings.TrimSpace(parts[idx])
				sURL := strings.TrimSpace(parts[idx+1])
				if sName != "" && sURL != "" {
					namedSrcs = append(namedSrcs, NamedSource{Name: sName, URL: sURL})
				}
			}
		}

		koolKey := GetKoolKeyByURLOrID(streamURL)
		if koolKey == "" {
			canonical := ExtractCanonicalKey(channelID)
			if HasKoolKey(canonical) {
				koolKey = canonical
			} else {
				nameKey := ExtractCanonicalKey(channelName)
				if HasKoolKey(nameKey) {
					koolKey = nameKey
				}
			}
		}

		isSport := reSportText.MatchString(group+" "+channelName+" "+channelID) || FindSportChannelMapping(channelID) != nil || FindSportChannelMapping(channelName) != nil

		channels = append(channels, Channel{
			ID:           channelID,
			Key:          CleanKey(strings.TrimPrefix(channelID, "tv:")),
			Name:         channelName,
			Group:        group,
			CleanGroup:   CleanGroupName(group),
			Logo:         logo,
			Lang:         lang,
			StreamURL:    streamURL,
			Backups:      backups,
			NamedSources: namedSrcs,
			IsSport:      isSport,
			HasKool:      koolKey != "" || isKoolPlaceholder(streamURL),
		})
	}

	return channels
}

type catalogCache struct {
	mu       sync.RWMutex
	channels []Channel
	fetched  time.Time
}

var globalCatalog = &catalogCache{}

// InvalidateCatalogCache clears the cached live TV channel catalog and bumps the stream-resolver cache epoch.
func InvalidateCatalogCache() {
	globalCatalog.mu.Lock()
	globalCatalog.channels = nil
	globalCatalog.fetched = time.Time{}
	globalCatalog.mu.Unlock()
	bumpLiveCacheEpoch()
}

// GetChannels returns all Live TV channels from Anthology's canli.m3u merged with configured extra M3U sources.
func GetChannels(ctx context.Context) []Channel {
	channels, _ := getChannelsInternal(ctx, false)
	return channels
}

// ReloadChannels forces a fresh reload of the base catalog and all enabled extra M3U sources.
func ReloadChannels(ctx context.Context) ([]Channel, CatalogStats) {
	bumpLiveCacheEpoch()
	return getChannelsInternal(ctx, true)
}

func getChannelsInternal(ctx context.Context, forceRefresh bool) ([]Channel, CatalogStats) {
	if !forceRefresh {
		globalCatalog.mu.RLock()
		if len(globalCatalog.channels) > 0 && time.Since(globalCatalog.fetched) < catalogTTL {
			out := make([]Channel, len(globalCatalog.channels))
			copy(out, globalCatalog.channels)
			globalCatalog.mu.RUnlock()
			return out, GetCatalogStats()
		}
		globalCatalog.mu.RUnlock()
	}

	globalCatalog.mu.Lock()
	defer globalCatalog.mu.Unlock()

	if !forceRefresh && len(globalCatalog.channels) > 0 && time.Since(globalCatalog.fetched) < catalogTTL {
		out := make([]Channel, len(globalCatalog.channels))
		copy(out, globalCatalog.channels)
		return out, GetCatalogStats()
	}

	var rawM3U string

	// 1. Check local anthology clone if present
	if anthDir := config.GetAnthologyDir(); anthDir != "" {
		localPath := filepath.Join(anthDir, "providers", "M3U", "Liste", "canli.m3u")
		if b, err := os.ReadFile(localPath); err == nil && strings.Contains(string(b), "#EXTINF") {
			rawM3U = string(b)
		}
	}

	// 2. Fetch remote M3U from config.json (urls.live.m3u_remote)
	if rawM3U == "" {
		remoteURL := config.RemoteString("urls.live.m3u_remote", DefaultM3URemote)
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, remoteURL, nil)
		if err == nil {
			req.Header.Set("User-Agent", DefaultUserAgent)
			client := &http.Client{Timeout: 10 * time.Second}
			if resp, err := client.Do(req); err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					if b, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024)); err == nil {
						if txt := string(b); strings.Contains(txt, "#EXTINF") {
							rawM3U = txt
						}
					}
				}
			}
		}
	}

	// 3. Fallback to embedded snapshot
	if rawM3U == "" {
		rawM3U = embeddedCanliM3U
	}

	parsed := ParseM3U(rawM3U)
	merged, stats := mergeConfiguredExtraSources(ctx, parsed, forceRefresh)
	if len(merged) > 0 {
		globalCatalog.channels = merged
		globalCatalog.fetched = time.Now()
	}

	out := make([]Channel, len(globalCatalog.channels))
	copy(out, globalCatalog.channels)
	return out, stats
}

// FindChannel finds a channel by ID (e.g. "tv:TRT1.tr"), CleanKey, or name.
func FindChannel(ctx context.Context, targetID string) *Channel {
	raw := strings.TrimSpace(targetID)
	if raw == "" {
		return nil
	}
	// Apply the user's overrides here, not just in the playlist path: this is what
	// /live/stream, /live/sources and ClientsTab resolve through, and the pinned
	// source lives in a pref. Without this a pin was silently ignored.
	channels := ApplyChannelPrefs(GetChannels(ctx), true)
	searchKey := CleanKey(strings.TrimPrefix(strings.TrimPrefix(raw, "tv:"), "TV:"))
	searchBare := StripQualitySuffix(searchKey)

	// 1. Exact ID or normalized key match
	for i := range channels {
		ch := &channels[i]
		cID := CleanKey(strings.TrimPrefix(strings.TrimPrefix(ch.ID, "tv:"), "TV:"))
		cName := CleanKey(ch.Name)
		cIDBare := StripQualitySuffix(cID)
		cNameBare := StripQualitySuffix(cName)
		if strings.EqualFold(ch.ID, raw) ||
			cID == searchKey ||
			cName == searchKey ||
			(searchBare != "" && (cIDBare == searchBare || cNameBare == searchBare)) {
			copyCh := *ch
			return &copyCh
		}
	}

	// 2. Substring match for keys >= 4 chars
	if len(searchBare) >= 4 {
		for i := range channels {
			ch := &channels[i]
			cID := StripQualitySuffix(CleanKey(strings.TrimPrefix(strings.TrimPrefix(ch.ID, "tv:"), "TV:")))
			cName := StripQualitySuffix(CleanKey(ch.Name))
			if (len(cName) >= 4 && (strings.Contains(cName, searchBare) || strings.Contains(searchBare, cName))) ||
				(len(cID) >= 4 && (strings.Contains(cID, searchBare) || strings.Contains(searchBare, cID))) {
				copyCh := *ch
				return &copyCh
			}
		}
	}

	return nil
}
