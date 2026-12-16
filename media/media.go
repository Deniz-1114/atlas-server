// Package media provides a lightweight local audio/video file server and internet radio catalog.
package media

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// MaxUploadBytes caps a single local media file upload via HTTP (512 MB).
	MaxUploadBytes int64 = 512 * 1024 * 1024
	maxScanFiles         = 4000
	maxScanDepth         = 6
	radioFileName        = "radio_stations.json"
)

// Item represents an indexed local audio or video file.
type Item struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"` // "audio" or "video"
	SizeBytes int64  `json:"size_bytes"`
	Mime      string `json:"mime"`
	ModTime   int64  `json:"mod_time"`
	Folder    string `json:"folder"` // relative folder or "extra"
	Deletable bool   `json:"deletable"`
	URL       string `json:"url,omitempty"`
	fullPath  string
}

// RadioStation represents a directory (Radio Browser) or user-added internet
// radio stream. Directory stations carry the extra metadata the directory
// exposes so the Android and Web UIs can show bitrate/codec/votes.
type RadioStation struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Genre    string `json:"genre"`
	Country  string `json:"country"`
	URL      string `json:"url"`
	Logo     string `json:"logo,omitempty"`
	Builtin  bool   `json:"builtin"`
	Enabled  bool   `json:"enabled"`
	UUID     string `json:"stationuuid,omitempty"`
	Homepage string `json:"homepage,omitempty"`
	Codec    string `json:"codec,omitempty"`
	Bitrate  int    `json:"bitrate,omitempty"`
	Votes    int    `json:"votes,omitempty"`
}

type radioDiskState struct {
	DisabledBuiltins []string       `json:"disabled_builtins,omitempty"`
	CustomStations   []RadioStation `json:"custom_stations,omitempty"`
}

type mediaExtInfo struct {
	kind string
	mime string
}

var allowedExtensions = map[string]mediaExtInfo{
	".mp3":  {kind: "audio", mime: "audio/mpeg"},
	".flac": {kind: "audio", mime: "audio/flac"},
	".m4a":  {kind: "audio", mime: "audio/mp4"},
	".aac":  {kind: "audio", mime: "audio/aac"},
	".ogg":  {kind: "audio", mime: "audio/ogg"},
	".opus": {kind: "audio", mime: "audio/opus"},
	".wav":  {kind: "audio", mime: "audio/wav"},
	".weba": {kind: "audio", mime: "audio/webm"},
	".mp4":  {kind: "video", mime: "video/mp4"},
	".m4v":  {kind: "video", mime: "video/mp4"},
	".mkv":  {kind: "video", mime: "video/x-matroska"},
	".webm": {kind: "video", mime: "video/webm"},
	".mov":  {kind: "video", mime: "video/quicktime"},
	".avi":  {kind: "video", mime: "video/x-msvideo"},
	".ts":   {kind: "video", mime: "video/mp2t"},
}


var (
	stateMu       sync.RWMutex
	dataDirPath   string
	extraMediaDir string
	radioState    radioDiskState
	radioLoaded   bool
)

// SetDataDir sets the server persistent data directory (hosting media/, the
// radio directory cache and radio_stations.json).
func SetDataDir(dir string) {
	clean := strings.TrimSpace(dir)
	stateMu.Lock()
	dataDirPath = clean
	radioLoaded = false
	radioState = radioDiskState{}
	stateMu.Unlock()
	// Always drop the cached radio directory: it was read for whichever data dir
	// was configured before this call (possibly none, e.g. right after the AAR
	// forks its process), and it is cheap to re-read from disk.
	ReloadRadioCatalog()
}

// SetExtraMediaDir configures an optional additional read-only folder to index (e.g. USB/Music on TV boxes).
func SetExtraMediaDir(dir string) {
	stateMu.Lock()
	extraMediaDir = strings.TrimSpace(dir)
	stateMu.Unlock()
}

// GetExtraMediaDir returns the configured extra local media directory.
func GetExtraMediaDir() string {
	stateMu.RLock()
	defer stateMu.RUnlock()
	return extraMediaDir
}

// ManagedMediaDir returns <dataDir>/media where imported/uploaded local media files are stored.
func ManagedMediaDir() string {
	stateMu.RLock()
	dir := dataDirPath
	stateMu.RUnlock()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "media")
}

// IsSupportedExtension returns (kind, mime, ok) for a filename or extension.
func IsSupportedExtension(filename string) (string, string, bool) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	info, ok := allowedExtensions[ext]
	return info.kind, info.mime, ok
}

// SanitizeMediaFilename strips path components, control chars, and traversal tokens from an upload filename.
func SanitizeMediaFilename(raw string) (string, error) {
	name := strings.ReplaceAll(raw, "\\", "/")
	name = filepath.Base(strings.TrimSpace(name))
	if name == "" || name == "." || name == ".." || strings.Contains(name, "..") {
		return "", fmt.Errorf("invalid media filename: %q", raw)
	}
	var b strings.Builder
	for _, r := range name {
		if r < 32 || r == 127 || r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' {
			b.WriteRune('_')
		} else {
			b.WriteRune(r)
		}
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "", fmt.Errorf("invalid media filename: %q", raw)
	}
	if _, _, ok := IsSupportedExtension(cleaned); !ok {
		return "", fmt.Errorf("unsupported media file extension: %q", filepath.Ext(cleaned))
	}
	return cleaned, nil
}

func makeItemID(scope, relPath string) string {
	sum := sha1.Sum([]byte(scope + ":" + relPath))
	return hex.EncodeToString(sum[:8])
}

func scanDirectory(root, scope string, deletable bool, out *[]Item) {
	if root == "" {
		return
	}
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return
	}
	_ = filepath.WalkDir(absRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if len(*out) >= maxScanFiles {
			return filepath.SkipAll
		}
		rel, relErr := filepath.Rel(absRoot, path)
		if relErr != nil || rel == "." {
			return nil
		}
		depth := strings.Count(filepath.ToSlash(rel), "/")
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || depth >= maxScanDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		kind, mime, ok := IsSupportedExtension(d.Name())
		if !ok {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		folder := filepath.ToSlash(filepath.Dir(rel))
		if folder == "." {
			if scope == "extra" {
				folder = "External"
			} else {
				folder = "Local"
			}
		} else if scope == "extra" {
			folder = "External/" + folder
		}
		*out = append(*out, Item{
			ID:        makeItemID(scope, relSlash),
			Name:      d.Name(),
			Kind:      kind,
			SizeBytes: info.Size(),
			Mime:      mime,
			ModTime:   info.ModTime().UTC().Unix(),
			Folder:    folder,
			Deletable: deletable,
			fullPath:  path,
		})
		return nil
	})
}

// ListItems scans the managed <dataDir>/media folder and optional extra directory.
// filterKind may be "", "audio", or "video".
func ListItems(filterKind string) []Item {
	managed := ManagedMediaDir()
	extra := GetExtraMediaDir()

	var items []Item
	scanDirectory(managed, "managed", true, &items)
	if extra != "" && extra != managed {
		scanDirectory(extra, "extra", false, &items)
	}

	fk := strings.ToLower(strings.TrimSpace(filterKind))
	if fk == "audio" || fk == "video" {
		filtered := items[:0]
		for _, it := range items {
			if it.Kind == fk {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind // audio first
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	if items == nil {
		return []Item{}
	}
	return items
}

// ResolveItem returns the indexed Item and its verified full filesystem path for a given ID.
func ResolveItem(id string) (Item, string, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Item{}, "", false
	}
	for _, it := range ListItems("") {
		if it.ID == id {
			return it, it.fullPath, true
		}
	}
	return Item{}, "", false
}

// SaveUploadedFile writes a media stream safely into <dataDir>/media/<sanitizedName>.
func SaveUploadedFile(rawName string, r io.Reader) (Item, error) {
	managed := ManagedMediaDir()
	if managed == "" {
		return Item{}, fmt.Errorf("media data directory is not configured")
	}
	safeName, err := SanitizeMediaFilename(rawName)
	if err != nil {
		return Item{}, err
	}
	if err := os.MkdirAll(managed, 0755); err != nil {
		return Item{}, err
	}

	target := filepath.Join(managed, safeName)
	tmpFile, err := os.CreateTemp(managed, ".upload-*")
	if err != nil {
		return Item{}, err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		_ = tmpFile.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := io.Copy(tmpFile, io.LimitReader(r, MaxUploadBytes+1))
	if err != nil {
		return Item{}, err
	}
	if written == 0 {
		return Item{}, fmt.Errorf("uploaded file is empty")
	}
	if written > MaxUploadBytes {
		return Item{}, fmt.Errorf("file exceeds %d MB upload limit", MaxUploadBytes/(1024*1024))
	}
	if err := tmpFile.Close(); err != nil {
		return Item{}, err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return Item{}, err
	}
	cleanup = false

	kind, mime, _ := IsSupportedExtension(safeName)
	info, _ := os.Stat(target)
	mod := time.Now().UTC().Unix()
	if info != nil {
		mod = info.ModTime().UTC().Unix()
	}
	return Item{
		ID:        makeItemID("managed", safeName),
		Name:      safeName,
		Kind:      kind,
		SizeBytes: written,
		Mime:      mime,
		ModTime:   mod,
		Folder:    "Local",
		Deletable: true,
		fullPath:  target,
	}, nil
}

// DeleteManagedItem removes an uploaded file strictly inside <dataDir>/media.
func DeleteManagedItem(id string) error {
	it, fullPath, ok := ResolveItem(id)
	if !ok {
		return os.ErrNotExist
	}
	if !it.Deletable {
		return fmt.Errorf("external media files are read-only and cannot be deleted")
	}
	managed, err := filepath.Abs(ManagedMediaDir())
	if err != nil {
		return err
	}
	absTarget, err := filepath.Abs(fullPath)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(absTarget, managed+string(filepath.Separator)) {
		return fmt.Errorf("refusing to delete file outside managed media directory")
	}
	return os.Remove(absTarget)
}

// BuildMediaM3U formats local audio/video items as an M3U playlist.
func BuildMediaM3U(baseURL, filterKind string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	items := ListItems(filterKind)
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, it := range items {
		group := "Music"
		if it.Kind == "video" {
			group = "Videos"
		}
		if it.Folder != "" && it.Folder != "Local" {
			group = group + " · " + sanitizeM3UAttr(it.Folder)
		}
		title := strings.TrimSuffix(it.Name, filepath.Ext(it.Name))
		title = strings.ReplaceAll(strings.ReplaceAll(title, "\n", " "), "\r", " ")
		fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"media_%s\" group-title=\"%s\",%s\n", it.ID, group, title)
		fmt.Fprintf(&b, "%s/media/file/%s/%s\n", base, it.ID, url.PathEscape(it.Name))
	}
	return b.String()
}

// --- Internet Radio ---

// hideRadioStationLocked records or clears the hidden flag for a directory
// station. Callers must hold stateMu.
func hideRadioStationLocked(id string, hidden bool) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("missing station id")
	}
	filtered := radioState.DisabledBuiltins[:0]
	for _, did := range radioState.DisabledBuiltins {
		if did != id {
			filtered = append(filtered, did)
		}
	}
	if hidden {
		filtered = append(filtered, id)
	}
	radioState.DisabledBuiltins = filtered
	if err := saveRadioLocked(); err != nil {
		// Without a writable store the hide cannot survive a restart, but the
		// in-memory state is updated regardless so the toggle is never a no-op.
		if dataDirPath != "" {
			return err
		}
	}
	return nil
}

func ensureRadioLoadedLocked() {
	if radioLoaded {
		return
	}
	radioLoaded = true
	if dataDirPath == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(dataDirPath, radioFileName))
	if err != nil {
		return
	}
	var st radioDiskState
	if json.Unmarshal(raw, &st) == nil {
		radioState = st
	}
}

func saveRadioLocked() error {
	if dataDirPath == "" {
		return nil
	}
	if err := os.MkdirAll(dataDirPath, 0755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(radioState, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dataDirPath, radioFileName), raw, 0644)
}

func isValidRadioURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Host != ""
}

// ReloadRadioState forces a re-read of radio_stations.json from disk (e.g. after backup restore).
func ReloadRadioState() {
	stateMu.Lock()
	radioLoaded = false
	radioState = radioDiskState{}
	ensureRadioLoadedLocked()
	stateMu.Unlock()
}

// ListRadioStations returns the internet radio stations served by /radio.m3u
// and /api/radio: the Radio Browser directory catalog for the configured
// country (read from the persisted cache, never from the network) followed by
// user-added stations.
func ListRadioStations() []RadioStation {
	stateMu.Lock()
	ensureRadioLoadedLocked()
	disabled := make(map[string]bool, len(radioState.DisabledBuiltins))
	for _, id := range radioState.DisabledBuiltins {
		disabled[id] = true
	}
	customCopy := append([]RadioStation(nil), radioState.CustomStations...)
	stateMu.Unlock()

	// A background refresh keeps the catalog warm without blocking this call,
	// so a cold/offline device still serves the last persisted list.
	RefreshRadioCatalogAsync()

	catalog := RadioCatalog()
	out := make([]RadioStation, 0, len(catalog)+len(customCopy))
	for _, st := range catalog {
		st.Enabled = !disabled[st.ID]
		out = append(out, st)
	}
	out = append(out, customCopy...)
	return out
}

// HideRadioStation hides a directory station (recorded by its ID) without
// deleting it; directory stations cannot be deleted because the next catalog
// refresh would bring them straight back.
func HideRadioStation(id string, hidden bool) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	ensureRadioLoadedLocked()
	return hideRadioStationLocked(strings.TrimSpace(id), hidden)
}

// CountEnabledRadioStations returns how many radio stations are currently enabled.
func CountEnabledRadioStations() int {
	n := 0
	for _, st := range ListRadioStations() {
		if st.Enabled {
			n++
		}
	}
	return n
}

// AddCustomRadioStation validates and persists a user-supplied internet radio stream.
func AddCustomRadioStation(name, streamURL, genre, country, logo string) (RadioStation, error) {
	name = strings.TrimSpace(name)
	streamURL = strings.TrimSpace(streamURL)
	genre = strings.TrimSpace(genre)
	country = strings.ToUpper(strings.TrimSpace(country))
	logo = strings.TrimSpace(logo)
	if name == "" {
		return RadioStation{}, fmt.Errorf("station name is required")
	}
	if !isValidRadioURL(streamURL) {
		return RadioStation{}, fmt.Errorf("station URL must be a valid http:// or https:// URL")
	}
	if logo != "" && !isValidRadioURL(logo) {
		logo = ""
	}
	if genre == "" {
		genre = "Custom"
	}
	if len(country) > 8 {
		country = country[:8]
	}

	sum := sha1.Sum([]byte(fmt.Sprintf("%s|%d", streamURL, time.Now().UnixNano())))
	st := RadioStation{
		ID:      "custom_" + hex.EncodeToString(sum[:6]),
		Name:    name,
		Genre:   genre,
		Country: country,
		URL:     streamURL,
		Logo:    logo,
		Builtin: false,
		Enabled: true,
	}

	stateMu.Lock()
	defer stateMu.Unlock()
	ensureRadioLoadedLocked()
	radioState.CustomStations = append(radioState.CustomStations, st)
	if err := saveRadioLocked(); err != nil {
		return RadioStation{}, err
	}
	return st, nil
}

// UpdateRadioStation toggles a directory station (by ID) or updates a custom one.
func UpdateRadioStation(id string, enabled *bool, name, genre, country, streamURL string) (RadioStation, error) {
	id = strings.TrimSpace(id)

	// Directory stations are addressed as "rb_<stationuuid>"; disabling one only
	// records it in the hidden list, which survives catalog refreshes. This path
	// reads the catalog before taking stateMu: RadioCatalog() may need stateMu
	// itself to resolve the data dir, so locking first would deadlock.
	if strings.HasPrefix(id, "rb_") {
		if enabled != nil {
			stateMu.Lock()
			ensureRadioLoadedLocked()
			err := hideRadioStationLocked(id, !*enabled)
			stateMu.Unlock()
			if err != nil {
				return RadioStation{}, err
			}
		}
		for _, st := range RadioCatalog() {
			if st.ID == id {
				if enabled != nil {
					st.Enabled = *enabled
				}
				return st, nil
			}
		}
		// The station is not in the cached catalog (never fetched yet, or it
		// dropped out of the directory). The hide was still recorded, so report
		// success with the metadata we can honestly provide rather than failing
		// the toggle.
		entry := RadioStation{ID: id, UUID: strings.TrimPrefix(id, "rb_"), Enabled: true}
		if enabled != nil {
			entry.Enabled = *enabled
		}
		return entry, nil
	}

	stateMu.Lock()
	defer stateMu.Unlock()
	ensureRadioLoadedLocked()

	for i := range radioState.CustomStations {
		if radioState.CustomStations[i].ID == id {
			if enabled != nil {
				radioState.CustomStations[i].Enabled = *enabled
			}
			if n := strings.TrimSpace(name); n != "" {
				radioState.CustomStations[i].Name = n
			}
			if g := strings.TrimSpace(genre); g != "" {
				radioState.CustomStations[i].Genre = g
			}
			if c := strings.ToUpper(strings.TrimSpace(country)); c != "" {
				radioState.CustomStations[i].Country = c
			}
			if u := strings.TrimSpace(streamURL); u != "" {
				if !isValidRadioURL(u) {
					return RadioStation{}, fmt.Errorf("invalid stream URL")
				}
				radioState.CustomStations[i].URL = u
			}
			if err := saveRadioLocked(); err != nil {
				return RadioStation{}, err
			}
			return radioState.CustomStations[i], nil
		}
	}
	return RadioStation{}, os.ErrNotExist
}

// DeleteCustomRadioStation removes a user-added radio station. Directory
// stations cannot be deleted (a refresh would restore them) - hide them instead.
func DeleteCustomRadioStation(id string) error {
	id = strings.TrimSpace(id)
	if strings.HasPrefix(id, "rb_") {
		return fmt.Errorf("directory radio stations cannot be deleted; hide them instead")
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	ensureRadioLoadedLocked()

	idx := -1
	for i, st := range radioState.CustomStations {
		if st.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return os.ErrNotExist
	}
	radioState.CustomStations = append(radioState.CustomStations[:idx], radioState.CustomStations[idx+1:]...)
	return saveRadioLocked()
}

// BuildRadioM3U formats enabled internet radio stations as a VLC/Kodi-compatible M3U playlist.
func BuildRadioM3U() string {
	stations := ListRadioStations()
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, st := range stations {
		if !st.Enabled {
			continue
		}
		group := "Radio"
		if st.Country != "" {
			group = fmt.Sprintf("Radio · %s", sanitizeM3UAttr(st.Country))
		}
		logoAttr := ""
		if st.Logo != "" {
			logoAttr = fmt.Sprintf(` tvg-logo="%s"`, sanitizeM3UAttr(st.Logo))
		}
		cleanName := strings.ReplaceAll(strings.ReplaceAll(st.Name, "\n", " "), "\r", " ")
		fmt.Fprintf(&b, "#EXTINF:-1 tvg-id=\"radio_%s\" radio=\"true\"%s group-title=\"%s\",%s\n",
			sanitizeM3UAttr(st.ID), logoAttr, group, cleanName)
		fmt.Fprintf(&b, "%s\n", st.URL)
	}
	return b.String()
}

func sanitizeM3UAttr(s string) string {
	s = strings.ReplaceAll(s, "\"", "'")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}
