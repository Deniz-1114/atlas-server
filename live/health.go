package live

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"anthology-dav/providers"
)

const (
	streamHealthFileName    = "stream_health.json"
	streamHealthFreshTTL    = 30 * time.Minute
	streamHealthRetainTTL   = 6 * time.Hour
	streamHealthMaxEntries  = 2500
	streamHealthConcurrency = 8
	streamProbeTimeout      = 4 * time.Second
	streamProbeMaxReadBytes = 4096
	streamProbeUserAgent    = "Mozilla/5.0 (Linux; Android 14; AtlasServer/1.1) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Mobile Safari/537.36"
)

// Stream health status constants.
const (
	HealthStatusOK      = "ok"
	HealthStatusGeo     = "geo"
	HealthStatusDead    = "dead"
	HealthStatusUnknown = "unknown"
)

// StreamHealthEntry caches the outcome of probing a single stream URL.
type StreamHealthEntry struct {
	URL       string `json:"url"`
	Status    string `json:"status"` // "ok", "geo", "dead", "unknown"
	HTTPCode  int    `json:"http_code,omitempty"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
	Error     string `json:"error,omitempty"`
	CheckedAt int64  `json:"checked_at,omitempty"`
}

// StreamHealthSummary describes the current/last background stream health check run.
type StreamHealthSummary struct {
	Running      bool  `json:"running"`
	Checked      int   `json:"checked"`
	Total        int   `json:"total"`
	OKCount      int   `json:"ok_count"`
	GeoCount     int   `json:"geo_count"`
	DeadCount    int   `json:"dead_count"`
	UnknownCount int   `json:"unknown_count"`
	StartedAt    int64 `json:"started_at,omitempty"`
	FinishedAt   int64 `json:"finished_at,omitempty"`
}

// ChannelHealthBadge aggregates health results across a channel's primary and backup URLs.
type ChannelHealthBadge struct {
	Status    string `json:"status"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
	OKCount   int    `json:"ok_count"`
	GeoCount  int    `json:"geo_count"`
	DeadCount int    `json:"dead_count"`
}

// StreamHealthSnapshot combines run summary with per-URL probe records.
type StreamHealthSnapshot struct {
	Summary StreamHealthSummary          `json:"summary"`
	Entries map[string]StreamHealthEntry `json:"entries"`
}

type persistedHealthFile struct {
	Summary StreamHealthSummary `json:"summary"`
	Entries []StreamHealthEntry `json:"entries"`
}

var (
	healthMu      sync.RWMutex
	healthEntries = make(map[string]StreamHealthEntry)
	healthSummary = StreamHealthSummary{}
	healthDir     string
	healthCancel  context.CancelFunc
)

func loadStreamHealthFromDisk(dir string) {
	clean := strings.TrimSpace(dir)
	if clean == "" {
		return
	}
	path := filepath.Join(clean, streamHealthFileName)
	raw, err := os.ReadFile(path)

	healthMu.Lock()
	defer healthMu.Unlock()
	healthDir = clean
	if err != nil {
		return
	}
	var loaded persistedHealthFile
	if json.Unmarshal(raw, &loaded) != nil {
		return
	}
	cutoff := time.Now().Add(-streamHealthRetainTTL).Unix()
	next := make(map[string]StreamHealthEntry, len(loaded.Entries))
	for _, e := range loaded.Entries {
		if e.URL == "" || e.CheckedAt < cutoff {
			continue
		}
		next[e.URL] = e
	}
	healthEntries = next
	if !healthSummary.Running {
		loaded.Summary.Running = false
		healthSummary = loaded.Summary
		recountHealthSummaryLocked()
	}
}

func saveStreamHealthToDisk() {
	healthMu.RLock()
	dir := healthDir
	if dir == "" {
		healthMu.RUnlock()
		return
	}
	entries := make([]StreamHealthEntry, 0, len(healthEntries))
	cutoff := time.Now().Add(-streamHealthRetainTTL).Unix()
	for _, e := range healthEntries {
		if e.URL != "" && e.CheckedAt >= cutoff {
			entries = append(entries, e)
		}
	}
	summary := healthSummary
	summary.Running = false
	healthMu.RUnlock()

	if len(entries) > streamHealthMaxEntries {
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].CheckedAt > entries[j].CheckedAt
		})
		entries = entries[:streamHealthMaxEntries]
	}

	payload, err := json.Marshal(persistedHealthFile{
		Summary: summary,
		Entries: entries,
	})
	if err != nil {
		return
	}
	dst := filepath.Join(dir, streamHealthFileName)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, payload, 0644); err == nil {
		_ = os.Rename(tmp, dst)
	}
}

func recountHealthSummaryLocked() {
	okC, geoC, deadC, unkC := 0, 0, 0, 0
	cutoff := time.Now().Add(-streamHealthRetainTTL).Unix()
	for _, e := range healthEntries {
		if e.CheckedAt < cutoff {
			continue
		}
		switch e.Status {
		case HealthStatusOK:
			okC++
		case HealthStatusGeo:
			geoC++
		case HealthStatusDead:
			deadC++
		default:
			unkC++
		}
	}
	healthSummary.OKCount = okC
	healthSummary.GeoCount = geoC
	healthSummary.DeadCount = deadC
	healthSummary.UnknownCount = unkC
}

func resetStreamHealthForTest() {
	healthMu.Lock()
	defer healthMu.Unlock()
	if healthCancel != nil {
		healthCancel()
		healthCancel = nil
	}
	healthEntries = make(map[string]StreamHealthEntry)
	healthSummary = StreamHealthSummary{}
	healthDir = ""
}

func isSkippableProbeURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return true
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return true
	}
	host := strings.ToLower(u.Hostname())
	if host == "youtube.com" || strings.HasSuffix(host, ".youtube.com") || host == "youtu.be" {
		return true
	}
	return false
}

func newStreamProbeClient() *http.Client {
	return &http.Client{
		Timeout: streamProbeTimeout,
		Transport: &http.Transport{
			MaxIdleConns:        16,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     15 * time.Second,
			DisableCompression:  true,
		},
	}
}

// ProbeStreamURL performs a lightweight HEAD (with partial GET fallback) check on a direct stream URL.
func ProbeStreamURL(ctx context.Context, client *http.Client, rawURL string) StreamHealthEntry {
	now := time.Now().Unix()
	trimmed := strings.TrimSpace(rawURL)
	if isSkippableProbeURL(trimmed) {
		return StreamHealthEntry{
			URL:       trimmed,
			Status:    HealthStatusUnknown,
			CheckedAt: now,
		}
	}
	if client == nil {
		client = newStreamProbeClient()
	}

	start := time.Now()

	// Step 1: Try HEAD first to minimize bandwidth.
	needGet := false
	reqHead, err := http.NewRequestWithContext(ctx, http.MethodHead, trimmed, nil)
	if err != nil {
		return StreamHealthEntry{URL: trimmed, Status: HealthStatusDead, Error: "invalid url", CheckedAt: now}
	}
	reqHead.Header.Set("User-Agent", streamProbeUserAgent)
	reqHead.Header.Set("Accept", "*/*")

	resp, err := client.Do(reqHead)
	if err != nil {
		// Some streaming origins drop HEAD connections; try a ranged GET unless context expired.
		if ctx.Err() != nil {
			return StreamHealthEntry{URL: trimmed, Status: HealthStatusDead, Error: "timeout", CheckedAt: now}
		}
		needGet = true
	} else {
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		code := resp.StatusCode
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()

		latency := time.Since(start).Milliseconds()
		switch {
		case code == http.StatusOK || code == http.StatusPartialContent:
			if strings.Contains(ct, "text/html") {
				return StreamHealthEntry{URL: trimmed, Status: HealthStatusDead, HTTPCode: code, LatencyMs: latency, Error: "html page", CheckedAt: now}
			}
			// For m3u8 playlists returning generic text/plain or unknown content-type, confirm manifest via ranged GET.
			lowURL := strings.ToLower(trimmed)
			if strings.Contains(lowURL, ".m3u8") && !strings.Contains(ct, "mpegurl") {
				needGet = true
			} else {
				return StreamHealthEntry{URL: trimmed, Status: HealthStatusOK, HTTPCode: code, LatencyMs: latency, CheckedAt: now}
			}
		case code == http.StatusMethodNotAllowed || code == http.StatusNotImplemented || code == http.StatusBadRequest || code == http.StatusForbidden:
			// CDNs frequently reject HEAD with 403/405 while allowing ranged GET.
			needGet = true
		case code == http.StatusUnavailableForLegalReasons:
			return StreamHealthEntry{URL: trimmed, Status: HealthStatusGeo, HTTPCode: code, LatencyMs: latency, Error: "geo-blocked (451)", CheckedAt: now}
		default:
			return StreamHealthEntry{URL: trimmed, Status: HealthStatusDead, HTTPCode: code, LatencyMs: latency, Error: fmt.Sprintf("HTTP %d", code), CheckedAt: now}
		}
	}

	if !needGet {
		return StreamHealthEntry{URL: trimmed, Status: HealthStatusUnknown, CheckedAt: now}
	}

	// Step 2: Ranged GET fallback (reads at most 4 KB).
	reqGet, err := http.NewRequestWithContext(ctx, http.MethodGet, trimmed, nil)
	if err != nil {
		return StreamHealthEntry{URL: trimmed, Status: HealthStatusDead, Error: "invalid url", CheckedAt: now}
	}
	reqGet.Header.Set("User-Agent", streamProbeUserAgent)
	reqGet.Header.Set("Accept", "*/*")
	reqGet.Header.Set("Range", "bytes=0-2047")

	getStart := time.Now()
	respGet, err := client.Do(reqGet)
	if err != nil {
		return StreamHealthEntry{URL: trimmed, Status: HealthStatusDead, Error: shortProbeError(err), CheckedAt: now}
	}
	defer respGet.Body.Close()

	sample, _ := io.ReadAll(io.LimitReader(respGet.Body, streamProbeMaxReadBytes))
	latency := time.Since(getStart).Milliseconds()
	code := respGet.StatusCode
	ct := strings.ToLower(respGet.Header.Get("Content-Type"))

	switch {
	case code == http.StatusOK || code == http.StatusPartialContent:
		head := strings.ToLower(strings.TrimSpace(string(sample)))
		if strings.HasPrefix(head, "<!doctype") || strings.HasPrefix(head, "<html") || (strings.Contains(ct, "text/html") && !strings.Contains(head, "#extm3u")) {
			return StreamHealthEntry{URL: trimmed, Status: HealthStatusDead, HTTPCode: code, LatencyMs: latency, Error: "html error page", CheckedAt: now}
		}
		return StreamHealthEntry{URL: trimmed, Status: HealthStatusOK, HTTPCode: code, LatencyMs: latency, CheckedAt: now}
	case code == http.StatusForbidden || code == http.StatusUnavailableForLegalReasons:
		return StreamHealthEntry{URL: trimmed, Status: HealthStatusGeo, HTTPCode: code, LatencyMs: latency, Error: fmt.Sprintf("HTTP %d (geo/forbidden)", code), CheckedAt: now}
	default:
		return StreamHealthEntry{URL: trimmed, Status: HealthStatusDead, HTTPCode: code, LatencyMs: latency, Error: fmt.Sprintf("HTTP %d", code), CheckedAt: now}
	}
}

func shortProbeError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return "timeout"
	case strings.Contains(msg, "no such host"):
		return "dns error"
	case strings.Contains(msg, "connection refused"):
		return "refused"
	case strings.Contains(msg, "tls") || strings.Contains(msg, "x509") || strings.Contains(msg, "certificate"):
		return "tls error"
	case strings.Contains(msg, "eof"):
		return "closed"
	default:
		return "unreachable"
	}
}

// collectCatalogProbeURLs gathers all unique direct HTTP(S) URLs across channels and verified backups.
func collectCatalogProbeURLs(channels []Channel) []string {
	seen := make(map[string]struct{}, len(channels)*2)
	out := make([]string, 0, len(channels)*2)
	add := func(raw string) {
		u := strings.TrimSpace(raw)
		if u == "" || isSkippableProbeURL(u) {
			return
		}
		if _, dup := seen[u]; dup {
			return
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	for _, ch := range channels {
		add(ch.StreamURL)
		for _, b := range ch.Backups {
			add(b)
		}
		for _, ns := range ch.NamedSources {
			add(ns.URL)
		}
		for _, v := range lookupVerifiedBackups(ch.ID, ch.Name) {
			add(v)
		}
	}
	return out
}

// StartStreamHealthCheck kicks off a deduplicated background health scan over all catalog streams.
func StartStreamHealthCheck(force bool) StreamHealthSummary {
	healthMu.Lock()
	if healthSummary.Running {
		cp := healthSummary
		healthMu.Unlock()
		return cp
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	healthCancel = cancel
	healthSummary.Running = true
	healthSummary.Checked = 0
	healthSummary.Total = 0
	healthSummary.StartedAt = time.Now().Unix()
	cp := healthSummary
	healthMu.Unlock()

	go func() {
		defer cancel()
		channels := GetChannels(ctx)
		runStreamHealthCheckLockedInit(ctx, channels, force, nil)
	}()

	return cp
}

// runStreamHealthCheckSync probes the provided channels synchronously (used by tests and background runner).
func runStreamHealthCheckSync(ctx context.Context, channels []Channel, force bool, client *http.Client) StreamHealthSummary {
	healthMu.Lock()
	healthSummary.Running = true
	healthSummary.Checked = 0
	healthSummary.Total = 0
	healthSummary.StartedAt = time.Now().Unix()
	healthMu.Unlock()

	return runStreamHealthCheckLockedInit(ctx, channels, force, client)
}

func runStreamHealthCheckLockedInit(ctx context.Context, channels []Channel, force bool, client *http.Client) StreamHealthSummary {
	allURLs := collectCatalogProbeURLs(channels)
	freshCutoff := time.Now().Add(-streamHealthFreshTTL).Unix()

	toProbe := make([]string, 0, len(allURLs))
	healthMu.RLock()
	for _, u := range allURLs {
		if !force {
			if existing, ok := healthEntries[u]; ok && existing.CheckedAt >= freshCutoff {
				continue
			}
		}
		toProbe = append(toProbe, u)
	}
	healthMu.RUnlock()

	healthMu.Lock()
	healthSummary.Total = len(toProbe)
	healthSummary.Checked = 0
	healthMu.Unlock()

	if len(toProbe) == 0 {
		healthMu.Lock()
		healthSummary.Running = false
		healthSummary.FinishedAt = time.Now().Unix()
		recountHealthSummaryLocked()
		out := healthSummary
		healthCancel = nil
		healthMu.Unlock()
		return out
	}

	if client == nil {
		client = newStreamProbeClient()
	}

	jobs := make(chan string, len(toProbe))
	for _, u := range toProbe {
		jobs <- u
	}
	close(jobs)

	workers := streamHealthConcurrency
	if len(toProbe) < workers {
		workers = len(toProbe)
	}

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for rawURL := range jobs {
				if ctx.Err() != nil {
					return
				}
				entryCtx, entryCancel := context.WithTimeout(ctx, streamProbeTimeout+500*time.Millisecond)
				entry := ProbeStreamURL(entryCtx, client, rawURL)
				entryCancel()

				healthMu.Lock()
				healthEntries[entry.URL] = entry
				healthSummary.Checked++
				recountHealthSummaryLocked()
				healthMu.Unlock()
			}
		}()
	}
	wg.Wait()

	healthMu.Lock()
	healthSummary.Running = false
	healthSummary.FinishedAt = time.Now().Unix()
	recountHealthSummaryLocked()
	out := healthSummary
	healthCancel = nil
	healthMu.Unlock()

	bumpLiveCacheEpoch()
	saveStreamHealthToDisk()
	log.Printf("[LIVE] Stream health check finished: %d probed (ok=%d, geo=%d, dead=%d)", out.Checked, out.OKCount, out.GeoCount, out.DeadCount)
	return out
}

// GetStreamHealthSummary returns the latest health scan counters.
func GetStreamHealthSummary() StreamHealthSummary {
	healthMu.RLock()
	defer healthMu.RUnlock()
	return healthSummary
}

// GetStreamHealthSnapshot returns the latest summary and retained per-URL probe records.
func GetStreamHealthSnapshot() StreamHealthSnapshot {
	healthMu.RLock()
	defer healthMu.RUnlock()
	cutoff := time.Now().Add(-streamHealthRetainTTL).Unix()
	cp := make(map[string]StreamHealthEntry, len(healthEntries))
	for k, v := range healthEntries {
		if v.CheckedAt >= cutoff {
			cp[k] = v
		}
	}
	return StreamHealthSnapshot{
		Summary: healthSummary,
		Entries: cp,
	}
}

// GetURLHealth looks up a cached probe entry if within retention.
func GetURLHealth(rawURL string) (StreamHealthEntry, bool) {
	healthMu.RLock()
	defer healthMu.RUnlock()
	e, ok := healthEntries[strings.TrimSpace(rawURL)]
	if !ok {
		return StreamHealthEntry{}, false
	}
	if time.Now().Unix()-e.CheckedAt > int64(streamHealthRetainTTL.Seconds()) {
		return StreamHealthEntry{}, false
	}
	return e, true
}

// BuildChannelHealthMap summarizes best-known stream health for each channel in the catalog.
func BuildChannelHealthMap(channels []Channel) map[string]ChannelHealthBadge {
	healthMu.RLock()
	defer healthMu.RUnlock()
	if len(healthEntries) == 0 {
		return map[string]ChannelHealthBadge{}
	}
	cutoff := time.Now().Add(-streamHealthRetainTTL).Unix()
	out := make(map[string]ChannelHealthBadge, len(channels))

	for _, ch := range channels {
		var okC, geoC, deadC int
		var bestLatency int64
		seen := make(map[string]struct{}, 4)
		check := func(raw string) {
			u := strings.TrimSpace(raw)
			if u == "" {
				return
			}
			if _, dup := seen[u]; dup {
				return
			}
			seen[u] = struct{}{}
			e, ok := healthEntries[u]
			if !ok || e.CheckedAt < cutoff {
				return
			}
			switch e.Status {
			case HealthStatusOK:
				okC++
				if e.LatencyMs > 0 && (bestLatency == 0 || e.LatencyMs < bestLatency) {
					bestLatency = e.LatencyMs
				}
			case HealthStatusGeo:
				geoC++
			case HealthStatusDead:
				deadC++
			}
		}
		check(ch.StreamURL)
		for _, b := range ch.Backups {
			check(b)
		}
		for _, ns := range ch.NamedSources {
			check(ns.URL)
		}
		for _, v := range lookupVerifiedBackups(ch.ID, ch.Name) {
			check(v)
		}
		if okC == 0 && geoC == 0 && deadC == 0 {
			continue
		}
		status := HealthStatusDead
		switch {
		case okC > 0:
			status = HealthStatusOK
		case geoC > 0:
			status = HealthStatusGeo
		}
		out[ch.ID] = ChannelHealthBadge{
			Status:    status,
			LatencyMs: bestLatency,
			OKCount:   okC,
			GeoCount:  geoC,
			DeadCount: deadC,
		}
	}
	return out
}

func sourceHealthRank(rawURL string, entry StreamHealthEntry, hasEntry bool) int {
	if !hasEntry {
		return 2 // unprobed stays neutral
	}
	isHTTPS := strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawURL)), "https://")
	switch entry.Status {
	case HealthStatusOK:
		if isHTTPS {
			return 0
		}
		return 1
	case HealthStatusGeo:
		return 3
	case HealthStatusDead:
		return 4
	default:
		return 2
	}
}

// SortStreamSourcesByHealth stably moves working HTTPS (then HTTP) mirrors to the top
// and pushes geo-blocked and dead URLs to the end.
func SortStreamSourcesByHealth(sources []providers.StreamSource) {
	if len(sources) <= 1 {
		return
	}
	healthMu.RLock()
	if len(healthEntries) == 0 {
		healthMu.RUnlock()
		return
	}
	cutoff := time.Now().Add(-streamHealthRetainTTL).Unix()
	snapshot := make(map[string]StreamHealthEntry, len(sources))
	for _, s := range sources {
		if e, ok := healthEntries[strings.TrimSpace(s.URL)]; ok && e.CheckedAt >= cutoff {
			snapshot[s.URL] = e
		}
	}
	healthMu.RUnlock()

	if len(snapshot) == 0 {
		return
	}

	sort.SliceStable(sources, func(i, j int) bool {
		ei, oki := snapshot[sources[i].URL]
		ej, okj := snapshot[sources[j].URL]
		ri := sourceHealthRank(sources[i].URL, ei, oki)
		rj := sourceHealthRank(sources[j].URL, ej, okj)
		if ri != rj {
			return ri < rj
		}
		if (ri == 0 || ri == 1) && ei.LatencyMs > 0 && ej.LatencyMs > 0 && ei.LatencyMs != ej.LatencyMs {
			return ei.LatencyMs < ej.LatencyMs
		}
		return false
	})
}
