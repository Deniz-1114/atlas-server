package live

import (
	"strings"
)

// iptv-org publishes one playlist per country under the same repository, so a
// country is addressed by an id rather than by a per-country row in
// builtinPresets: "iptv_<code>" always means
// https://raw.githubusercontent.com/iptv-org/iptv/master/streams/<code>.m3u.
//
// The set below is a snapshot of the plain country playlists iptv-org ships
// (no provider-split files like uk_pluto.m3u). It has to stay in step with the
// app's picker in app/src/main/java/app/atlas/server/data/IptvCountries.kt; a
// country that disappears upstream should be deleted from both, because an id
// is only accepted when it is listed here.
var iptvCountryCodes = map[string]bool{}

func init() {
	for _, code := range strings.Fields(iptvCountryCodeList) {
		iptvCountryCodes[code] = true
	}
}

const iptvCountryCodeList = `
ad ae af ag al am ao ar at au aw az ba bb bd be bf bg bh bi bj bm bn bo bq br bs bw by bz ca
cd cf cg ch ci cl cm cn co cr cu cv cw cy cz de dj dk dm do dz ec ee eg eh er es et fi fj fm
fo fr ga ge gf gh gl gm gn gp gq gr gt gu gy hk hn hr ht hu id ie il in iq ir is it jm jo jp
ke kg kh km kn kp kr kw kz la lb lc li lk lr lt lu lv ly ma mc md me mg mk ml mm mn mo mq mr
mt mu mv mw mx my mz na nc ne ng ni nl no np nz om pa pe pf pg ph pk pl pr ps pt py qa ro rs
ru rw sa sd se sg si sk sl sm sn so sr st sv sx sy td tg th tj tl tm tn tr tt tw tz ua ug uk
us uy uz va vc ve vg vi vn ws xk ye yt za zm zw
`

const iptvCountryURLBase = "https://raw.githubusercontent.com/iptv-org/iptv/master/streams/"

// iptvCountryNames is the label shown when a country playlist ships in the
// merged list. Only used for the handful of countries the app can name; the
// rest fall back to the upper-cased code, which is still recognisable.
var iptvCountryNames = map[string]string{
	"tr": "Türkiye",
	"az": "Azerbaycan",
	"bg": "Bulgaristan",
	"cy": "Kıbrıs",
	"de": "Almanya",
	"fr": "Fransa",
	"gb": "Birleşik Krallık",
	"uk": "Birleşik Krallık",
	"us": "ABD",
	"ru": "Rusya",
	"gr": "Yunanistan",
	"ro": "Romanya",
	"rs": "Sırbistan",
	"mk": "Kuzey Makedonya",
	"nl": "Hollanda",
	"it": "İtalya",
	"es": "İspanya",
	"al": "Arnavutluk",
	"ua": "Ukrayna",
	"ge": "Gürcistan",
	"iq": "Irak",
	"ir": "İran",
	"sa": "Suudi Arabistan",
	"ae": "BAE",
	"qa": "Katar",
	"pk": "Pakistan",
	"in": "Hindistan",
	"id": "Endonezya",
	"my": "Malezya",
	"kz": "Kazakistan",
	"uz": "Özbekistan",
	"kg": "Kırgızistan",
	"tj": "Tacikistan",
	"tm": "Türkmenistan",
	"sy": "Suriye",
	"lb": "Lübnan",
	"jo": "Ürdün",
	"eg": "Mısır",
	"ma": "Fas",
	"dz": "Cezayir",
	"tn": "Tunus",
	"ly": "Libya",
	"sd": "Sudan",
	"ng": "Nijerya",
	"ke": "Kenya",
	"za": "Güney Afrika",
	"ca": "Kanada",
	"mx": "Meksika",
	"br": "Brezilya",
	"ar": "Arjantin",
	"cl": "Şili",
	"co": "Kolombiya",
	"au": "Avustralya",
	"nz": "Yeni Zelanda",
	"jp": "Japonya",
	"kr": "Güney Kore",
	"cn": "Çin",
	"th": "Tayland",
	"vn": "Vietnam",
	"ph": "Filipinler",
	"sg": "Singapur",
}

// iptvCountryDisplayName names a country preset: "iptv-org Türkiye".
func iptvCountryDisplayName(code string) string {
	if name, ok := iptvCountryNames[code]; ok {
		return "iptv-org " + name
	}
	return "iptv-org " + strings.ToUpper(code)
}

// IptvCountryPresetID returns the preset id for a two-letter country code.
func IptvCountryPresetID(code string) string {
	return "iptv_" + strings.ToLower(strings.TrimSpace(code))
}

// IsIptvCountryPreset reports whether an id names an iptv-org country playlist.
func IsIptvCountryPreset(id string) bool {
	code, ok := iptvCountryCodeFromPreset(id)
	return ok && iptvCountryCodes[code]
}

func isIptvCountryPreset(id string) bool { return IsIptvCountryPreset(id) }

// IptvCountrySource builds the ExtraSource for a country preset. It reports false
// for an id that is not a known country, so an unknown id can never be turned
// into a request to some other file in the repository.
func IptvCountrySource(id string) ExtraSource {
	code, ok := iptvCountryCodeFromPreset(id)
	if !ok || !iptvCountryCodes[code] {
		return ExtraSource{}
	}
	return ExtraSource{
		ID:      IptvCountryPresetID(code),
		Name:    iptvCountryDisplayName(code),
		Kind:    "builtin",
		URL:     iptvCountryURLBase + code + ".m3u",
		Enabled: true,
	}
}

// iptvCountryCodeOf returns the country code of a country preset id, or "" for
// any other source.
func iptvCountryCodeOf(id string) string {
	code, ok := iptvCountryCodeFromPreset(id)
	if !ok || !iptvCountryCodes[code] {
		return ""
	}
	return code
}

func iptvCountryCodeFromPreset(id string) (string, bool) {
	raw := strings.TrimSpace(id)
	low := strings.ToLower(raw)
	if !strings.HasPrefix(low, "iptv_") {
		return "", false
	}
	code := low[len("iptv_"):]
	if len(code) != 2 {
		return "", false
	}
	for _, r := range code {
		if r < 'a' || r > 'z' {
			return "", false
		}
	}
	return code, true
}
