package live

import (
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"anthology-dav/config"
	"anthology-dav/providers"
)

//go:embed kool_catalog.json
var koolCatalogJSON []byte

type koolVariant struct {
	KoolID  string `json:"koolId"`
	RawName string `json:"rawName"`
	Pool    string `json:"pool"`
	Quality int    `json:"quality"`
	PlayURL string `json:"playUrl,omitempty"`
}

type koolChannel struct {
	Key      string        `json:"key"`
	Name     string        `json:"name"`
	TvgID    string        `json:"tvg_id"`
	Variants []koolVariant `json:"variants"`
}

type koolCatalogData struct {
	Channels []koolChannel `json:"channels"`
}

var (
	koolInitOnce sync.Once
	koolByKey    map[string][]koolVariant
	koolKeyByID  map[string]string
	reKoolPlayID = regexp.MustCompile(`/live/play/(\d+)`)
	koolClient   = &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:     &tls.Config{InsecureSkipVerify: true},
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     60 * time.Second,
		},
	}
)

func poolPriority(pool string) int {
	switch pool {
	case "kool1":
		return 1
	case "kool6":
		return 2
	case "kool7":
		return 3
	default:
		return 9
	}
}

func initKoolCatalog() {
	koolInitOnce.Do(func() {
		koolByKey = make(map[string][]koolVariant)
		koolKeyByID = make(map[string]string)

		var data koolCatalogData
		if err := json.Unmarshal(koolCatalogJSON, &data); err != nil {
			return
		}
		for _, ch := range data.Channels {
			if ch.Key == "" || len(ch.Variants) == 0 {
				continue
			}
			variants := make([]koolVariant, len(ch.Variants))
			copy(variants, ch.Variants)
			sort.Slice(variants, func(i, j int) bool {
				if variants[i].Quality != variants[j].Quality {
					return variants[i].Quality > variants[j].Quality
				}
				return poolPriority(variants[i].Pool) < poolPriority(variants[j].Pool)
			})
			koolByKey[ch.Key] = variants
			for _, v := range variants {
				if v.KoolID != "" {
					koolKeyByID[v.KoolID] = ch.Key
				}
			}
		}
	})
}

// HasKoolKey returns true if the canonical key exists in Kool.ws catalog.
func HasKoolKey(key string) bool {
	initKoolCatalog()
	_, ok := koolByKey[key]
	return ok
}

// GetKoolKeyByURLOrID maps a Kool.ws play URL or numeric ID to its canonical channel key.
func GetKoolKeyByURLOrID(urlOrID string) string {
	initKoolCatalog()
	if strings.TrimSpace(urlOrID) == "" {
		return ""
	}
	id := strings.TrimSpace(urlOrID)
	if m := reKoolPlayID.FindStringSubmatch(id); len(m) > 1 {
		id = m[1]
	}
	return koolKeyByID[id]
}

func getKoolPools(channelKey string) []string {
	initKoolCatalog()
	variants := koolByKey[channelKey]
	if len(variants) == 0 {
		return nil
	}
	order := []string{"kool1", "kool6", "kool7"}
	var pools []string
	for _, p := range order {
		for _, v := range variants {
			if v.Pool == p {
				pools = append(pools, p)
				break
			}
		}
	}
	return pools
}

type resolvedKool struct {
	URL     string
	Headers map[string]string
	Pool    string
	Quality int
	RawName string
}

func resolveSingleKoolVariant(ctx context.Context, koolBase string, v koolVariant) *resolvedKool {
	playURL := v.PlayURL
	if playURL == "" && v.KoolID != "" {
		playURL = fmt.Sprintf("%s/live/play/%s", koolBase, v.KoolID)
	}
	if playURL == "" {
		return nil
	}

	apiURL := fmt.Sprintf("%s/live/resolve?region=TR&language=tr&url=%s", koolBase, url.QueryEscape(playURL))
	reqCtx, cancel := context.WithTimeout(ctx, 4500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	req.Header.Set("Referer", koolBase+"/")
	req.Header.Set("Accept", "application/json, */*")

	resp, err := koolClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return nil
	}

	var parsed struct {
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || strings.TrimSpace(parsed.URL) == "" {
		return nil
	}

	hdrs := map[string]string{"User-Agent": DefaultUserAgent}
	for k, val := range parsed.Headers {
		if strings.TrimSpace(val) != "" {
			hdrs[k] = val
		}
	}
	return &resolvedKool{
		URL:     strings.TrimSpace(parsed.URL),
		Headers: hdrs,
		Pool:    v.Pool,
		Quality: v.Quality,
		RawName: v.RawName,
	}
}

func resolveKoolPool(ctx context.Context, channelKey, pool, koolBase string) *resolvedKool {
	initKoolCatalog()
	all := koolByKey[channelKey]
	if len(all) == 0 {
		return nil
	}
	var cands []koolVariant
	for _, v := range all {
		if pool == "" || pool == "kool" || v.Pool == pool {
			cands = append(cands, v)
		}
	}
	maxTries := len(cands)
	if maxTries > 2 {
		maxTries = 2
	}
	for i := 0; i < maxTries; i++ {
		if res := resolveSingleKoolVariant(ctx, koolBase, cands[i]); res != nil && res.URL != "" {
			return res
		}
	}
	return nil
}

func formatKoolStream(r *resolvedKool, channelName string) providers.StreamSource {
	poolLabel := "Sunucu 1"
	shortPool := "Kool S1"
	switch r.Pool {
	case "kool6":
		poolLabel = "Sunucu 6"
		shortPool = "Kool S6"
	case "kool7":
		poolLabel = "Sunucu 7"
		shortPool = "Kool S7"
	}

	qualStr := "720p"
	qualTag := "HD"
	if r.Quality >= 2160 {
		qualStr = "2160p"
		qualTag = "4K UHD"
	} else if r.Quality >= 1080 {
		qualStr = "1080p"
		qualTag = "1080p FHD"
	} else if r.Quality > 0 && r.Quality < 600 {
		qualStr = "480p"
		qualTag = "SD"
	}

	return providers.StreamSource{
		Name:    shortPool,
		Title:   fmt.Sprintf("%s [Kool.ws · %s · %s]", channelName, poolLabel, qualTag),
		URL:     r.URL,
		Quality: qualStr,
		Format:  "hls",
		IsHLS:   true,
		Headers: r.Headers,
	}
}

// ResolveAllKoolStreams resolves all Kool.ws server pools (kool1, kool6, kool7) concurrently.
// If fallbackPlayURL is a direct kool.ws/live/play/<id> not in the catalog, it resolves it directly too.
func ResolveAllKoolStreams(ctx context.Context, channelKey, channelName, fallbackPlayURL string) []providers.StreamSource {
	initKoolCatalog()
	koolBase := config.RemoteString("urls.live.kool.base", "https://kool.ws")
	if channelName == "" {
		channelName = channelKey
	}

	pools := getKoolPools(channelKey)
	if len(pools) == 0 && strings.Contains(strings.ToLower(fallbackPlayURL), "/live/play/") {
		// Resolve direct play URL even if not present in embedded kool_catalog.json
		res := resolveSingleKoolVariant(ctx, koolBase, koolVariant{
			PlayURL: fallbackPlayURL,
			Pool:    "kool1",
			Quality: 720,
		})
		if res != nil {
			return []providers.StreamSource{formatKoolStream(res, channelName)}
		}
		return nil
	}

	if len(pools) == 0 {
		return nil
	}

	results := make([]*resolvedKool, len(pools))
	var wg sync.WaitGroup
	for i, pool := range pools {
		wg.Add(1)
		go func(idx int, p string) {
			defer wg.Done()
			results[idx] = resolveKoolPool(ctx, channelKey, p, koolBase)
		}(i, pool)
	}
	wg.Wait()

	var streams []providers.StreamSource
	seen := make(map[string]bool)
	for _, r := range results {
		if r != nil && r.URL != "" && !seen[r.URL] {
			seen[r.URL] = true
			streams = append(streams, formatKoolStream(r, channelName))
		}
	}
	return streams
}
