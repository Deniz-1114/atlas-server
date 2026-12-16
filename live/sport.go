package live

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"anthology-dav/config"
	"anthology-dav/providers"
)

// SportChannelMapping maps a canonical channel to its IDs across the 5 live sports platforms.
type SportChannelMapping struct {
	Key          string
	Name         string
	Taraftarium  string
	ArdaSports   string
	AlemdarSport string
	MahsunSports string
	PapazSports  string
}

var sportMap = map[string]SportChannelMapping{
	"beinsports1":    {Key: "beinsports1", Name: "BEIN SPORTS 1", Taraftarium: "bein-sports-1", ArdaSports: "bein-sports-1", AlemdarSport: "bein1", MahsunSports: "androstreamlivebs1", PapazSports: "100001"},
	"beinsports2":    {Key: "beinsports2", Name: "BEIN SPORTS 2", Taraftarium: "bein-sports-2", ArdaSports: "bein-sports-2", AlemdarSport: "bein2", MahsunSports: "androstreamlivebs2", PapazSports: "100002"},
	"beinsports3":    {Key: "beinsports3", Name: "BEIN SPORTS 3", Taraftarium: "bein-sports-3", ArdaSports: "bein-sports-3", AlemdarSport: "bein3", MahsunSports: "androstreamlivebs3", PapazSports: "100003"},
	"beinsports4":    {Key: "beinsports4", Name: "BEIN SPORTS 4", Taraftarium: "bein-sports-4", ArdaSports: "bein-sports-4", AlemdarSport: "bein4", MahsunSports: "androstreamlivebs4", PapazSports: "100004"},
	"beinsports5":    {Key: "beinsports5", Name: "BEIN SPORTS 5", Taraftarium: "bein-sports-5", ArdaSports: "bein-sports-5", AlemdarSport: "bein5", MahsunSports: "androstreamlivebs5", PapazSports: "100005"},
	"beinsportsmax1": {Key: "beinsportsmax1", Name: "BEIN SPORTS MAX 1", Taraftarium: "bein-sports-max-1", ArdaSports: "bein-sports-max-1", AlemdarSport: "beinmax1", MahsunSports: "androstreamlivebsm1", PapazSports: "100006"},
	"beinsportsmax2": {Key: "beinsportsmax2", Name: "BEIN SPORTS MAX 2", Taraftarium: "bein-sports-max-2", ArdaSports: "bein-sports-max-2", AlemdarSport: "beinmax2", MahsunSports: "androstreamlivebsm2", PapazSports: "100007"},
	"ssport":         {Key: "ssport", Name: "S SPORT", Taraftarium: "s-sport", ArdaSports: "s-sport", AlemdarSport: "ssport1", MahsunSports: "androstreamlivess1", PapazSports: "100010"},
	"ssport1":        {Key: "ssport1", Name: "S SPORT 1", Taraftarium: "s-sport", ArdaSports: "s-sport", AlemdarSport: "ssport1", MahsunSports: "androstreamlivess1", PapazSports: "100010"},
	"ssport2":        {Key: "ssport2", Name: "S SPORT 2", Taraftarium: "s-sport-2", ArdaSports: "s-sport-2", AlemdarSport: "ssport2", MahsunSports: "androstreamlivess2", PapazSports: "100011"},
	"ssportplus":     {Key: "ssportplus", Name: "S SPORT PLUS", MahsunSports: "androstreamlivessplus1", AlemdarSport: "ssport1"},
	"tivibuspor":     {Key: "tivibuspor", Name: "TIVIBU SPOR", AlemdarSport: "tivibu1", MahsunSports: "androstreamlivets", PapazSports: "100021"},
	"tivibuspor1":    {Key: "tivibuspor1", Name: "TIVIBU SPOR 1", AlemdarSport: "tivibu1", MahsunSports: "androstreamlivets1", PapazSports: "100021"},
	"tivibuspor2":    {Key: "tivibuspor2", Name: "TIVIBU SPOR 2", AlemdarSport: "tivibu2", MahsunSports: "androstreamlivets2", PapazSports: "100022"},
	"tivibuspor3":    {Key: "tivibuspor3", Name: "TIVIBU SPOR 3", AlemdarSport: "tivibu3", MahsunSports: "androstreamlivets3", PapazSports: "100023"},
	"tivibuspor4":    {Key: "tivibuspor4", Name: "TIVIBU SPOR 4", AlemdarSport: "tivibu4", MahsunSports: "androstreamlivets4", PapazSports: "100024"},
	"smartspor1":     {Key: "smartspor1", Name: "SMART SPOR 1", AlemdarSport: "sporsmart", MahsunSports: "androstreamlivesm1", PapazSports: "100030"},
	"sporsmart":      {Key: "sporsmart", Name: "SPOR SMART 1", AlemdarSport: "sporsmart", MahsunSports: "androstreamlivesm1", PapazSports: "100030"},
	"smartspor2":     {Key: "smartspor2", Name: "SMART SPOR 2", AlemdarSport: "sporsmart2", MahsunSports: "androstreamlivesm2", PapazSports: "100031"},
	"sporsmart2":     {Key: "sporsmart2", Name: "SPOR SMART 2", AlemdarSport: "sporsmart2", MahsunSports: "androstreamlivesm2", PapazSports: "100031"},
	"trtspor":        {Key: "trtspor", Name: "TRT SPOR", Taraftarium: "trt-spor", ArdaSports: "trt-spor", AlemdarSport: "trtspor"},
	"trtsporyildiz":  {Key: "trtsporyildiz", Name: "TRT SPOR YILDIZ", AlemdarSport: "trtspor2"},
	"trt1":           {Key: "trt1", Name: "TRT 1", Taraftarium: "trt-1", ArdaSports: "trt-1", AlemdarSport: "trt1"},
	"aspor":          {Key: "aspor", Name: "A SPOR", Taraftarium: "a-spor", ArdaSports: "a-spor", AlemdarSport: "aspor", PapazSports: "100052"},
	"tv85":           {Key: "tv85", Name: "TV8.5", AlemdarSport: "tv85", PapazSports: "100051"},
	"nbatv":          {Key: "nbatv", Name: "NBA TV", PapazSports: "100053"},
	"eurosport1":     {Key: "eurosport1", Name: "EUROSPORT 1", MahsunSports: "androstreamlivees1", PapazSports: "100056"},
	"eurosport2":     {Key: "eurosport2", Name: "EUROSPORT 2", MahsunSports: "androstreamlivees2", PapazSports: "100057"},
	"cbcsport":       {Key: "cbcsport", Name: "CBC SPORT", MahsunSports: "androstreamlivecbcs"},
	"idmantv":        {Key: "idmantv", Name: "IDMAN TV", MahsunSports: "androstreamliveidm"},
	"exxentv":        {Key: "exxentv", Name: "EXXEN TV", MahsunSports: "androstreamliveexn"},
	"exxensports1":   {Key: "exxensports1", Name: "EXXEN SPORTS 1", MahsunSports: "androstreamliveexn1"},
	"exxensports2":   {Key: "exxensports2", Name: "EXXEN SPORTS 2", MahsunSports: "androstreamliveexn2"},
	"exxensports3":   {Key: "exxensports3", Name: "EXXEN SPORTS 3", MahsunSports: "androstreamliveexn3"},
	"exxensports4":   {Key: "exxensports4", Name: "EXXEN SPORTS 4", MahsunSports: "androstreamliveexn4"},
	"exxensports5":   {Key: "exxensports5", Name: "EXXEN SPORTS 5", MahsunSports: "androstreamliveexn5"},
	"exxensports6":   {Key: "exxensports6", Name: "EXXEN SPORTS 6", MahsunSports: "androstreamliveexn6"},
	"exxensports7":   {Key: "exxensports7", Name: "EXXEN SPORTS 7", MahsunSports: "androstreamliveexn7"},
	"exxensports8":   {Key: "exxensports8", Name: "EXXEN SPORTS 8", MahsunSports: "androstreamliveexn8"},
	"tabiispor":      {Key: "tabiispor", Name: "TABII SPOR", MahsunSports: "androstreamlivetb"},
	"tabiispor1":     {Key: "tabiispor1", Name: "TABII SPOR 1", MahsunSports: "androstreamlivetb1"},
	"tabiispor2":     {Key: "tabiispor2", Name: "TABII SPOR 2", MahsunSports: "androstreamlivetb2"},
	"tabiispor3":     {Key: "tabiispor3", Name: "TABII SPOR 3", MahsunSports: "androstreamlivetb3"},
	"tabiispor4":     {Key: "tabiispor4", Name: "TABII SPOR 4", MahsunSports: "androstreamlivetb4"},
	"tabiispor5":     {Key: "tabiispor5", Name: "TABII SPOR 5", MahsunSports: "androstreamlivetb5"},
	"tabiispor6":     {Key: "tabiispor6", Name: "TABII SPOR 6", MahsunSports: "androstreamlivetb6"},
	"tabiispor7":     {Key: "tabiispor7", Name: "TABII SPOR 7", MahsunSports: "androstreamlivetb7"},
	"tabiispor8":     {Key: "tabiispor8", Name: "TABII SPOR 8", MahsunSports: "androstreamlivetb8"},
}

var (
	sportClient = &http.Client{
		Timeout: 4 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:     &tls.Config{InsecureSkipVerify: true},
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     60 * time.Second,
		},
	}

	reT24Api        = regexp.MustCompile(`(?i)https://teletv\d+\.top`)
	reArdaLoad      = regexp.MustCompile(`src="(/loadstream\.php\?[^"]+)"`)
	reArdaAtob1     = regexp.MustCompile(`(?i)['"]([A-Za-z0-9+/=]{40,})\|atob`)
	reArdaAtob2     = regexp.MustCompile(`atob\(['"]([A-Za-z0-9+/=]+)['"]\)`)
	reM3U8URL       = regexp.MustCompile(`https?://[^"'\s\\]+\.m3u8[^\s"'\\]*`)
	reAlemdarFlotf  = regexp.MustCompile(`flotfUrl\s*=\s*[\x60'"](https://[^\x60'"]+index\.m3u8)`)
	reMahsunBase    = regexp.MustCompile(`["'](https://andro\.[^"']+/checklist/)["']`)
	rePrefixBein    = regexp.MustCompile(`^beinsport?(\d)$`)
	rePrefixBeinMax = regexp.MustCompile(`^beinsport?max([12])$`)
	rePrefixTivibu  = regexp.MustCompile(`^tivibu(?:spor)?([1-4])$`)
	rePrefixExxen   = regexp.MustCompile(`^exxen(?:sports?)?([1-8])$`)
	rePrefixTabii   = regexp.MustCompile(`^tabii(?:spor)?([1-8])$`)
)

// ExtractCanonicalKey normalizes a channel ID or name into a canonical key matching kool_catalog and sportMap.
func ExtractCanonicalKey(raw string) string {
	s := CleanKey(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(raw), "tv:"), "TV:"))
	if strings.HasPrefix(s, "tv") && len(s) > 3 {
		s = s[2:]
	}
	if strings.HasSuffix(s, "tr") && len(s) > 5 {
		s = s[:len(s)-2]
	}

	if m := rePrefixBein.FindStringSubmatch(s); len(m) > 1 {
		return "beinsports" + m[1]
	}
	if m := rePrefixBeinMax.FindStringSubmatch(s); len(m) > 1 {
		return "beinsportsmax" + m[1]
	}
	if s == "ssport" || s == "ssport1" {
		return "ssport"
	}
	if s == "ssport2" {
		return "ssport2"
	}
	if s == "ssportplus" {
		return "ssportplus"
	}
	if s == "24" || s == "24tv" || s == "kanal24" {
		return "kanal24"
	}
	if s == "tivibu" || s == "tivibuspor" {
		return "tivibuspor1"
	}
	if m := rePrefixTivibu.FindStringSubmatch(s); len(m) > 1 {
		return "tivibuspor" + m[1]
	}
	if strings.HasPrefix(s, "smartspor1") || s == "sporsmart" || s == "sporsmart1" {
		return "smartspor1"
	}
	if strings.HasPrefix(s, "smartspor2") || strings.HasPrefix(s, "sporsmart2") {
		return "smartspor2"
	}
	if s == "trtspor" {
		return "trtspor"
	}
	if strings.HasPrefix(s, "trtsporyildiz") {
		return "trtsporyildiz"
	}
	if strings.HasPrefix(s, "aspor") {
		return "aspor"
	}
	if s == "tv85" || s == "tv8bucuk" {
		return "tv85"
	}
	if m := rePrefixExxen.FindStringSubmatch(s); len(m) > 1 {
		return "exxensports" + m[1]
	}
	if m := rePrefixTabii.FindStringSubmatch(s); len(m) > 1 {
		return "tabiispor" + m[1]
	}
	return s
}

// FindSportChannelMapping locates the SportChannelMapping for a channel ID or name.
func FindSportChannelMapping(raw string) *SportChannelMapping {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	k := CleanKey(raw)
	k = strings.TrimPrefix(k, "tv")
	k = strings.TrimSuffix(k, "tr")

	if m, ok := sportMap[k]; ok {
		return &m
	}
	if m, ok := sportMap[ExtractCanonicalKey(raw)]; ok {
		return &m
	}

	aliasRules := []struct {
		substr string
		key    string
	}{
		{"beinsportsmax1", "beinsportsmax1"},
		{"beinmax1", "beinsportsmax1"},
		{"beinsportsmax2", "beinsportsmax2"},
		{"beinmax2", "beinsportsmax2"},
		{"beinsport1", "beinsports1"},
		{"bein1", "beinsports1"},
		{"beinsport2", "beinsports2"},
		{"bein2", "beinsports2"},
		{"beinsport3", "beinsports3"},
		{"bein3", "beinsports3"},
		{"beinsport4", "beinsports4"},
		{"bein4", "beinsports4"},
		{"beinsport5", "beinsports5"},
		{"bein5", "beinsports5"},
		{"ssportplus", "ssportplus"},
		{"ssport2", "ssport2"},
		{"ssport", "ssport1"},
		{"tivibu1", "tivibuspor1"},
		{"tivibu2", "tivibuspor2"},
		{"tivibu3", "tivibuspor3"},
		{"tivibu4", "tivibuspor4"},
		{"tivibu", "tivibuspor"},
		{"smartspor2", "smartspor2"},
		{"sporsmart2", "smartspor2"},
		{"smartspor", "smartspor1"},
		{"sporsmart", "smartspor1"},
		{"trtsporyildiz", "trtsporyildiz"},
		{"trtspor", "trtspor"},
		{"aspor", "aspor"},
		{"tv85", "tv85"},
		{"tv8bucuk", "tv85"},
		{"nba", "nbatv"},
		{"eurosport2", "eurosport2"},
		{"eurosport", "eurosport1"},
		{"cbc", "cbcsport"},
		{"idman", "idmantv"},
		{"exxen", "exxentv"},
	}
	for _, r := range aliasRules {
		if strings.Contains(k, r.substr) {
			if m, ok := sportMap[r.key]; ok {
				return &m
			}
		}
	}
	return nil
}

const resolverCacheTTL = 15 * time.Minute

var (
	t24Mu       sync.Mutex
	t24Api      string
	t24Site     string
	t24CachedAt time.Time

	alemdarMu       sync.Mutex
	alemdarTemplate string
	alemdarCachedAt time.Time

	mahsunMu       sync.Mutex
	mahsunBase     string
	mahsunCachedAt time.Time
)

func httpGetText(ctx context.Context, targetURL string, headers map[string]string, timeout time.Duration) (int, string, error) {
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	req.Header.Set("Accept", "*/*")
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := sportClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	return resp.StatusCode, string(b), err
}

func resolveTaraftariumBase(ctx context.Context) (string, string) {
	t24Mu.Lock()
	if t24Api != "" && time.Since(t24CachedAt) < resolverCacheTTL {
		api, site := t24Api, t24Site
		t24Mu.Unlock()
		return api, site
	}
	t24Mu.Unlock()

	baseSite := config.RemoteString("urls.live.taraftarium.base", "https://taraftarium24-246.top") + "/"
	baseApi := config.RemoteString("urls.live.taraftarium.api_base", "https://teletv15.top")
	baseNum := 246
	if data := config.LoadRemoteConfig(); data != nil {
		if urlsMap, ok := data["urls"].(map[string]any); ok {
			if liveMap, ok := urlsMap["live"].(map[string]any); ok {
				if tMap, ok := liveMap["taraftarium"].(map[string]any); ok {
					if n, ok := tMap["base_number"].(float64); ok && n > 0 {
						baseNum = int(n)
					}
				}
			}
		}
	}

	if code, _, err := httpGetText(ctx, baseApi+"/load/channels.php", nil, 3200*time.Millisecond); err == nil && code == 200 {
		t24Mu.Lock()
		t24Api, t24Site, t24CachedAt = baseApi, baseSite, time.Now()
		t24Mu.Unlock()
		return baseApi, baseSite
	}

	offsets := []int{0, 1, -1, 2, 3, 4}
	for _, off := range offsets {
		candSite := fmt.Sprintf("https://taraftarium24-%d.top/", baseNum+off)
		if code, html, err := httpGetText(ctx, candSite, nil, 2500*time.Millisecond); err == nil && code == 200 && html != "" {
			foundApi := baseApi
			if m := reT24Api.FindString(html); m != "" {
				foundApi = strings.TrimRight(m, "/")
			}
			t24Mu.Lock()
			t24Api, t24Site, t24CachedAt = foundApi, candSite, time.Now()
			t24Mu.Unlock()
			return foundApi, candSite
		}
	}

	return baseApi, baseSite
}

func fetchTaraftariumStream(ctx context.Context, channelID string) *providers.StreamSource {
	if channelID == "" {
		return nil
	}
	api, site := resolveTaraftariumBase(ctx)
	apiURL := fmt.Sprintf("%s/load/yayinlink.php?id=%s", api, url.QueryEscape(channelID))
	code, body, err := httpGetText(ctx, apiURL, nil, 3500*time.Millisecond)
	if err != nil || code >= 400 {
		return nil
	}
	var payload struct {
		Deismackanal string `json:"deismackanal"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		return nil
	}
	if !strings.Contains(payload.Deismackanal, "m3u8") {
		return nil
	}
	finalURL := strings.ReplaceAll(payload.Deismackanal, "edge4.", "edge3.")
	origin := strings.TrimRight(site, "/")
	return &providers.StreamSource{
		Name:    "Taraftarium24",
		URL:     finalURL,
		Quality: "1080p",
		Format:  "hls",
		IsHLS:   true,
		Headers: map[string]string{
			"User-Agent": DefaultUserAgent,
			"Referer":    site,
			"Origin":     origin,
		},
	}
}

func fetchArdaSportsStream(ctx context.Context, channelID string) *providers.StreamSource {
	if channelID == "" {
		return nil
	}
	ardaSite := config.RemoteString("urls.live.ardasports.base", "https://selcuksporkral4.cc")
	watchURL := fmt.Sprintf("%s/channel/watch/%s", ardaSite, url.PathEscape(channelID))
	refHeader := fmt.Sprintf("%s/canli-izle/%s", ardaSite, url.PathEscape(channelID))

	code, html, err := httpGetText(ctx, watchURL, map[string]string{"Referer": refHeader}, 3500*time.Millisecond)
	if err != nil || code >= 400 {
		return nil
	}
	m := reArdaLoad.FindStringSubmatch(html)
	if len(m) < 2 {
		return nil
	}
	loadURL := ardaSite + m[1]
	code2, lsHTML, err := httpGetText(ctx, loadURL, map[string]string{"Referer": watchURL}, 3500*time.Millisecond)
	if err != nil || code2 >= 400 {
		return nil
	}
	var b64Str string
	if m1 := reArdaAtob1.FindStringSubmatch(lsHTML); len(m1) > 1 {
		b64Str = m1[1]
	} else if m2 := reArdaAtob2.FindStringSubmatch(lsHTML); len(m2) > 1 {
		b64Str = m2[1]
	}
	if b64Str == "" {
		return nil
	}
	decoded, err := base64.StdEncoding.DecodeString(b64Str)
	if err != nil {
		if decoded, err = base64.RawStdEncoding.DecodeString(b64Str); err != nil {
			return nil
		}
	}
	streamURL := reM3U8URL.FindString(string(decoded))
	if streamURL == "" {
		return nil
	}
	return &providers.StreamSource{
		Name:    "ArdaSports",
		URL:     streamURL,
		Quality: "1080p",
		Format:  "hls",
		IsHLS:   true,
		Headers: map[string]string{
			"User-Agent": DefaultUserAgent,
			"Referer":    ardaSite,
			"Origin":     ardaSite,
		},
	}
}

func fetchAlemdarStream(ctx context.Context, channelID string) *providers.StreamSource {
	if channelID == "" {
		return nil
	}
	alemdarSite := config.RemoteString("urls.live.alemdarsport.base", "https://alemdarsport.cfd")

	alemdarMu.Lock()
	tmpl := alemdarTemplate
	valid := tmpl != "" && time.Since(alemdarCachedAt) < resolverCacheTTL
	alemdarMu.Unlock()

	if !valid {
		chURL := fmt.Sprintf("%s/channel.php?id=%s", alemdarSite, url.QueryEscape(channelID))
		if code, html, err := httpGetText(ctx, chURL, nil, 3500*time.Millisecond); err == nil && code < 400 {
			if m := reAlemdarFlotf.FindStringSubmatch(html); len(m) > 1 {
				tmpl = m[1]
				alemdarMu.Lock()
				alemdarTemplate = tmpl
				alemdarCachedAt = time.Now()
				alemdarMu.Unlock()
			}
		}
	}
	if tmpl == "" {
		return nil
	}
	streamURL := strings.ReplaceAll(tmpl, "${cid}", channelID)
	return &providers.StreamSource{
		Name:    "AlemdarSport",
		URL:     streamURL,
		Quality: "1080p",
		Format:  "hls",
		IsHLS:   true,
		Headers: map[string]string{
			"User-Agent": DefaultUserAgent,
			"Referer":    alemdarSite,
			"Origin":     alemdarSite,
		},
	}
}

func resolveMahsunBaseURL(ctx context.Context) string {
	mahsunMu.Lock()
	if mahsunBase != "" && time.Since(mahsunCachedAt) < resolverCacheTTL {
		b := mahsunBase
		mahsunMu.Unlock()
		return b
	}
	mahsunMu.Unlock()

	mahsunSite := config.RemoteString("urls.live.mahsunsports.base", "https://mahsunsports63.xyz")
	probeURL := mahsunSite + "/event.html?id=androstreamlivebs1"
	found := ""
	if code, html, err := httpGetText(ctx, probeURL, nil, 3500*time.Millisecond); err == nil && code < 400 {
		matches := reMahsunBase.FindAllStringSubmatch(html, -1)
		if len(matches) > 0 {
			found = matches[len(matches)-1][1]
		}
	}
	if found == "" {
		found = "https://andro.evrenesoglu255.click/checklist/"
	}

	mahsunMu.Lock()
	mahsunBase = found
	mahsunCachedAt = time.Now()
	mahsunMu.Unlock()
	return found
}

func fetchMahsunStream(ctx context.Context, channelID string) *providers.StreamSource {
	if channelID == "" {
		return nil
	}
	base := resolveMahsunBaseURL(ctx)
	return &providers.StreamSource{
		Name:    "MahsunSports",
		URL:     base + channelID + ".m3u8",
		Quality: "1080p",
		Format:  "hls",
		IsHLS:   true,
		Headers: map[string]string{
			"User-Agent": DefaultUserAgent,
		},
	}
}

func fetchPapazStream(ctx context.Context, channelID string) *providers.StreamSource {
	if channelID == "" {
		return nil
	}
	if strings.HasPrefix(channelID, "http") {
		return &providers.StreamSource{
			Name:    "PapazSports",
			URL:     channelID,
			Quality: "1080p",
			Format:  "hls",
			IsHLS:   true,
			Headers: map[string]string{"User-Agent": DefaultUserAgent},
		}
	}

	papazSite := config.RemoteString("urls.live.papazsports.base", "https://www.papazsports1040.pro")
	authURL := papazSite + "/auth.php"
	form := url.Values{}
	form.Set("channel", channelID)

	rctx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, authURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	req.Header.Set("Referer", papazSite+"/tv/"+url.PathEscape(channelID))
	req.Header.Set("Origin", papazSite)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")

	resp, err := sportClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()

	var payload struct {
		URL   string `json:"URL"`
		TOKEN string `json:"TOKEN"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil || strings.TrimSpace(payload.URL) == "" || strings.TrimSpace(payload.TOKEN) == "" {
		return nil
	}

	return &providers.StreamSource{
		Name:    "PapazSports",
		URL:     strings.TrimSpace(payload.URL),
		Quality: "1080p",
		Format:  "hls",
		IsHLS:   true,
		Headers: map[string]string{
			"User-Agent": DefaultUserAgent,
			"Referer":    papazSite + "/",
			"Origin":     papazSite,
			"usertoken":  payload.TOKEN,
			"pl":         "PapazSports",
		},
	}
}

// ResolveMultiSportStreams runs the 5 sports platform resolvers (+ optionally Kool.ws) concurrently.
func ResolveMultiSportStreams(ctx context.Context, channelIDOrName, fallbackTitle string, skipKool bool) []providers.StreamSource {
	mapping := FindSportChannelMapping(channelIDOrName)
	if mapping == nil && fallbackTitle != "" {
		mapping = FindSportChannelMapping(fallbackTitle)
	}

	chTitle := fallbackTitle
	if chTitle == "" && mapping != nil {
		chTitle = mapping.Name
	}
	if chTitle == "" {
		chTitle = strings.ToUpper(strings.TrimPrefix(channelIDOrName, "tv:"))
	}

	canonical := GetKoolKeyByURLOrID(channelIDOrName)
	if canonical == "" {
		canonical = ExtractCanonicalKey(channelIDOrName)
	}
	if canonical == "" && mapping != nil {
		canonical = mapping.Key
	}

	var (
		wg      sync.WaitGroup
		mSrc    *providers.StreamSource
		alSrc   *providers.StreamSource
		tSrc    *providers.StreamSource
		aSrc    *providers.StreamSource
		pSrc    *providers.StreamSource
		koolRes []providers.StreamSource
	)

	if mapping != nil {
		if mapping.MahsunSports != "" {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				mSrc = fetchMahsunStream(ctx, id)
			}(mapping.MahsunSports)
		}
		if mapping.AlemdarSport != "" {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				alSrc = fetchAlemdarStream(ctx, id)
			}(mapping.AlemdarSport)
		}
		if mapping.Taraftarium != "" {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				tSrc = fetchTaraftariumStream(ctx, id)
			}(mapping.Taraftarium)
		}
		if mapping.ArdaSports != "" {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				aSrc = fetchArdaSportsStream(ctx, id)
			}(mapping.ArdaSports)
		}
		if mapping.PapazSports != "" {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				pSrc = fetchPapazStream(ctx, id)
			}(mapping.PapazSports)
		}
	}

	if !skipKool && canonical != "" {
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			koolRes = ResolveAllKoolStreams(ctx, k, chTitle, "")
		}(canonical)
	}

	wg.Wait()

	var out []providers.StreamSource
	seen := make(map[string]bool)
	add := func(src *providers.StreamSource, label string) {
		if src == nil || strings.TrimSpace(src.URL) == "" || seen[src.URL] {
			return
		}
		seen[src.URL] = true
		src.Title = fmt.Sprintf("%s [%s]", chTitle, label)
		out = append(out, *src)
	}

	add(mSrc, "MahsunSports · 1080p")
	add(alSrc, "AlemdarSport · 1080p")
	add(tSrc, "Taraftarium24 · 1080p")
	add(aSrc, "ArdaSports · 1080p")
	add(pSrc, "PapazSports · 1080p")

	for _, ks := range koolRes {
		if ks.URL != "" && !seen[ks.URL] {
			seen[ks.URL] = true
			out = append(out, ks)
		}
	}

	_ = strconv.Itoa // keep strconv unused-free if needed later
	return out
}
