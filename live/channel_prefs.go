package live

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	channelPrefsFileName = "channel_prefs.json"
	maxChannelPrefsCount = 5000
	FavoriteGroupLabel   = "★ Favoriler"
)

// ChannelPref stores per-channel user overrides (hide, favorite, custom display name & group).
type ChannelPref struct {
	Hidden      bool   `json:"hidden,omitempty"`
	Favorite    bool   `json:"favorite,omitempty"`
	CustomName  string `json:"custom_name,omitempty"`
	CustomGroup string `json:"custom_group,omitempty"`
	// PreferredSource pins one of the channel's stream URLs as the one /live/stream
	// hands out. Empty means "let the resolver decide" (the order the catalog
	// gives, then the liveness probe).
	PreferredSource string `json:"preferred_source,omitempty"`
}

func (p ChannelPref) isEmpty() bool {
	return !p.Hidden && !p.Favorite && p.CustomName == "" && p.CustomGroup == "" && p.PreferredSource == ""
}

func sanitizeChannelPref(p ChannelPref) ChannelPref {
	p.CustomName = strings.TrimSpace(p.CustomName)
	p.CustomGroup = strings.TrimSpace(p.CustomGroup)
	// Only ever store an absolute stream URL: this value is used to pick a stream,
	// so anything else (a path, a scheme we do not fetch) is dropped rather than
	// carried around.
	if u := strings.TrimSpace(p.PreferredSource); u != "" && isValidHTTPURL(u) {
		p.PreferredSource = u
	} else {
		p.PreferredSource = ""
	}
	if len([]rune(p.CustomName)) > 80 {
		p.CustomName = string([]rune(p.CustomName)[:80])
	}
	if len([]rune(p.CustomGroup)) > 60 {
		p.CustomGroup = string([]rune(p.CustomGroup)[:60])
	}
	return p
}

// ChannelPrefsSummary reports aggregate counts of active channel overrides.
type ChannelPrefsSummary struct {
	TotalOverrides int `json:"total_overrides"`
	HiddenCount    int `json:"hidden_count"`
	FavoriteCount  int `json:"favorite_count"`
	RenamedCount   int `json:"renamed_count"`
	RegroupedCount int `json:"regrouped_count"`
	PinnedCount    int `json:"pinned_count"`
}

var (
	prefsMu   sync.RWMutex
	prefsDir  string
	prefsData = make(map[string]ChannelPref)
)

func loadChannelPrefsFromDisk(dir string) {
	clean := strings.TrimSpace(dir)
	if clean == "" {
		return
	}
	path := filepath.Join(clean, channelPrefsFileName)
	loaded := make(map[string]ChannelPref)
	if raw, err := os.ReadFile(path); err == nil && len(raw) > 1 {
		var parsed map[string]ChannelPref
		if json.Unmarshal(raw, &parsed) == nil {
			for id, pref := range parsed {
				k := strings.TrimSpace(id)
				if k == "" {
					continue
				}
				sp := sanitizeChannelPref(pref)
				if !sp.isEmpty() {
					loaded[k] = sp
				}
				if len(loaded) >= maxChannelPrefsCount {
					break
				}
			}
		}
	}
	prefsMu.Lock()
	prefsDir = clean
	prefsData = loaded
	prefsMu.Unlock()
}

func saveChannelPrefsLocked() error {
	if prefsDir == "" {
		return nil
	}
	if err := os.MkdirAll(prefsDir, 0755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(prefsData, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(prefsDir, channelPrefsFileName)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

func resetChannelPrefsForTest() {
	prefsMu.Lock()
	prefsDir = ""
	prefsData = make(map[string]ChannelPref)
	prefsMu.Unlock()
}

// GetChannelPrefs returns a copy of all active channel preference overrides.
func GetChannelPrefs() map[string]ChannelPref {
	prefsMu.RLock()
	defer prefsMu.RUnlock()
	out := make(map[string]ChannelPref, len(prefsData))
	for k, v := range prefsData {
		out[k] = v
	}
	return out
}

// GetChannelPrefsSummary returns counts of hidden, favorite, renamed, and regrouped channels.
func GetChannelPrefsSummary() ChannelPrefsSummary {
	prefsMu.RLock()
	defer prefsMu.RUnlock()
	var s ChannelPrefsSummary
	s.TotalOverrides = len(prefsData)
	for _, p := range prefsData {
		if p.Hidden {
			s.HiddenCount++
		}
		if p.Favorite {
			s.FavoriteCount++
		}
		if p.CustomName != "" {
			s.RenamedCount++
		}
		if p.CustomGroup != "" {
			s.RegroupedCount++
		}
		if p.PreferredSource != "" {
			s.PinnedCount++
		}
	}
	return s
}

// SetChannelPrefs replaces all stored channel preference overrides and persists to disk.
func SetChannelPrefs(next map[string]ChannelPref) error {
	cleaned := make(map[string]ChannelPref, len(next))
	keys := make([]string, 0, len(next))
	for k := range next {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ck := strings.TrimSpace(k)
		if ck == "" {
			continue
		}
		sp := sanitizeChannelPref(next[k])
		if !sp.isEmpty() {
			cleaned[ck] = sp
		}
		if len(cleaned) >= maxChannelPrefsCount {
			break
		}
	}

	prefsMu.Lock()
	prefsData = cleaned
	err := saveChannelPrefsLocked()
	prefsMu.Unlock()
	return err
}

// UpdateChannelPref sets or removes (when empty) the override for a single channel ID.
func UpdateChannelPref(channelID string, pref ChannelPref) (ChannelPref, error) {
	id := strings.TrimSpace(channelID)
	sp := sanitizeChannelPref(pref)
	if id == "" {
		return sp, nil
	}
	prefsMu.Lock()
	changed := true
	if sp.isEmpty() {
		delete(prefsData, id)
	} else {
		if _, exists := prefsData[id]; !exists && len(prefsData) >= maxChannelPrefsCount {
			prefsMu.Unlock()
			return sp, nil
		}
		changed = prefsData[id] != sp
		prefsData[id] = sp
	}
	err := saveChannelPrefsLocked()
	prefsMu.Unlock()
	if changed {
		// The resolved stream is cached for a short while; a change to which URL a
		// channel should play has to take effect now, not when the entry expires.
		bumpLiveCacheEpoch()
	}
	return sp, err
}

// DeleteChannelPref resets all overrides for a single channel ID.
func DeleteChannelPref(channelID string) error {
	id := strings.TrimSpace(channelID)
	if id == "" {
		return nil
	}
	prefsMu.Lock()
	delete(prefsData, id)
	err := saveChannelPrefsLocked()
	prefsMu.Unlock()
	return err
}

// ApplyBulkChannelPrefAction applies a bulk hiding/reset action ("hide_geo", "hide_dead", "unhide_all", "reset_all").
// Returns the number of channels affected.
func ApplyBulkChannelPrefAction(channels []Channel, action string) (int, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	healthMap := BuildChannelHealthMap(channels)

	prefsMu.Lock()
	affected := 0
	switch act {
	case "reset_all":
		affected = len(prefsData)
		prefsData = make(map[string]ChannelPref)
	case "unhide_all":
		for id, p := range prefsData {
			if p.Hidden {
				p.Hidden = false
				if p.isEmpty() {
					delete(prefsData, id)
				} else {
					prefsData[id] = p
				}
				affected++
			}
		}
	case "hide_geo":
		for _, ch := range channels {
			low := strings.ToLower(ch.Name)
			isGeoName := strings.Contains(low, "[geo-blocked]") || strings.Contains(low, "(geo-blocked)") || strings.Contains(low, "[geo]") || strings.Contains(ch.Name, "Ⓖ")
			isGeoHealth := healthMap[ch.ID].Status == HealthStatusGeo
			if !isGeoName && !isGeoHealth {
				continue
			}
			p := prefsData[ch.ID]
			if !p.Hidden {
				if _, exists := prefsData[ch.ID]; !exists && len(prefsData) >= maxChannelPrefsCount {
					break
				}
				p.Hidden = true
				prefsData[ch.ID] = p
				affected++
			}
		}
	case "hide_dead":
		for _, ch := range channels {
			if healthMap[ch.ID].Status != HealthStatusDead {
				continue
			}
			p := prefsData[ch.ID]
			if !p.Hidden {
				if _, exists := prefsData[ch.ID]; !exists && len(prefsData) >= maxChannelPrefsCount {
					break
				}
				p.Hidden = true
				prefsData[ch.ID] = p
				affected++
			}
		}
	default:
		prefsMu.Unlock()
		return 0, nil
	}
	err := saveChannelPrefsLocked()
	prefsMu.Unlock()
	return affected, err
}

// ApplyChannelPrefs merges stored user overrides onto a channel slice and stably orders favorites first.
func ApplyChannelPrefs(channels []Channel, includeHidden bool) []Channel {
	prefsMu.RLock()
	hasPrefs := len(prefsData) > 0
	if !hasPrefs {
		prefsMu.RUnlock()
		out := make([]Channel, len(channels))
		copy(out, channels)
		return out
	}
	snap := make(map[string]ChannelPref, len(prefsData))
	for k, v := range prefsData {
		snap[k] = v
	}
	prefsMu.RUnlock()

	favs := make([]Channel, 0, 16)
	rest := make([]Channel, 0, len(channels))
	for _, ch := range channels {
		p, ok := snap[ch.ID]
		if ok {
			if p.Hidden && !includeHidden {
				continue
			}
			ch.Hidden = p.Hidden
			ch.Favorite = p.Favorite
			if p.CustomName != "" {
				ch.OriginalName = ch.Name
				ch.Name = p.CustomName
				ch.CustomName = p.CustomName
			}
			if p.CustomGroup != "" {
				ch.OriginalGroup = ch.CleanGroup
				ch.Group = p.CustomGroup
				ch.CleanGroup = p.CustomGroup
				ch.CustomGroup = p.CustomGroup
			}
			ch.PreferredSource = p.PreferredSource
		}
		if ch.Favorite {
			favs = append(favs, ch)
		} else {
			rest = append(rest, ch)
		}
	}
	return append(favs, rest...)
}

// GetVisibleChannels returns non-hidden live TV channels with rename/group overrides applied and favorites first.
func GetVisibleChannels(ctx context.Context) []Channel {
	return ApplyChannelPrefs(GetChannels(ctx), false)
}

// SourceChoice is one of a channel's stream URLs as offered to a player.
type SourceChoice struct {
	Label string `json:"label"`
	URL   string `json:"url"`
	// Pinned marks the URL the user chose for this channel.
	Pinned bool `json:"pinned"`
}

// ChannelSourceChoices lists every stream URL a channel carries, de-duplicated and
// with the pinned one first. It is what the playlist's "one entry per source" mode
// and the app's source picker are built from, so both show the same order.
func ChannelSourceChoices(ch Channel) []SourceChoice {
	out := make([]SourceChoice, 0, 1+len(ch.Backups)+len(ch.NamedSources))
	seen := make(map[string]bool, 1+len(ch.Backups)+len(ch.NamedSources))
	add := func(label, rawURL string) {
		u := strings.TrimSpace(rawURL)
		if u == "" || seen[u] {
			return
		}
		seen[u] = true
		out = append(out, SourceChoice{Label: label, URL: u, Pinned: u == ch.PreferredSource})
	}
	pinned := strings.TrimSpace(ch.PreferredSource)
	if pinned != "" {
		add("Seçili", pinned)
	}
	add("Ana Kaynak", ch.StreamURL)
	for i, b := range ch.Backups {
		label := "Yedek"
		if len(ch.Backups) > 1 {
			label = fmt.Sprintf("Yedek %d", i+1)
		}
		add(label, b)
	}
	for _, ns := range ch.NamedSources {
		add(strings.TrimSpace(ns.Name), ns.URL)
	}
	return out
}
