package live

import (
	"net/url"
	"regexp"
	"strings"
)

// Channel logos for the Bulgarian playlist sources.
//
// Neither iptv-org's bg.m3u nor Free-TV's playlist_bulgaria.m3u8 carries tvg-logo
// attributes, so every Bulgarian channel used to fall back to the generic Atlas
// tile. These URLs come from the iptv-org database (data/logos.csv, in_use=TRUE),
// keyed by the same tvg-id the playlists use.
//
// Only genuinely raster images are kept: rows whose format is SVG, and rows that
// claim PNG but serve a .svg path, are dropped because the Web UI, ExoPlayer and
// Android's Coil all handle SVG inconsistently. Those channels stay on the
// default tile (7 of the 85 iptv-org BG entries have no logo at all).
//
// Sources that do publish logos (the seirsanduk scraper, custom playlists) always
// win: this is only a fallback applied where the playlist left the logo empty.

// bgChannelLogos maps an iptv-org channel id (tvg-id without the @quality marker)
// to a logo URL.
var bgChannelLogos = map[string]string{
	"100AutoMotoTV.bg": "https://i.imgur.com/SZtJfOG.png",
	"78TV.bg": "https://upload.wikimedia.org/wikipedia/commons/thumb/1/1c/Seven-Eight-TV.png/960px-Seven-Eight-TV.png",
	"AgroTV.bg": "https://i.imgur.com/tPMNDtD.png",
	"AnimalPlanet.bg": "https://i.postimg.cc/pd0kmDgK/Animal-Planet-Logo-PNG12.png",
	"BNT1.bg": "https://i.imgur.com/7JU9b5j.png",
	"BNT2.bg": "https://i.imgur.com/FyTUr9Q.png",
	"BNT3.bg": "https://i.imgur.com/pPpSJ4u.png",
	"BNT4.bg": "https://i.imgur.com/Lw8b3yu.png",
	"BOXTV.bg": "https://i.imgur.com/swFzesA.png",
	"BloombergTVBulgaria.bg": "https://i.imgur.com/cHwOVqk.png",
	"BulgariaOnAir.bg": "https://i.imgur.com/mvShl7F.png",
	"CineStar1Bulgaria.bg": "https://i.imgur.com/t9vVTLH.png",
	"CineStarActionBulgaria.bg": "https://i.imgur.com/bTf7A9J.png",
	"CityTV.bg": "https://i.imgur.com/mFL452f.png",
	"CodeFashionTV.bg": "https://i.imgur.com/mVc2g64.png",
	"CodeHealthTV.bg": "https://i.imgur.com/NXBMzGV.png",
	"DSTV.bg": "https://i.imgur.com/YMgzzkf.png",
	"Diema.bg": "https://static.wikia.nocookie.net/logopedia/images/b/b2/Diema.png/revision/latest?cb=20170315162656",
	"DiemaFamily.bg": "https://i.imgur.com/SgNVY4d.png",
	"DiemaSport.bg": "https://i.imgur.com/NFsWTVp.png",
	"DiscoveryChannel.bg": "https://upload.wikimedia.org/wikipedia/commons/thumb/f/f1/2019_Discovery_logo.svg/960px-2019_Discovery_logo.svg.png",
	"DisneyChannel.bg": "https://i.imgur.com/UxrAiAe.png",
	"EuronewsBulgaria.bg": "https://i.imgur.com/RrQVoOg.png",
	"H2.bg": "https://upload.wikimedia.org/wikipedia/commons/thumb/c/c9/History2_logo_%282022%29.svg/500px-History2_logo_%282022%29.svg.png",
	"HitMixMusic.bg": "https://i.imgur.com/Gbaxq6P.png",
	"HopeChannelBulgaria.bg": "https://i.imgur.com/bxzeEML.png",
	"Kanal0.bg": "https://i.imgur.com/mycxET5.jpg",
	"KinoNova.bg": "https://i.imgur.com/hMqEY0J.png",
	"LightChannel.bg": "https://i.imgur.com/S3Fbf8T.png",
	"Live7TV.bg": "https://i.imgur.com/1VIWMNy.png",
	"MagicTV.bg": "https://i.imgur.com/n7bcrrp.png",
	"MaxOne.bg": "https://upload.wikimedia.org/wikipedia/commons/7/74/Logo_of_MAXOne.png",
	"MaxSport1.bg": "https://i.imgur.com/0ohnpql.png",
	"MaxSport2.bg": "https://i.imgur.com/33m1wPN.png",
	"MaxSport3.bg": "https://i.imgur.com/eGiGgZ2.png",
	"MaxSport4.bg": "https://i.imgur.com/7IxXX6f.png",
	"MovieStar.bg": "https://i.imgur.com/DdZH49P.png",
	"NationalGeographic.bg": "https://upload.wikimedia.org/wikipedia/commons/thumb/f/fc/Natgeologo.svg/960px-Natgeologo.svg.png",
	"NationalGeographicWild.bg": "https://upload.wikimedia.org/wikipedia/commons/thumb/2/27/National_Geographic_Wild_logo.svg/960px-National_Geographic_Wild_logo.svg.png",
	"Nickelodeon.bg": "https://i.imgur.com/E84jnP8.png",
	"Nostalgia.bg": "https://i.imgur.com/JU1dFfK.png",
	"Nova.bg": "https://i.imgur.com/WCsPSLX.png",
	"NovaNews.bg": "https://i.imgur.com/s6IryS3.png",
	"RMTV.bg": "https://rmtv.bg/img/logo.png",
	"StarChannel.bg": "https://upload.wikimedia.org/wikipedia/commons/thumb/8/89/Star_Channel_2020.svg/960px-Star_Channel_2020.svg.png",
	"StarCrime.bg": "https://upload.wikimedia.org/wikipedia/commons/thumb/4/40/Star_Crime_2023.svg/960px-Star_Crime_2023.svg.png",
	"StarLife.bg": "https://upload.wikimedia.org/wikipedia/commons/thumb/f/f9/Star_Life_2021.svg/960px-Star_Life_2021.svg.png",
	"SuperToons.bg": "https://upload.wikimedia.org/wikipedia/commons/0/02/SuperToons.png",
	"TV1.bg": "https://i.imgur.com/YLDp5u3.png",
	"TVSpravedlivaBulgariya.bg": "https://tvsb.bg/theme/images/logo.png",
	"TVZagora.bg": "https://i.imgur.com/DvBboqe.png",
	"TheVoice.bg": "https://i.imgur.com/OoJSmoj.png",
	"ThisisBulgariaHD.bg": "https://i.imgur.com/062jkXw.png",
	"TiankovFolk.bg": "https://i.imgur.com/VKY4q64.png",
	"TiankovOrientFolk.bg": "https://i.imgur.com/33LexyP.png",
	"TravelTV.bg": "https://i.imgur.com/5xllfed.png",
	"ViasatNature.bg": "https://upload.wikimedia.org/wikipedia/commons/2/24/Cropped-viasat-nature.png",
	"VivacomArena.bg": "https://i.imgur.com/M7QKnH3.png",
	"bTV.bg": "https://i.imgur.com/l47z7gw.png",
	"bTVAction.bg": "https://i.imgur.com/hGUXHuT.png",
	"bTVCinema.bg": "https://i.imgur.com/uV81rS4.png",
	"bTVComedy.bg": "https://i.imgur.com/1c6A5dO.png",
	"bTVLady.bg": "https://i.imgur.com/rXBPJ1e.png",
}

// bgLogoKey normalises a channel id or name for the logo table: no @quality
// marker, no country suffix, no trailing quality token, alphanumerics only.
// "BNT 1 HD", "tv:BNT1.bg@SD" and "bnt-1-hd" all collapse to "bnt1".
func bgLogoKey(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '@'); idx > 0 {
		s = s[:idx]
	}
	s = strings.TrimPrefix(s, "tv:")
	low := strings.ToLower(s)
	if idx := strings.IndexByte(low, '.'); idx > 0 {
		low = low[:idx]
	}
	low = bgLogoQualitySuffixRE.ReplaceAllString(low, "")
	return bgLogoNonAlnumRE.ReplaceAllString(low, "")
}

var (
	bgLogoQualitySuffixRE = regexp.MustCompile(`(?:fhd|uhd|hd|sd)$`)
	bgLogoNonAlnumRE      = regexp.MustCompile(`[^a-z0-9]+`)
)

// bgChannelLogo returns a logo URL for a channel id/name, or "" when unknown.
// Lookup order: exact id, id with the .bg country suffix, then a normalised
// match against the table keys so display names ("Nova News") also resolve.
func bgChannelLogo(keys ...string) string {
	for _, raw := range keys {
		key := strings.TrimSpace(raw)
		if key == "" {
			continue
		}
		if idx := strings.IndexByte(key, '@'); idx > 0 {
			key = key[:idx]
		}
		if u, ok := bgChannelLogos[key]; ok {
			return u
		}
		if !strings.HasSuffix(strings.ToLower(key), ".bg") {
			if u, ok := bgChannelLogos[key+".bg"]; ok {
				return u
			}
		}
	}
	for _, raw := range keys {
		if norm := bgLogoKey(raw); norm != "" {
			if u, ok := bgLogosByKey[norm]; ok {
				return u
			}
		}
	}
	return ""
}

// bgLogosByKey is the normalised index over bgChannelLogos, built once at init.
var bgLogosByKey = func() map[string]string {
	out := make(map[string]string, len(bgChannelLogos))
	for id, u := range bgChannelLogos {
		if key := bgLogoKey(id); key != "" {
			out[key] = u
		}
	}
	return out
}()

// bgChannelLogoFor resolves a logo for an already-built channel, preferring a
// playlist-provided logo and never returning a non-http value.
func bgChannelLogoFor(ch Channel) string {
	if u := strings.TrimSpace(ch.Logo); u != "" && u != DefaultLogo {
		if parsed, err := url.Parse(u); err == nil && parsed.Host != "" {
			return ""
		}
	}
	id := strings.TrimPrefix(strings.TrimSpace(ch.ID), "tv:")
	if u := bgChannelLogo(id, ch.Key, ch.Name); u != "" {
		return u
	}
	return ""
}
