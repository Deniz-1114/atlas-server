package live

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// EPGProgramme represents a single TV programme entry for JSON API consumption.
type EPGProgramme struct {
	ChannelKey  string `json:"channel_key"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	StartUnix   int64  `json:"start_unix"`
	StopUnix    int64  `json:"stop_unix"`
	StartISO    string `json:"start_iso"`
	StopISO     string `json:"stop_iso"`
}

// ChannelNowNext represents the current and upcoming programme for one Live TV channel.
type ChannelNowNext struct {
	ChannelID  string        `json:"channel_id"`
	ChannelKey string        `json:"channel_key"`
	Now        *EPGProgramme `json:"now,omitempty"`
	Next       *EPGProgramme `json:"next,omitempty"`
}

// EPGRegionPreset describes a curated regional XMLTV feed group.
type EPGRegionPreset struct {
	Code  string   `json:"code"`
	Name  string   `json:"name"`
	Feeds []string `json:"feeds"`
}

// EPGStatus summarizes the loaded XMLTV electronic program guide.
type EPGStatus struct {
	ChannelsMatched int      `json:"channels_matched"`
	TotalProgrammes int      `json:"total_programmes"`
	ActiveRegions   []string `json:"active_regions"`
	CustomURLs      []string `json:"custom_urls"`
	LastUpdated     int64    `json:"last_updated,omitempty"`
	Refreshing      bool     `json:"refreshing"`
}

var epgSources = []struct {
	Name string
	URL  string
}{
	{"open-epg-tr3", "https://www.open-epg.com/files/turkey3.xml.gz"},
	{"open-epg-tr1", "https://www.open-epg.com/files/turkey1.xml.gz"},
	{"open-epg-tr2", "https://www.open-epg.com/files/turkey2.xml.gz"},
	{"open-epg-tr4", "https://www.open-epg.com/files/turkey4.xml.gz"},
	{"epgshare01-tr1", "https://epgshare01.online/epgshare01/epg_ripper_TR1.xml.gz"},
	{"iptv-epg-tr", "https://iptv-epg.org/files/epg-tr.xml"},
}

var regionalEPGSources = []EPGRegionPreset{
	{
		Code: "az",
		Name: "Azerbaijan (AZ)",
		Feeds: []string{
			"https://raw.githubusercontent.com/mammadow/az-tr-iptv/main/dist/epg.xml.gz",
		},
	},
	{
		Code: "bg",
		Name: "Bulgaria (BG)",
		Feeds: []string{
			"https://www.open-epg.com/files/bulgaria.xml.gz",
			"https://epgshare01.online/epgshare01/epg_ripper_BG1.xml.gz",
			"https://iptv-epg.org/files/epg-bg.xml.gz",
		},
	},
	{
		Code: "cy",
		Name: "Cyprus (CY)",
		Feeds: []string{
			"https://www.open-epg.com/files/cyprus.xml.gz",
			"https://epgshare01.online/epgshare01/epg_ripper_CY1.xml.gz",
		},
	},
}

// BuiltinEPGRegions returns optional regional XMLTV feed presets (in addition to always-on TR).
func BuiltinEPGRegions() []EPGRegionPreset {
	out := make([]EPGRegionPreset, len(regionalEPGSources))
	for i, p := range regionalEPGSources {
		feeds := make([]string, len(p.Feeds))
		copy(feeds, p.Feeds)
		out[i] = EPGRegionPreset{Code: p.Code, Name: p.Name, Feeds: feeds}
	}
	return out
}

// EffectiveEPGRegions returns active region codes ("tr" always on, plus "az"/"bg"/"cy"
// when explicitly enabled OR auto-matched from active playlist presets).
func EffectiveEPGRegions(cfg ExtraSourcesConfig) []string {
	active := map[string]bool{"tr": true}
	for _, r := range cfg.EnabledEPGRegions {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == "az" || r == "bg" || r == "cy" {
			active[r] = true
		}
	}
	for _, pid := range cfg.EnabledBuiltins {
		switch pid {
		case "freetv_az", "iptv_org_az":
			active["az"] = true
		case bgTVScraperID:
			active["bg"] = true
		}
	}
	out := make([]string, 0, len(active))
	for _, code := range []string{"tr", "az", "bg", "cy"} {
		if active[code] {
			out = append(out, code)
		}
	}
	return out
}

var explicitEPGAliases = map[string]string{
	"fox": "NOW.tr", "foxtv": "NOW.tr", "now": "NOW.tr", "nowtv": "NOW.tr",
	"a2": "A2.tr", "a2tv": "A2.tr", "24": "Kanal24.tr", "24tv": "Kanal24.tr", "kanal24": "Kanal24.tr",
	"360": "TV360.tr", "360tv": "TV360.tr", "tv360": "TV360.tr",
	"tv85": "TV85.tr", "tv8bucuk": "TV85.tr", "tv85hd": "TV85.tr",
	"trt1": "TRT1.tr", "trt2": "TRT2.tr", "trt2kultursanat": "TRT2.tr",
	"trt3": "TRTSpor.tr", "trt3spor": "TRTSpor.tr", "trtspor": "TRTSpor.tr", "trtspor1": "TRTSpor.tr",
	"trtspor2": "TRTSporYildiz.tr", "trtsporyildiz": "TRTSporYildiz.tr",
	"trthaber": "TRTHaber.tr", "trtbelgesel": "TRTBelgesel.tr", "trtcocuk": "TRTCocuk.tr",
	"trtmuzik": "TRTMuzik.tr", "trtturk": "TRTTurk.tr", "trtavaz": "TRTAvaz.tr",
	"trtkurdi": "TRTKurdi.tr", "trtarabi": "TRTArabi.tr", "trtworld": "TRTWorld.tr",
	"trt4k": "trt4k.tr", "trtgenc": "TRTGenc.tr", "trteba": "trteba.tr",
	"trtebailkokul": "TRTEBAIlkokul.tr", "trtebaortaokul": "TRTEBAOrtaokul.tr",
	"trtebalise": "TRTEBALise.tr", "trtdiyanetcocuk": "TRTDiyanetCocuk.tr",
	"kanald": "KanalD.tr", "showtv": "ShowTV.tr", "show": "ShowTV.tr",
	"showmax": "ShowMax.tr", "showturk": "showturk.tr",
	"startv": "StarTV.tr", "star": "StarTV.tr",
	"atv": "ATV.tr", "atvavrupa": "atvavrupa.tr",
	"tv8": "TV8.tr", "tv8int": "tv8int.tr",
	"kanal7": "Kanal7.tr", "kanal7avrupa": "Kanal7Avrupa.tr",
	"beyaztv": "BeyazTV.tr", "teve2": "Teve2.tr", "tv2": "Teve2.tr",
	"eurod": "EuroD.tr", "eurostar": "eurostar.tr", "tv4": "TV4.tr", "tytturk": "TYTTurk.tr",
	"flashtv": "flashtv.tr", "flashhaber": "FlashHaber.tr", "flashhabertv": "FlashHaber.tr",
	"diyanettv": "DiyanetTV.tr", "diyanet": "DiyanetTV.tr",
	"aspor": "ASpor.tr", "ahaber": "AHaber.tr", "anews": "anews.tr", "apara": "apara.tr",
	"akittv": "AkitTV.tr", "htspor": "HTSpor.tr", "fbtv": "FBTV.tr", "fenerbahcetv": "FBTV.tr",
	"sportstv": "SportsTV.tr", "cbcsport": "CBCSport.tr", "idmantv": "IdmanTV.tr",
	"tjktv": "TJKTV.tr", "taytv": "TayTV.tr", "nbatv": "NBATV.tr",
	"beinsports1": "beINSports1.tr", "beinsports1turkey": "beINSports1.tr",
	"beinsports2": "beINSports2.tr", "beinsports2turkey": "beINSports2.tr",
	"beinsports3": "beINSports3.tr", "beinsports3turkey": "beINSports3.tr",
	"beinsports4": "beINSports4.tr", "beinsports4turkey": "beINSports4.tr",
	"beinsports5": "beINSports5.tr", "beinsports5turkey": "beINSports5.tr",
	"beinsportsmax1": "beINSportsMax1.tr", "beinsportsmax2": "beINSportsMax2.tr",
	"beinsportshaber": "beinsportshaber.tr", "beiniz": "beiniz.tr", "beiniztv": "beiniz.tr",
	"beingurme": "beingurme.tr", "beinboxoffice1": "beinboxoffice1.tr", "beinboxoffice3": "beinboxoffice3.tr",
	"beinmoviesaction": "beinmoviesaction.tr", "beinmoviesaction2": "beinmoviesaction2.tr",
	"beinmoviesfamily": "beinmoviesfamily.tr", "beinmoviespremiere": "beinmoviespremiere.tr",
	"beinmoviespremiere2": "beinmoviespremiere2.tr", "beinmoviesstars": "beinmoviesstars.tr",
	"beinmoviesturk": "beinmoviesturk.tr",
	"beinseries2": "beinseries2.tr", "beinseries3": "beinseries3.tr", "beinseries4": "beinseries4.tr",
	"ssport": "SSport.tr", "ssport1": "SSport.tr", "ssport2": "SSport2.tr", "ssportplus": "SSportPlus.tr",
	"tivibuspor": "TivibuSpor.tr", "tivibuspor1": "TivibuSpor1.tr", "tivibuspor2": "TivibuSpor2.tr",
	"tivibuspor3": "TivibuSpor3.tr", "tivibuspor4": "TivibuSpor4.tr",
	"smartspor": "SmartSpor1.tr", "smartspor1": "SmartSpor1.tr", "sporsmart": "SmartSpor1.tr", "sporsmart1": "SmartSpor1.tr",
	"smartspor2": "SmartSpor2.tr", "sporsmart2": "SmartSpor2.tr",
	"eurosport1": "EuroSport1.tr", "eurosport2": "EuroSport2.tr",
	"ntv": "NTV.tr", "ntvhabe": "NTV.tr", "ntvhaber": "NTV.tr",
	"haberturk": "HaberTurk.tr", "haberturktv": "HaberTurk.tr",
	"cnnturk": "cnnturk.tr", "tv100": "TV100.tr", "halktv": "HalkTV.tr", "tele1": "Tele1.tr",
	"tgrthaber": "TGRTHaber.tr", "tgrteu": "tgrteu.tr", "tgrtbelgesel": "tgrtbelgesel.tr",
	"haberglobal": "HaberGlobal.tr", "bloomberght": "BloombergHT.tr",
	"tvnet": "TVNET.tr", "ulketv": "UlkeTV.tr", "ekoturk": "Ekoturk.tr",
	"benguturk": "BenguTurk.tr", "benguturktv": "BenguTurk.tr",
	"cnbce": "CNBCe.tr", "cnbceurope": "CNBCe.tr", "tbmmtv": "TBMMTV.tr",
	"sozcutv": "sozcutv.tr", "krttv": "krt.tr", "krt": "krt.tr", "ekoltv": "ekoltv.tr", "ulusalkanal": "ulusalkanal.tr",
	"sinematv": "sinematv.tr", "sinematv2": "sinematv2.tr", "sinema2": "sinematv2.tr",
	"sinematvaksiyon": "sinematvaksiyon.tr", "sinemaaksiyon": "sinematvaksiyon.tr",
	"fx": "FX.tr", "tlc": "TLC.tr", "dmax": "DMAX.tr",
	"minikacocuk": "MinikaCocuk.tr", "minikago": "MinikaGo.tr",
	"ciftcitv": "CiftciTV.tr", "travelxp": "TravelXP.tr", "24kitchen": "24kitchen.tr",
	"animalplanet": "animalplanet.tr", "babytv": "babytv.tr", "bbcearth": "bbcearth.tr",
	"boomerang": "boomerang.tr", "cartoonnetwork": "cartoonnetwork.tr",
	"davinci": "davinci.tr", "davincilearning": "davinci.tr",
	"discoverychannel": "discoverychannel.tr", "discovery": "discoverychannel.tr",
	"discoveryid": "discoveryid.tr", "investigationdiscoveryeurope": "discoveryid.tr", "discoveryscience": "discoveryscience.tr",
	"disneyjunior": "disneyjr.tr", "disneyjr": "disneyjr.tr", "disneychannel": "disneychannel.tr",
	"historychannel": "historychannel.tr", "history": "historychannel.tr",
	"iztv": "iztv.tr", "lovenature": "lovenature.tr",
	"nationalgeographic": "nationalgeographic.tr", "natgeo": "nationalgeographic.tr",
	"nationalgeographicwild": "natgeowild.tr", "natgeowild": "natgeowild.tr",
	"nickjr": "nickjr.tr", "nickjunior": "nickjr.tr", "nickelodeon": "nickelodeon.tr",
	"viasatexplore": "viasatexplore.tr", "viasathistory": "viasathistory.tr", "yabantv": "yabantv.tr",
	"kralpop": "KralPopTV.tr", "kralpoptv": "KralPopTV.tr",
	"powerturk": "PowerTurkTV.tr", "powerturktv": "PowerTurkTV.tr", "powertv": "PowerTV.tr",
	"number1tv": "Number1TV.tr", "number1turk": "Number1Turk.tr",
	"dreamturk": "DreamTurk.tr", "dreamtv": "DreamTurk.tr",
	"tmbtv": "TMBTV.tr", "tatlisestv": "tatlisestv.tr", "meltemtv": "meltemtv.tr",
	"mtvlive": "mtvlive.tr", "dosttv": "dosttv.tr", "rehbertv": "rehbertv.tr",
	"semerkandtv": "semerkandtv.tr", "lalegultv": "lalegultv.tr", "sat7turk": "sat7turk.tr", "tv5": "tv5.tr",
	// Bulgaria FTA aliases
	"bnt1": "BNT1.bg", "bnt1hd": "BNT1.bg", "bnt1bulgaria": "BNT1.bg",
	"bnt2": "BNT2.bg", "bnt2hd": "BNT2.bg",
	"bnt3": "BNT3.bg", "bnt3hd": "BNT3.bg",
	"bnt4": "BNT4.bg",
	"citytv": "CityTV.bg", "city": "CityTV.bg",
	"euronewsbulgaria": "EuronewsBulgaria.bg", "euronewsbg": "EuronewsBulgaria.bg",
	"tv1bg": "TV1.bg", "tv1bulgaria": "TV1.bg",
	// Azerbaijan FTA aliases
	"aztv": "AzTV.az", "azertv": "AzTV.az",
	"ictimai": "IctimaiTV.az", "ictimaitv": "IctimaiTV.az", "itv": "IctimaiTV.az",
	"xezertv": "XezerTV.az", "xazartv": "XezerTV.az", "khazartv": "XezerTV.az",
	"azadtv": "AzadTV.az", "azadazerbaycan": "AzadTV.az",
	"spacetv": "SpaceTV.az", "medeniyyettv": "MedeniyyetTV.az",
	"realtv": "RealTV.az", "arbtv": "ARB.az", "arb24": "ARB24.az", "arbgunes": "ARBGunes.az",
	"bakutv": "BakuTV.az", "dunyatv": "DunyaTV.az",
	// Cyprus FTA aliases
	"brt1": "BRT1.cy", "brt1hd": "BRT1.cy", "bayrak1": "BRT1.cy",
	"brt2": "BRT2.cy", "brt3": "BRT3.cy",
	"rik1": "RIK1.cy", "cybc1": "RIK1.cy",
	"rik2": "RIK2.cy", "cybc2": "RIK2.cy",
	"riksat": "RIKSat.cy", "sigmatv": "Sigma.cy", "alphacyprus": "AlphaCyprus.cy",
	"ant1cyprus": "ANT1Cyprus.cy", "omegacyprus": "Omega.cy",
	"kibristv": "KibrisTV.cy", "kanalsim": "KanalSim.cy", "kanalt": "KanalT.cy",
}

var (
	reEPGNoise   = regexp.MustCompile(`\b(fhd|uhd|4k|hd|sd|turkiye|turkey|tr|bulgaria|bg|azerbaijan|az|cyprus|cy)\b`)
	reEPGNonAlnm = regexp.MustCompile(`[^a-z0-9]`)
)

var trEPGReplacer = strings.NewReplacer(
	"İ", "i", "I", "i", "ı", "i",
	"Ş", "s", "ş", "s",
	"Ğ", "g", "ğ", "g",
	"Ü", "u", "ü", "u",
	"Ö", "o", "ö", "o",
	"Ç", "c", "ç", "c",
	// Azerbaijani
	"Ə", "e", "ə", "e",
	// Bulgarian Cyrillic -> Latin transliteration
	"А", "a", "а", "a", "Б", "b", "б", "b", "В", "v", "в", "v",
	"Г", "g", "г", "g", "Д", "d", "д", "d", "Е", "e", "е", "e",
	"Ж", "zh", "ж", "zh", "З", "z", "з", "z", "И", "i", "и", "i",
	"Й", "y", "й", "y", "К", "k", "к", "k", "Л", "l", "л", "l",
	"М", "m", "м", "m", "Н", "n", "н", "n", "О", "o", "о", "o",
	"П", "p", "п", "p", "Р", "r", "р", "r", "С", "s", "с", "s",
	"Т", "t", "т", "t", "У", "u", "у", "u", "Ф", "f", "ф", "f",
	"Х", "h", "х", "h", "Ц", "ts", "ц", "ts", "Ч", "ch", "ч", "ch",
	"Ш", "sh", "ш", "sh", "Щ", "sht", "щ", "sht", "Ъ", "a", "ъ", "a",
	"Ь", "", "ь", "", "Ю", "yu", "ю", "yu", "Я", "ya", "я", "ya",
)

func normEPGKey(s string) string {
	s = strings.TrimSpace(strings.ToLower(trEPGReplacer.Replace(s)))
	if s == "" {
		return ""
	}
	if idx := strings.IndexByte(s, '@'); idx >= 0 {
		s = s[:idx]
	}
	for _, suf := range []string{".tr", ".uk", ".us", ".de", ".fr", ".qa", ".cy", ".az", ".bg", ".gr", ".ru"} {
		if strings.HasSuffix(s, suf) {
			s = s[:len(s)-len(suf)]
			break
		}
	}
	s = reEPGNoise.ReplaceAllString(s, " ")
	return reEPGNonAlnm.ReplaceAllString(s, "")
}

func parseXMLTVTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{
		"20060102150405 -0700",
		"20060102150405 -07:00",
		"20060102150405",
		"200601021504 -0700",
		"200601021504",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

type xmlTVDoc struct {
	XMLName    xml.Name       `xml:"tv"`
	Generator  string         `xml:"generator-info-name,attr,omitempty"`
	Channels   []xmlTVChannel `xml:"channel"`
	Programmes []xmlTVProg    `xml:"programme"`
}

type xmlTVChannel struct {
	ID           string      `xml:"id,attr"`
	DisplayNames []string    `xml:"display-name"`
	Icon         *xmlTVIcon  `xml:"icon,omitempty"`
}

type xmlTVIcon struct {
	Src string `xml:"src,attr"`
}

type xmlTVProg struct {
	Start   string `xml:"start,attr"`
	Stop    string `xml:"stop,attr"`
	Channel string `xml:"channel,attr"`
	Title   string `xml:"title"`
	Desc    string `xml:"desc,omitempty"`
}

// EPGStore caches parsed multi-region XMLTV data and prebuilt guide.xml.gz.
type EPGStore struct {
	mu          sync.RWMutex
	refreshMu   sync.Mutex
	cacheDir    string
	guideGZ     []byte
	programmes  map[string][]EPGProgramme
	expiresAt   time.Time
	lastUpdated int64
	refreshing  bool
	sourceURLs  []string
}

var defaultEPGStore = &EPGStore{
	programmes: make(map[string][]EPGProgramme),
}

// SetEPGCacheDir sets an optional writable directory for persisting guide.xml.gz across restarts.
func SetEPGCacheDir(dir string) {
	defaultEPGStore.mu.Lock()
	defaultEPGStore.cacheDir = dir
	defaultEPGStore.mu.Unlock()
}

// SetEPGSourcesForTest overrides XMLTV feed URLs (used by unit tests).
func SetEPGSourcesForTest(urls []string) {
	defaultEPGStore.mu.Lock()
	defaultEPGStore.sourceURLs = urls
	defaultEPGStore.guideGZ = nil
	defaultEPGStore.programmes = make(map[string][]EPGProgramme)
	defaultEPGStore.expiresAt = time.Time{}
	defaultEPGStore.mu.Unlock()
}

func (s *EPGStore) getURLs() []string {
	s.mu.RLock()
	custom := s.sourceURLs
	s.mu.RUnlock()
	if len(custom) > 0 {
		return custom
	}
	seen := make(map[string]bool)
	urls := make([]string, 0, len(epgSources)+8)
	add := func(u string) {
		u = strings.TrimSpace(u)
		low := strings.ToLower(u)
		if u == "" || seen[low] {
			return
		}
		seen[low] = true
		urls = append(urls, u)
	}
	for _, src := range epgSources {
		add(src.URL)
	}
	cfg := GetExtraSourcesConfig()
	regionSet := make(map[string]bool)
	for _, r := range EffectiveEPGRegions(cfg) {
		regionSet[r] = true
	}
	for _, preset := range regionalEPGSources {
		if regionSet[preset.Code] {
			for _, f := range preset.Feeds {
				add(f)
			}
		}
	}
	for _, cu := range cfg.CustomEPGURLs {
		if IsValidExtraHTTPURL(cu) {
			add(cu)
		}
	}
	return urls
}

// EnsureLoaded ensures EPG data is available, loading disk cache or fetching feeds.
func (s *EPGStore) EnsureLoaded(ctx context.Context, blocking bool) {
	s.mu.RLock()
	fresh := len(s.guideGZ) > 0 && time.Now().Before(s.expiresAt)
	hasData := len(s.guideGZ) > 0
	cacheDir := s.cacheDir
	s.mu.RUnlock()
	if fresh {
		return
	}

	if !hasData && cacheDir != "" {
		diskPath := filepath.Join(cacheDir, "guide.xml.gz")
		if rawGZ, err := os.ReadFile(diskPath); err == nil && len(rawGZ) > 64 {
			if progs := parseGZProgrammes(rawGZ); len(progs) > 0 {
				var modUnix int64
				if fi, stErr := os.Stat(diskPath); stErr == nil {
					modUnix = fi.ModTime().UTC().Unix()
				}
				s.mu.Lock()
				s.guideGZ = rawGZ
				s.programmes = progs
				s.expiresAt = time.Now().Add(2 * time.Hour)
				if modUnix > 0 {
					s.lastUpdated = modUnix
				}
				s.mu.Unlock()
				hasData = true
			}
		}
	}

	if blocking || !hasData {
		s.Refresh(ctx)
		return
	}

	s.mu.Lock()
	already := s.refreshing
	if !already {
		s.refreshing = true
	}
	s.mu.Unlock()
	if !already {
		go func() {
			defer func() {
				s.mu.Lock()
				s.refreshing = false
				s.mu.Unlock()
			}()
			bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			s.Refresh(bgCtx)
		}()
	}
}

// Refresh downloads XMLTV feeds, maps them to Anthology's Live TV channels, and updates cache.
func (s *EPGStore) Refresh(ctx context.Context) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	channels := GetChannels(ctx)
	if len(channels) == 0 {
		return
	}

	chanMap := make(map[string]Channel, len(channels))
	keyMap := make(map[string]string, len(channels)*2)
	for _, ch := range channels {
		xmlID := strings.TrimPrefix(ch.ID, "tv:")
		if xmlID == "" {
			xmlID = ch.Key
		}
		if xmlID == "" {
			continue
		}
		chanMap[xmlID] = ch
		for _, cand := range []string{xmlID, ch.Key, ch.Name} {
			k := normEPGKey(cand)
			if k != "" {
				if _, exists := keyMap[k]; !exists {
					keyMap[k] = xmlID
				}
				if strings.HasSuffix(k, "tv") && len(k) > 3 {
					short := k[:len(k)-2]
					if _, exists := keyMap[short]; !exists {
						keyMap[short] = xmlID
					}
				}
			}
		}
	}
	for ak, tid := range explicitEPGAliases {
		if _, ok := chanMap[tid]; ok {
			keyMap[ak] = tid
		}
	}

	resolveTarget := func(rawID string, displayNames []string) string {
		cands := append([]string{rawID}, displayNames...)
		for _, c := range cands {
			k := normEPGKey(c)
			if k == "" {
				continue
			}
			if tid, ok := keyMap[k]; ok {
				return tid
			}
			if strings.HasSuffix(k, "tv") {
				if tid, ok := keyMap[k[:len(k)-2]]; ok {
					return tid
				}
			}
			if tid, ok := keyMap[k+"tv"]; ok {
				return tid
			}
		}
		return ""
	}

	urls := s.getURLs()
	type feedResult struct {
		idx int
		doc *xmlTVDoc
	}
	resCh := make(chan feedResult, len(urls))
	var wg sync.WaitGroup

	client := &http.Client{Timeout: 35 * time.Second}
	for i, u := range urls {
		wg.Add(1)
		go func(idx int, feedURL string) {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
			if err != nil {
				return
			}
			req.Header.Set("User-Agent", "Mozilla/5.0 AnthologyEPG/1.0")
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return
			}
			raw, err := io.ReadAll(io.LimitReader(resp.Body, 40*1024*1024))
			if err != nil || len(raw) < 32 {
				return
			}
			if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
				gz, err := gzip.NewReader(bytes.NewReader(raw))
				if err != nil {
					return
				}
				dec, err := io.ReadAll(io.LimitReader(gz, 80*1024*1024))
				_ = gz.Close()
				if err != nil {
					return
				}
				raw = dec
			}
			var doc xmlTVDoc
			if err := xml.Unmarshal(raw, &doc); err != nil {
				return
			}
			resCh <- feedResult{idx: idx, doc: &doc}
		}(i, u)
	}
	go func() {
		wg.Wait()
		close(resCh)
	}()

	var feeds []feedResult
	for fr := range resCh {
		feeds = append(feeds, fr)
	}
	sort.Slice(feeds, func(i, j int) bool { return feeds[i].idx < feeds[j].idx })

	// First source with most programmes per channel wins
	bestPerChannel := make(map[string][]xmlTVProg)
	for _, fr := range feeds {
		localMap := make(map[string]string)
		for _, ch := range fr.doc.Channels {
			if tid := resolveTarget(ch.ID, ch.DisplayNames); tid != "" {
				localMap[ch.ID] = tid
			}
		}
		grouped := make(map[string][]xmlTVProg)
		for _, p := range fr.doc.Programmes {
			tid := localMap[p.Channel]
			if tid == "" {
				tid = resolveTarget(p.Channel, nil)
			}
			if tid == "" || strings.TrimSpace(p.Title) == "" {
				continue
			}
			p.Channel = tid
			grouped[tid] = append(grouped[tid], p)
		}
		for tid, list := range grouped {
			if len(list) > len(bestPerChannel[tid]) {
				bestPerChannel[tid] = list
			}
		}
	}

	if len(bestPerChannel) == 0 {
		return
	}

	outDoc := xmlTVDoc{Generator: "Anthology Native Go EPG"}
	progMap := make(map[string][]EPGProgramme, len(bestPerChannel))

	keys := make([]string, 0, len(bestPerChannel))
	for k := range bestPerChannel {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, tid := range keys {
		ch := chanMap[tid]
		var icon *xmlTVIcon
		if ch.Logo != "" {
			icon = &xmlTVIcon{Src: ch.Logo}
		}
		outDoc.Channels = append(outDoc.Channels, xmlTVChannel{
			ID:           tid,
			DisplayNames: []string{ch.Name},
			Icon:         icon,
		})

		seenStart := make(map[string]bool)
		var parsedList []EPGProgramme
		for _, p := range bestPerChannel[tid] {
			if seenStart[p.Start] {
				continue
			}
			seenStart[p.Start] = true
			outDoc.Programmes = append(outDoc.Programmes, p)

			st := parseXMLTVTime(p.Start)
			et := parseXMLTVTime(p.Stop)
			if !st.IsZero() {
				if et.IsZero() {
					et = st.Add(60 * time.Minute)
				}
				parsedList = append(parsedList, EPGProgramme{
					ChannelKey:  tid,
					Title:       strings.TrimSpace(p.Title),
					Description: strings.TrimSpace(p.Desc),
					StartUnix:   st.Unix(),
					StopUnix:    et.Unix(),
					StartISO:    st.Format(time.RFC3339),
					StopISO:     et.Format(time.RFC3339),
				})
			}
		}
		sort.Slice(parsedList, func(i, j int) bool {
			return parsedList[i].StartUnix < parsedList[j].StartUnix
		})
		if len(parsedList) > 0 {
			progMap[tid] = parsedList
		}
	}

	xmlBytes, err := xml.MarshalIndent(&outDoc, "", "  ")
	if err != nil {
		return
	}
	var gzBuf bytes.Buffer
	gzBuf.WriteString(xml.Header)
	_ = gzBuf // write header inside gzip
	gzBuf.Reset()
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte(xml.Header))
	_, _ = gw.Write(xmlBytes)
	_ = gw.Close()

	gzBytes := gzBuf.Bytes()

	s.mu.Lock()
	s.guideGZ = gzBytes
	s.programmes = progMap
	s.expiresAt = time.Now().Add(12 * time.Hour)
	s.lastUpdated = time.Now().UTC().Unix()
	cacheDir := s.cacheDir
	s.mu.Unlock()

	if cacheDir != "" {
		_ = os.MkdirAll(cacheDir, 0755)
		_ = os.WriteFile(filepath.Join(cacheDir, "guide.xml.gz"), gzBytes, 0644)
	}
}

func parseGZProgrammes(rawGZ []byte) map[string][]EPGProgramme {
	gr, err := gzip.NewReader(bytes.NewReader(rawGZ))
	if err != nil {
		return nil
	}
	defer gr.Close()
	raw, err := io.ReadAll(io.LimitReader(gr, 80*1024*1024))
	if err != nil {
		return nil
	}
	var doc xmlTVDoc
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	out := make(map[string][]EPGProgramme)
	for _, p := range doc.Programmes {
		st := parseXMLTVTime(p.Start)
		if st.IsZero() {
			continue
		}
		et := parseXMLTVTime(p.Stop)
		if et.IsZero() {
			et = st.Add(60 * time.Minute)
		}
		out[p.Channel] = append(out[p.Channel], EPGProgramme{
			ChannelKey:  p.Channel,
			Title:       strings.TrimSpace(p.Title),
			Description: strings.TrimSpace(p.Desc),
			StartUnix:   st.Unix(),
			StopUnix:    et.Unix(),
			StartISO:    st.Format(time.RFC3339),
			StopISO:     et.Format(time.RFC3339),
		})
	}
	for k := range out {
		sort.Slice(out[k], func(i, j int) bool { return out[k][i].StartUnix < out[k][j].StartUnix })
	}
	return out
}

// RefreshEPG forces a synchronous reload of all active XMLTV EPG feeds and returns updated status.
func RefreshEPG(ctx context.Context) EPGStatus {
	defaultEPGStore.mu.Lock()
	defaultEPGStore.refreshing = true
	defaultEPGStore.mu.Unlock()
	defer func() {
		defaultEPGStore.mu.Lock()
		defaultEPGStore.refreshing = false
		defaultEPGStore.mu.Unlock()
	}()
	defaultEPGStore.Refresh(ctx)
	return GetEPGStatus()
}

// GetEPGStatus returns counts, active region codes, custom XMLTV URLs, and refresh state.
func GetEPGStatus() EPGStatus {
	cfg := GetExtraSourcesConfig()
	defaultEPGStore.mu.RLock()
	chCount := len(defaultEPGStore.programmes)
	totalProgs := 0
	for _, list := range defaultEPGStore.programmes {
		totalProgs += len(list)
	}
	lastUpd := defaultEPGStore.lastUpdated
	refreshing := defaultEPGStore.refreshing
	defaultEPGStore.mu.RUnlock()

	customURLs := cfg.CustomEPGURLs
	if customURLs == nil {
		customURLs = []string{}
	}
	return EPGStatus{
		ChannelsMatched: chCount,
		TotalProgrammes: totalProgs,
		ActiveRegions:   EffectiveEPGRegions(cfg),
		CustomURLs:      customURLs,
		LastUpdated:     lastUpd,
		Refreshing:      refreshing,
	}
}

// GetGuideGzip returns the prebuilt XMLTV guide.xml.gz bytes.
func GetGuideGzip(ctx context.Context) []byte {
	defaultEPGStore.EnsureLoaded(ctx, true)
	defaultEPGStore.mu.RLock()
	defer defaultEPGStore.mu.RUnlock()
	return defaultEPGStore.guideGZ
}

// GetEPGNowNext returns current and next programmes for all channels (or a single channel key/ID).
func GetEPGNowNext(ctx context.Context, filterID string) []ChannelNowNext {
	defaultEPGStore.EnsureLoaded(ctx, false)

	channels := GetChannels(ctx)
	nowUnix := time.Now().UTC().Unix()

	defaultEPGStore.mu.RLock()
	progMap := defaultEPGStore.programmes
	defaultEPGStore.mu.RUnlock()

	filterKey := strings.TrimPrefix(strings.TrimSpace(filterID), "tv:")
	var out []ChannelNowNext

	for _, ch := range channels {
		xmlID := strings.TrimPrefix(ch.ID, "tv:")
		if filterKey != "" && !strings.EqualFold(xmlID, filterKey) && !strings.EqualFold(ch.Key, filterKey) && !strings.EqualFold(ch.ID, filterID) {
			continue
		}
		list := progMap[xmlID]
		if len(list) == 0 {
			list = progMap[ch.Key]
		}
		if len(list) == 0 {
			continue
		}
		var cur, nxt *EPGProgramme
		for i := range list {
			p := list[i]
			if p.StartUnix <= nowUnix && nowUnix < p.StopUnix {
				cp := p
				cur = &cp
				if i+1 < len(list) {
					np := list[i+1]
					nxt = &np
				}
				break
			}
			if p.StartUnix > nowUnix {
				np := p
				nxt = &np
				break
			}
		}
		if cur != nil || nxt != nil {
			out = append(out, ChannelNowNext{
				ChannelID:  ch.ID,
				ChannelKey: ch.Key,
				Now:        cur,
				Next:       nxt,
			})
		}
	}
	return out
}

// EPGChannelSchedule groups a channel with its upcoming schedule for the native guide.
type EPGChannelSchedule struct {
	ChannelID   string        `json:"channel_id"`
	ChannelKey  string        `json:"channel_key"`
	ChannelName string        `json:"channel_name"`
	Group       string        `json:"group"`
	Logo        string        `json:"logo"`
	Programmes  []EPGProgramme `json:"programmes"`
}

// GetAllSchedules returns upcoming EPG rows for all channels that have guide data.
func GetAllSchedules(ctx context.Context, limit int) []EPGChannelSchedule {
	if limit <= 0 {
		limit = 20
	}
	if limit > 48 {
		limit = 48
	}
	channels := GetChannels(ctx)
	out := make([]EPGChannelSchedule, 0, len(channels))
	for _, ch := range channels {
		programmes := GetChannelSchedule(ctx, ch.ID, limit)
		if len(programmes) == 0 {
			continue
		}
		out = append(out, EPGChannelSchedule{
			ChannelID:   ch.ID,
			ChannelKey:  ch.Key,
			ChannelName: ch.Name,
			Group:       ch.CleanGroup,
			Logo:        ch.Logo,
			Programmes:  programmes,
		})
	}
	return out
}

// GetChannelSchedule returns upcoming programmes for a single channel (used in TV guide modal).
func GetChannelSchedule(ctx context.Context, channelID string, limit int) []EPGProgramme {
	defaultEPGStore.EnsureLoaded(ctx, false)
	if limit <= 0 {
		limit = 20
	}
	key := strings.TrimPrefix(strings.TrimSpace(channelID), "tv:")
	// iptv-org style ids carry a quality marker ("BNT1.bg@SD"); the guide keys never do.
	if idx := strings.IndexByte(key, '@'); idx > 0 {
		key = key[:idx]
	}
	nowUnix := time.Now().UTC().Unix()

	defaultEPGStore.mu.RLock()
	list := defaultEPGStore.programmes[key]
	if len(list) == 0 {
		lowKey := strings.ToLower(key)
		for k, v := range defaultEPGStore.programmes {
			lk := strings.ToLower(k)
			if lk == lowKey ||
				strings.TrimSuffix(lk, ".tr") == lowKey ||
				strings.TrimSuffix(lk, ".bg") == lowKey ||
				strings.TrimSuffix(lk, ".az") == lowKey ||
				strings.TrimSuffix(lk, ".cy") == lowKey ||
				strings.TrimSuffix(lowKey, ".tr") == lk ||
				strings.TrimSuffix(lowKey, ".bg") == lk ||
				strings.TrimSuffix(lowKey, ".az") == lk ||
				strings.TrimSuffix(lowKey, ".cy") == lk {
				list = v
				break
			}
		}
	}
	defaultEPGStore.mu.RUnlock()

	var out []EPGProgramme
	for _, p := range list {
		if p.StopUnix < nowUnix {
			continue
		}
		out = append(out, p)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// Unused fmt import guard
var _ = fmt.Sprintf
