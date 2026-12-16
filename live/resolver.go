package live

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"anthology-dav/providers"
)

const liveStreamCacheTTL = 45 * time.Second

var liveCacheEpoch atomic.Int64

func bumpLiveCacheEpoch() {
	liveCacheEpoch.Add(1)
}

// verifiedLiveBackups holds official / public free-to-air broadcaster CDN mirror URLs
// keyed by normalized canonical channel key (see normalizeExtraKey).
var verifiedLiveBackups = map[string][]string{
	// TRT family (official medya.trt.com.tr & Daion CDNs)
	"trt1":            {"https://tv-trt1.medya.trt.com.tr/master.m3u8", "https://trt.daioncdn.net/trt-1/master.m3u8?app=clean"},
	"trt2":            {"https://tv-trt2.medya.trt.com.tr/master.m3u8"},
	"trthaber":        {"https://tv-trthaber.medya.trt.com.tr/master.m3u8"},
	"trtspor":         {"https://tv-trtspor1.medya.trt.com.tr/master.m3u8", "https://trt.daioncdn.net/trtspor/master.m3u8?app=web&platform=trtspor"},
	"trtsporyildiz":   {"https://tv-trtspor2.medya.trt.com.tr/master.m3u8", "https://trt.daioncdn.net/trtspor-yildiz/master.m3u8?app=web&platform=trtspor"},
	"trtbelgesel":     {"https://tv-trtbelgesel.medya.trt.com.tr/master.m3u8", "https://tv-trtbelgesel-dai.medya.trt.com.tr/master.m3u8"},
	"trtcocuk":        {"https://tv-trtcocuk.medya.trt.com.tr/master.m3u8"},
	"trtdiyanetcocuk": {"https://tv-trtdiyanetcocuk.medya.trt.com.tr/master.m3u8"},
	"trtmuzik":        {"https://tv-trtmuzik.medya.trt.com.tr/master.m3u8"},
	"trtavaz":         {"https://tv-trtavaz.medya.trt.com.tr/master.m3u8"},
	"trtkurdi":        {"https://tv-trtkurdi.medya.trt.com.tr/master.m3u8"},
	"trtarabi":        {"https://tv-trtarabi.medya.trt.com.tr/master.m3u8"},
	"trtworld":        {"https://tv-trtworld.medya.trt.com.tr/master.m3u8"},
	"trtturk":         {"https://tv-trtturk.medya.trt.com.tr/master.m3u8", "https://r.eu.cdn-redge.media/livehls/oeu/mt/live/trt_turk/live.livx/playlist.m3u8"},
	"trtgenc":         {"https://tv-trtgenc.medya.trt.com.tr/master.m3u8"},
	"trtebailkokul":   {"https://tv-e-okul00.medya.trt.com.tr/master.m3u8"},
	"trtebaortaokul":  {"https://tv-e-okul01.medya.trt.com.tr/master.m3u8"},
	"trtebalise":      {"https://tv-e-okul02.medya.trt.com.tr/master.m3u8"},
	"tbmmtv":          {"https://meclistv-live.ercdn.net/meclistv/meclistv.m3u8", "https://tv-trt3.live.trt.com.tr/master.m3u8"},

	// National Turkish FTA channels
	"atv":          {"https://rnttwmjcin.turknet.ercdn.net/lcpmvefbyo/atv/atv.m3u8", "https://rnttwmjcin.turknet.ercdn.net/lcpmvefbyo/atv/atv_1080p.m3u8"},
	"kanald":       {"https://demiroren.daioncdn.net/kanald/kanald.m3u8?app=kanald_web&ce=3"},
	"showtv":       {"https://rmtftbjlne.turknet.ercdn.net/bpeytmnqyp/showtv/showtv_1080p.m3u8"},
	"showturk":     {"https://rmtftbjlne.turknet.ercdn.net/bpeytmnqyp/showturk/showturk.m3u8"},
	"startv":       {"https://dogus.daioncdn.net/startv/startv_720p.m3u8?app=a20ac41e-bdc3-4aa1-934d-26b484480ac9&ce=3&sid=8l4w3lst4co5"},
	"now":          {"https://uycyyuuzyh.turknet.ercdn.net/nphindgytw/nowtv/nowtv_720p.m3u8"},
	"tv8":          {"https://tv8.daioncdn.net/tv8/tv8.m3u8?app=7ddc255a-ef47-4e81-ab14-c0e5f2949788"},
	"tv85":         {"https://tv8.daioncdn.net/tv8bucuk/tv8bucuk.m3u8?app=tv8bucuk_web&ce=3"},
	"kanal7":       {"https://kanal7-live.daioncdn.net/kanal7/kanal7.m3u8", "https://kanal7.blutv.com/blutv_kanal7_live/live.m3u8"},
	"kanal7avrupa": {"https://livetv.radyotvonline.net/kanal7live/kanal7avr/playlist.m3u8"},
	"beyaztv":      {"https://mn-nl.mncdn.com/blutv_beyaztv2/live.m3u8", "https://beyaztv-live.daioncdn.net/beyaztv/beyaztv_720p.m3u8"},
	"a2":           {"https://rnttwmjcin.turknet.ercdn.net/lcpmvefbyo/a2tv/a2tv.m3u8"},
	"tv360":        {"https://turkmedya-live.ercdn.net/tv360/tv360.m3u8"},
	"eurod":        {"https://live.duhnet.tv/S2/HLS_LIVE/eurodnp/playlist.m3u8"},
	"diyanettv":    {"https://eustr73.mediatriple.net/videoonlylive/mtikoimxnztxlive/broadcast_5e3bf95a47e07.smil/playlist.m3u8"},

	// News, business & documentary FTA
	"ntv":          {"https://dogus.daioncdn.net/ntv/ntv.m3u8?app=ntv_web"},
	"ahaber":       {"https://rnttwmjcin.turknet.ercdn.net/lcpmvefbyo/ahaber/ahaber.m3u8"},
	"apara":        {"https://rnttwmjcin.turknet.ercdn.net/lcpmvefbyo/apara/apara.m3u8"},
	"haberturk":    {"https://tv.ensonhaber.com/haberturk/haberturk.m3u8"},
	"halktv":       {"https://halktv-live.daioncdn.net/halktv/halktv.m3u8"},
	"tele1":        {"https://tele1-live.ercdn.net/tele1/tele1.m3u8"},
	"tgrthaber":    {"https://canli.tgrthaber.com/tgrt.m3u8", "https://b01c02nl.mediatriple.net/videoonlylive/mtsxxkzwwuqtglive/broadcast_5fe4598be8e5d.smil/playlist.m3u8"},
	"tgrtbelgesel": {"https://b01c02nl.mediatriple.net/videoonlylive/mtsxxkzwwuqtglive/broadcast_5fe462afc6a0e.smil/playlist.m3u8"},
	"bloomberght":  {"https://ciner-live.daioncdn.net/bloomberght/bloomberght.m3u8", "https://tv.ensonhaber.com/bloomberght/bloomberght.m3u8"},
	"haberglobal":  {"https://tv.ensonhaber.com/haberglobal/haberglobal.m3u8"},
	"kanal24":      {"https://tv.ensonhaber.com/tv24/tv24.m3u8"},
	"tvnet":        {"https://tvnet-live.lg.mncdn.com/tvnet/tvnet/playlist.m3u8"},
	"ekoturk":      {"https://cdn.ekoturk.net/hls/master.m3u8"},
	"benguturk":    {"https://tv.ensonhaber.com/benguturk/benguturk.m3u8"},
	"flashhaber":   {"https://b01c02nl.mediatriple.net/videoonlylive/mtyycglqauzjhlive/broadcast_67c053c48829f.smil/playlist.m3u8"},
	"cnbce":        {"https://hnpsechtsc.turknet.ercdn.net/xpnvudnlsv/cnbc-e/cnbc-e.m3u8"},

	// Kids, music & FTA sports
	"aspor":        {"https://trkvz-live.ercdn.net/asportv/asportv.m3u8", "https://rnttwmjcin.turknet.ercdn.net/lcpmvefbyo/aspor/aspor.m3u8"},
	"fbtv":         {"http://1hskrdto.rocketcdn.com/fenerbahcetv.smil/playlist.m3u8"},
	"minikacocuk":  {"https://rnttwmjcin.turknet.ercdn.net/lcpmvefbyo/minikago_cocuk/minikago_cocuk.m3u8"},
	"minikago":     {"https://rnttwmjcin.turknet.ercdn.net/lcpmvefbyo/minikago/minikago.m3u8"},
	"dreamturk":    {"https://live.duhnet.tv/S2/HLS_LIVE/dreamturknp/playlist.m3u8"},
	"kralpop":      {"https://dogus-live.daioncdn.net/kralpoptv/playlist.m3u8"},
	"powertv":      {"https://livetv.powerapp.com.tr/powerTV/powerhd.smil/playlist.m3u8", "https://live.artidijitalmedya.com/artidijital_powertv/powertv/playlist.m3u8"},
	"powerturk":    {"https://livetv.powerapp.com.tr/powerturkTV/powerturkhd.smil/playlist.m3u8", "https://live.artidijitalmedya.com/artidijital_powerturktv/powerturktv/playlist.m3u8", "https://mn-nl.mncdn.com/blutv_powerturk/smil:powerturk_sd.smil/playlist.m3u8"},
	"nr1":          {"https://b01c02nl.mediatriple.net/videoonlylive/mtkgeuihrlfwlive/broadcast_5c9e17cd59e8b.smil/playlist.m3u8", "https://mn-nl.mncdn.com/blutv_nr12/live.m3u8"},

	// Azerbaijan & Cyprus public FTA
	"cbcsport":     {"https://mn-nl.mncdn.com/cbcsports_live/cbcsports/playlist.m3u8", "https://cbcsports-live.lg.mncdn.com/cbcsports_live/cbcsports/playlist.m3u8"},
	"aztv":         {"https://str.yodacdn.net/azertv/index.m3u8"},
	"ictimaitv":    {"https://live.itv.az/itv.m3u8"},
	"bakutv":       {"https://rtmp.baku.tv/hls/bakutv.m3u8"},
	"xezertv":      {"https://xezer.tvstream.az/hls/stream/index.m3u8", "https://xezer.tvstream.az/hls/stream/main_stream.m3u8"},
	"medeniyyettv": {"https://str.yodacdn.net/medeniyyettele/index.m3u8"},
	"brt1":         {"https://edge.kuzeykibrissmart.tv/brt1hd/bant1/chunks.m3u8"},
}

func lookupVerifiedBackups(channelID, channelName string) []string {
	keys := []string{
		normalizeExtraKey(channelID),
		normalizeExtraKey(channelName),
	}
	var out []string
	seen := make(map[string]bool)
	for _, k := range keys {
		if k == "" {
			continue
		}
		for _, u := range verifiedLiveBackups[k] {
			if u != "" && !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	return out
}

// LiveSourceInfo is returned by DiscoverChannelSources for the Web UI.
type LiveSourceInfo struct {
	Index        int    `json:"index"`
	Name         string `json:"name"`
	Title        string `json:"title"`
	Quality      string `json:"quality"`
	Format       string `json:"format"`
	Alive        bool   `json:"alive"`
	HealthStatus string `json:"health_status,omitempty"`
	LatencyMs    int64  `json:"latency_ms,omitempty"`
}

type cachedLiveResult struct {
	res       *providers.StreamResult
	expiresAt time.Time
	epoch     int64
}

// Manager coordinates Live TV catalog loading and multi-source stream resolution.
type Manager struct {
	mu          sync.RWMutex
	cache       map[string]cachedLiveResult
	probeClient *http.Client
}

// NewManager creates a new Live TV Manager.
func NewManager() *Manager {
	return &Manager{
		cache: make(map[string]cachedLiveResult),
		probeClient: &http.Client{
			Timeout: 3200 * time.Millisecond,
			Transport: &http.Transport{
				TLSClientConfig:     &tls.Config{InsecureSkipVerify: true},
				MaxIdleConns:        64,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     60 * time.Second,
			},
		},
	}
}

func defaultLiveHeaders() map[string]string {
	return map[string]string{
		"User-Agent": DefaultUserAgent,
		"Accept":     "*/*",
	}
}

func makeLiveEntry(name, title, rawURL string, headers map[string]string) *providers.StreamSource {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return nil
	}
	if headers == nil {
		headers = defaultLiveHeaders()
	}
	isMP4 := strings.Contains(strings.ToLower(u), ".mp4")
	format := "hls"
	isHLS := true
	if isMP4 {
		format = "mp4"
		isHLS = false
	}
	return &providers.StreamSource{
		Name:    name,
		Title:   title,
		URL:     u,
		Quality: "1080p",
		Format:  format,
		IsHLS:   isHLS,
		Headers: headers,
	}
}

func (m *Manager) probeLiveStream(ctx context.Context, src *providers.StreamSource) bool {
	alive, _ := m.probeLiveCandidate(ctx, src, false)
	return alive
}

func (m *Manager) probeLiveCandidate(ctx context.Context, src *providers.StreamSource, checkSync bool) (bool, bool) {
	if src == nil || strings.TrimSpace(src.URL) == "" {
		return false, false
	}
	pctx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(pctx, http.MethodGet, src.URL, nil)
	if err != nil {
		return false, false
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	for k, v := range src.Headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}

	resp, err := m.probeClient.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return false, false
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil && len(raw) == 0 {
		return false, false
	}
	if len(raw) == 0 {
		return false, false
	}
	head := strings.TrimSpace(strings.TrimPrefix(string(raw), "\xef\xbb\xbf"))
	lowerHead := strings.ToLower(head)
	if strings.Contains(lowerHead, "<html") || strings.Contains(lowerHead, "<!doctype") {
		return false, false
	}
	isHLSManifest := strings.Contains(head, "#EXTM3U")
	if strings.Contains(strings.ToLower(src.URL), ".m3u8") || strings.Contains(strings.ToLower(src.URL), "/sunshine/") {
		if !isHLSManifest {
			return false, false
		}
	}

	if checkSync && isHLSManifest {
		finalManifestURL := src.URL
		if resp.Request != nil && resp.Request.URL != nil {
			finalManifestURL = resp.Request.URL.String()
		}
		if skew, bad := m.checkHLSAVSync(pctx, finalManifestURL, head, src.Headers); bad {
			log.Printf("[LIVE-SYNC] Demoting %q (%s): A/V PTS skew %.2fs > 1.5s", src.Name, src.Title, skew)
			return true, true
		}
	}

	return true, false
}

func firstNonCommentLine(playlist string) string {
	for _, line := range strings.Split(playlist, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		return t
	}
	return ""
}

func resolveRelativeURL(baseStr, refStr string) string {
	b, err := url.Parse(baseStr)
	if err != nil {
		return refStr
	}
	r, err := url.Parse(refStr)
	if err != nil {
		return refStr
	}
	return b.ResolveReference(r).String()
}

func (m *Manager) fetchLimited(ctx context.Context, targetURL string, headers map[string]string, limit int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := m.probeClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	finalURL := targetURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil && len(data) == 0 {
		return nil, "", err
	}
	return data, finalURL, nil
}

func (m *Manager) checkHLSAVSync(ctx context.Context, manifestURL, manifestBody string, headers map[string]string) (float64, bool) {
	plURL := manifestURL
	plBody := manifestBody

	// If master playlist, follow first variant playlist
	if strings.Contains(plBody, "#EXT-X-STREAM-INF") {
		varRef := firstNonCommentLine(plBody)
		if varRef == "" {
			return 0, false
		}
		varURL := resolveRelativeURL(plURL, varRef)
		raw, finalVarURL, err := m.fetchLimited(ctx, varURL, headers, 64*1024)
		if err != nil {
			return 0, false
		}
		plURL = finalVarURL
		plBody = string(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	}

	segRef := firstNonCommentLine(plBody)
	if segRef == "" {
		return 0, false
	}
	segURL := resolveRelativeURL(plURL, segRef)
	segBytes, _, err := m.fetchLimited(ctx, segURL, headers, 384*1024)
	if err != nil || len(segBytes) < 188*8 {
		return 0, false
	}
	return checkMPEGTSAVSync(segBytes)
}

func parseTSPacketPTS(b []byte) float64 {
	v := (uint64((b[0]>>1)&0x07) << 30) |
		(uint64(b[1]) << 22) |
		(uint64((b[2]>>1)&0x7F) << 15) |
		(uint64(b[3]) << 7) |
		uint64((b[4]>>1)&0x7F)
	return float64(v) / 90000.0
}

// checkMPEGTSAVSync scans 188-byte MPEG-TS packets and detects large Audio vs Video PTS skew (>1.5s).
func checkMPEGTSAVSync(data []byte) (float64, bool) {
	start := bytes.IndexByte(data, 0x47)
	if start < 0 {
		return 0, false
	}
	hasVideo := false
	hasAudio := false
	var firstVideoPTS, firstAudioPTS float64

	for off := start; off+188 <= len(data); off += 188 {
		if data[off] != 0x47 {
			// Resync if needed
			next := bytes.IndexByte(data[off:], 0x47)
			if next < 0 {
				break
			}
			off += next - 188
			continue
		}
		pusi := (data[off+1] >> 6) & 1
		if pusi == 0 {
			continue
		}
		afc := (data[off+3] >> 4) & 3
		pos := off + 4
		if afc == 2 || afc == 3 {
			if pos >= off+188 {
				continue
			}
			pos += 1 + int(data[pos])
		}
		if pos+14 > off+188 {
			continue
		}
		if data[pos] != 0x00 || data[pos+1] != 0x00 || data[pos+2] != 0x01 {
			continue
		}
		sid := data[pos+3]
		ptsFlag := (data[pos+7] >> 6) & 2
		if ptsFlag == 0 {
			continue
		}
		pts := parseTSPacketPTS(data[pos+9 : pos+14])
		if sid >= 0xE0 && sid <= 0xEF && !hasVideo {
			firstVideoPTS = pts
			hasVideo = true
		} else if sid >= 0xC0 && sid <= 0xDF && !hasAudio {
			firstAudioPTS = pts
			hasAudio = true
		}
		if hasVideo && hasAudio {
			break
		}
	}

	if !hasVideo || !hasAudio {
		return 0, false
	}
	diff := math.Abs(firstVideoPTS - firstAudioPTS)
	const wrapSec = 8589934592.0 / 90000.0
	if diff > wrapSec/2 {
		diff = math.Abs(diff - wrapSec)
	}
	return diff, diff > 1.5
}

func (m *Manager) collectCandidates(ctx context.Context, targetID string) (*Channel, []providers.StreamSource) {
	ch := FindChannel(ctx, targetID)
	chName := targetID
	if ch != nil {
		chName = ch.Name
	}

	var official []providers.StreamSource
	seen := make(map[string]bool)
	addSource := func(src *providers.StreamSource) {
		if src == nil || strings.TrimSpace(src.URL) == "" || seen[src.URL] {
			return
		}
		seen[src.URL] = true
		official = append(official, *src)
	}

	resolveMaybeYouTube := func(name, label, rawURL string) {
		// seirsanduk channel pages carry no stream URL of their own: the signed HLS
		// link lives on the player page and expires every couple of hours, so it is
		// resolved here on demand (see bgtv.go).
		if isBGPage(rawURL) {
			refreshed, err := refreshBGTVStream(ctx, &http.Client{Timeout: bgTVFetchTimeout}, rawURL)
			if err != nil {
				log.Printf("[LIVE] seirsanduk stream refresh failed for %q: %v", label, err)
				return
			}
			rawURL = refreshed
		}
		if ytID := providers.ExtractYouTubeID(rawURL); ytID != "" {
			if ytSrc := providers.ExtractYouTubeInnertube(ctx, ytID); ytSrc != nil {
				ytSrc.Name = name + " · YouTube"
				ytSrc.Title = chName + " [Canlı · YouTube]"
				addSource(ytSrc)
			}
			return
		}
		addSource(makeLiveEntry(name, label, rawURL, nil))
	}

	var koolTarget, koolFallbackURL string
	isSport := false

	if ch != nil {
		if ch.StreamURL != "" && !isKoolPlaceholder(ch.StreamURL) {
			resolveMaybeYouTube("Resmi Akış", ch.Name+" [Canlı HD · Resmi]", ch.StreamURL)
		} else if isKoolPlaceholder(ch.StreamURL) {
			koolFallbackURL = ch.StreamURL
		}

		for i, bURL := range ch.Backups {
			suffix := " [Yedek Akış]"
			if len(ch.Backups) > 1 {
				suffix = fmt.Sprintf(" [Yedek Akış %d]", i+1)
			}
			resolveMaybeYouTube("Yedek", ch.Name+suffix, bURL)
		}

		for _, ns := range ch.NamedSources {
			resolveMaybeYouTube(ns.Name, fmt.Sprintf("%s [%s]", ch.Name, ns.Name), ns.URL)
		}

		vURLs := lookupVerifiedBackups(ch.ID, ch.Name)
		for idx, vURL := range vURLs {
			label := ch.Name + " [Resmi Yedek]"
			if len(vURLs) > 1 {
				label = fmt.Sprintf("%s [Resmi Yedek %d]", ch.Name, idx+1)
			}
			addSource(makeLiveEntry("Resmi Yedek", label, vURL, nil))
		}

		if koolFallbackURL != "" {
			koolTarget = GetKoolKeyByURLOrID(koolFallbackURL)
		}
		if koolTarget == "" {
			koolTarget = ExtractCanonicalKey(ch.ID)
			if !HasKoolKey(koolTarget) {
				nameKey := ExtractCanonicalKey(ch.Name)
				if HasKoolKey(nameKey) {
					koolTarget = nameKey
				}
			}
		}
		isSport = ch.IsSport
	} else {
		koolTarget = GetKoolKeyByURLOrID(targetID)
		if koolTarget == "" {
			koolTarget = ExtractCanonicalKey(targetID)
		}
		if FindSportChannelMapping(targetID) != nil {
			isSport = true
		}
	}

	// Resolve Kool.ws and Sports platforms in parallel
	var (
		wg         sync.WaitGroup
		koolList   []providers.StreamSource
		sportList  []providers.StreamSource
	)

	if koolTarget != "" || koolFallbackURL != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			koolList = ResolveAllKoolStreams(ctx, koolTarget, chName, koolFallbackURL)
		}()
	}

	if isSport {
		wg.Add(1)
		go func() {
			defer wg.Done()
			idArg := targetID
			if ch != nil {
				idArg = ch.ID
			}
			sportList = ResolveMultiSportStreams(ctx, idArg, chName, true)
		}()
	}

	wg.Wait()

	// Prioritize healthy HTTPS (then HTTP) mirrors and deprioritize geo-blocked / dead URLs.
	SortStreamSourcesByHealth(official)

	// Order: Official streams first, then Kool.ws, then Sports platforms
	candidates := make([]providers.StreamSource, 0, len(official)+len(koolList)+len(sportList))
	candidates = append(candidates, official...)
	for _, s := range koolList {
		if s.URL != "" && !seen[s.URL] {
			seen[s.URL] = true
			candidates = append(candidates, s)
		}
	}
	for _, s := range sportList {
		if s.URL != "" && !seen[s.URL] {
			seen[s.URL] = true
			candidates = append(candidates, s)
		}
	}

	return ch, candidates
}

// ResolveChannel resolves a Live TV channel to a StreamResult (with working candidates prioritized).
// preferredSource optionally filters/prioritizes by source name substring (e.g., "kool s6", "mahsun", "resmi").
func (m *Manager) ResolveChannel(ctx context.Context, targetID, preferredSource string) (*providers.StreamResult, error) {
	pref := strings.ToLower(strings.TrimSpace(preferredSource))
	cacheKey := strings.ToLower(strings.TrimSpace(targetID)) + "|" + pref

	curEpoch := liveCacheEpoch.Load()
	m.mu.RLock()
	if entry, ok := m.cache[cacheKey]; ok && entry.epoch == curEpoch && time.Now().Before(entry.expiresAt) && entry.res != nil {
		res := entry.res
		m.mu.RUnlock()
		return res, nil
	}
	m.mu.RUnlock()

	ch, candidates := m.collectCandidates(ctx, targetID)
	if len(candidates) == 0 {
		// Say why, not just that nothing came out: the channel is in the catalog
		// but the upstream did not give us a stream, and that is a different
		// failure from an unknown channel id.
		if ch == nil {
			return nil, fmt.Errorf("live: unknown channel %q", targetID)
		}
		detail := "no source for this channel resolved to a stream"
		if ch.StreamURL != "" {
			// The page was fetched but the stream lives behind the page's player,
			// so say where the failure actually was - and how to get past it.
			detail = "the site's player gave no stream"
		}
		return nil, fmt.Errorf("live: no live stream found for %q (%s)", targetID, detail)
	}

	// A pinned source for this channel wins over both the request parameter and
	// the liveness probe: the user explicitly chose it. It is re-applied after
	// the probe below, because the probe re-sorts the list.
	if ch != nil {
		if pinned := strings.TrimSpace(ch.PreferredSource); pinned != "" {
			for i, c := range candidates {
				if c.URL == pinned {
					if i > 0 {
						pinnedSrc := candidates[i]
						rest := append(append([]providers.StreamSource{}, candidates[:i]...), candidates[i+1:]...)
						candidates = append([]providers.StreamSource{pinnedSrc}, rest...)
					}
					break
				}
			}
		}
	}

	// If a specific source preference was given, move matching candidates to the front
	if pref != "" && pref != "auto" {
		var matched, rest []providers.StreamSource
		for _, c := range candidates {
			// An exact URL wins over a name match: that is how a specific source
			// (and the playlist's per-source entries) is addressed.
			if c.URL == preferredSource || strings.Contains(strings.ToLower(c.Name+" "+c.Title), pref) {
				matched = append(matched, c)
			} else {
				rest = append(rest, c)
			}
		}
		if len(matched) > 0 {
			candidates = append(matched, rest...)
		}
	}

	// Probe candidates in parallel (prioritizing synced alive streams over desynced/unverified ones)
	checkSync := len(candidates) > 1
	aliveFlags := make([]bool, len(candidates))
	desyncFlags := make([]bool, len(candidates))
	var wg sync.WaitGroup
	for i := range candidates {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			aliveFlags[idx], desyncFlags[idx] = m.probeLiveCandidate(ctx, &candidates[idx], checkSync)
		}(i)
	}
	wg.Wait()

	var syncedAlive, desyncAlive, fallback []providers.StreamSource
	for i, c := range candidates {
		if aliveFlags[i] {
			if desyncFlags[i] {
				desyncAlive = append(desyncAlive, c)
			} else {
				syncedAlive = append(syncedAlive, c)
			}
		} else {
			fallback = append(fallback, c)
		}
	}

	ordered := make([]providers.StreamSource, 0, len(candidates))
	ordered = append(ordered, syncedAlive...)
	ordered = append(ordered, desyncAlive...)
	ordered = append(ordered, fallback...)

	// The user's pin is not subject to the probe: a channel they pinned stays
	// pinned even while it looks dead (a geo-blocked or UA-gated host answers the
	// probe badly but plays in their player). The rest keep the probe order.
	if ch != nil {
		if pinned := strings.TrimSpace(ch.PreferredSource); pinned != "" {
			for i, c := range ordered {
				if c.URL == pinned {
					if i > 0 {
						pinnedSrc := ordered[i]
						rest := append(append([]providers.StreamSource{}, ordered[:i]...), ordered[i+1:]...)
						ordered = append([]providers.StreamSource{pinnedSrc}, rest...)
					}
					break
				}
			}
		}
	}

	res := &providers.StreamResult{
		Primary: ordered[0],
	}
	if len(ordered) > 1 {
		res.Alternates = ordered[1:]
	}

	m.mu.Lock()
	m.cache[cacheKey] = cachedLiveResult{
		res:       res,
		expiresAt: time.Now().Add(liveStreamCacheTTL),
		epoch:     curEpoch,
	}
	m.mu.Unlock()

	return res, nil
}

// DiscoverChannelSources returns all resolved sources with their liveness status for the Web UI.
func (m *Manager) DiscoverChannelSources(ctx context.Context, targetID string) (*Channel, []LiveSourceInfo) {
	ch, candidates := m.collectCandidates(ctx, targetID)
	if len(candidates) == 0 {
		return ch, nil
	}

	aliveFlags := make([]bool, len(candidates))
	var wg sync.WaitGroup
	for i := range candidates {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			aliveFlags[idx] = m.probeLiveStream(ctx, &candidates[idx])
		}(i)
	}
	wg.Wait()

	infos := make([]LiveSourceInfo, 0, len(candidates))
	for i, c := range candidates {
		info := LiveSourceInfo{
			Index:   i,
			Name:    c.Name,
			Title:   c.Title,
			Quality: providers.NormalizeQuality(c.Quality),
			Format:  c.Format,
			Alive:   aliveFlags[i],
		}
		if he, ok := GetURLHealth(c.URL); ok {
			info.HealthStatus = he.Status
			info.LatencyMs = he.LatencyMs
		} else if aliveFlags[i] {
			info.HealthStatus = HealthStatusOK
		}
		infos = append(infos, info)
	}
	return ch, infos
}
