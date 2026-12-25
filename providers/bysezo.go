package providers

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"anthology-dav/config"
)

type bysezoResponse struct {
	Sources   []bysezoSource  `json:"sources"`
	Tracks    []bysezoTrack   `json:"tracks"`
	Playback  *bysezoPlayback `json:"playback"`
}

type bysezoPlayback struct {
	KeyParts []string `json:"key_parts"`
	Version  any      `json:"version"`
	IV       string   `json:"iv"`
	Payload  string   `json:"payload"`
}

type bysezoSource struct {
	URL      string `json:"url"`
	Label    string `json:"label"`
	Height   int    `json:"height"`
	MIMEType string `json:"mime_type"`
}

type bysezoTrack struct {
	File  string `json:"file"`
	URL   string `json:"url"`
	Lang  string `json:"lang"`
	Label string `json:"label"`
}

func isBysezoEmbed(lowerURL string) bool {
	return strings.Contains(lowerURL, "bysezo") || strings.Contains(lowerURL, "filemoon.") || strings.Contains(lowerURL, "n1mwq.org")
}

// ExtractBysezo resolves Bysezo and FileMoon embeds, including playback metadata
// encrypted with AES-256-GCM. The same API serves the FileMoon embed IDs.
func ExtractBysezo(ctx context.Context, embedURL string) []StreamSource {
	embedURL = strings.TrimSpace(embedURL)
	if strings.HasPrefix(embedURL, "//") {
		embedURL = "https:" + embedURL
	}
	parsed, err := url.Parse(embedURL)
	if err != nil || parsed == nil {
		return nil
	}
	if parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil
	}
	segments := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	code := ""
	if len(segments) > 0 {
		code = segments[len(segments)-1]
	}
	if code == "" {
		return nil
	}

	origin := parsed.Scheme + "://" + parsed.Host
	if strings.Contains(strings.ToLower(parsed.Host), "filemoon.") {
		origin = "https://bysezoxexe.com"
	}
	requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	apiURL := origin + "/api/videos/" + url.PathEscape(code)
	headers := map[string]string{
		"Referer": parsed.String(),
		"Accept":  "application/json, text/plain, */*",
	}
	var data bysezoResponse
	if FetchJSON(requestCtx, apiURL, headers, &data) != nil || (len(data.Sources) == 0 && data.Playback == nil) {
		// Some FileMoon aliases expose the embed but not the playback API. The
		// details endpoint advertises the API origin currently serving the video.
		var details struct {
			EmbedFrameURL string `json:"embed_frame_url"`
		}
		detailsURL := apiURL + "/details"
		if FetchJSON(requestCtx, detailsURL, headers, &details) == nil && details.EmbedFrameURL != "" {
			if frame, parseErr := url.Parse(details.EmbedFrameURL); parseErr == nil && frame.Scheme != "" && frame.Host != "" {
				altOrigin := frame.Scheme + "://" + frame.Host
				var altData bysezoResponse
				if FetchJSON(requestCtx, altOrigin+"/api/videos/"+url.PathEscape(code), map[string]string{"Referer": details.EmbedFrameURL}, &altData) == nil {
					data = altData
					origin = altOrigin
				}
			}
		}
	}

	if len(data.Sources) == 0 && data.Playback != nil {
		if decrypted, ok := decryptBysezoPlayback(data.Playback); ok {
			var decoded struct {
				Sources []bysezoSource `json:"sources"`
				Tracks  []bysezoTrack  `json:"tracks"`
			}
			if json.Unmarshal(decrypted, &decoded) == nil {
				data.Sources = decoded.Sources
				if len(data.Tracks) == 0 {
					data.Tracks = decoded.Tracks
				}
			}
		}
	}
	if len(data.Sources) == 0 {
		return nil
	}

	streamHeaders := map[string]string{
		"Referer":    strings.TrimRight(origin, "/") + "/",
		"User-Agent": config.DefaultUserAgent,
	}
	subs := make([]Subtitle, 0, len(data.Tracks))
	for i, track := range data.Tracks {
		subURL := track.File
		if subURL == "" {
			subURL = track.URL
		}
		if subURL == "" {
			continue
		}
		lang := strings.ToLower(strings.TrimSpace(track.Lang))
		if len(lang) > 2 {
			lang = lang[:2]
		}
		if lang == "" {
			lang = "tr"
		}
		label := track.Label
		if label == "" {
			if strings.HasPrefix(lang, "en") {
				label = "English"
			} else {
				label = "Türkçe"
			}
		}
		format := "vtt"
		if strings.Contains(strings.ToLower(subURL), ".srt") {
			format = "srt"
		}
		subs = append(subs, Subtitle{
			ID:       fmt.Sprintf("%s_%d", lang, i),
			Language: lang,
			Label:    label,
			Format:   format,
			URL:      subURL,
			Headers:  streamHeaders,
		})
	}

	streams := make([]StreamSource, 0, len(data.Sources))
	for _, source := range data.Sources {
		if !strings.HasPrefix(strings.ToLower(source.URL), "http") {
			continue
		}
		quality := source.Label
		if quality == "" && source.Height > 0 {
			quality = strconv.Itoa(source.Height) + "p"
		}
		if quality == "" {
			quality = "1080p"
		}
		isHLS := strings.Contains(strings.ToLower(source.MIMEType), "mpegurl") || strings.Contains(strings.ToLower(source.URL), ".m3u8")
		format, title := "mp4", "Bysezo / FileMoon • "
		if isHLS {
			format = "hls"
		}
		streams = append(streams, StreamSource{
			Name:      "Bysezo / FileMoon",
			Title:     title + quality + " " + strings.ToUpper(format),
			URL:       source.URL,
			Quality:   quality,
			Format:    format,
			IsHLS:     isHLS,
			AudioType: DetectAudioType(embedURL),
			Headers:   streamHeaders,
			Subtitles: subs,
		})
	}
	return streams
}

func decryptBysezoPlayback(playback *bysezoPlayback) ([]byte, bool) {
	if playback == nil || len(playback.KeyParts) == 0 {
		return nil, false
	}
	version := 0
	switch v := playback.Version.(type) {
	case float64:
		version = int(v)
	case string:
		version, _ = strconv.Atoi(v)
	}
	parts := playback.KeyParts
	if version >= 1 && version <= 20 && version-1 < len(parts) && 30-version >= 0 && 30-version < len(parts) && parts[version-1] != "" && parts[30-version] != "" {
		parts = []string{parts[version-1], parts[30-version]}
	}
	var key []byte
	for _, part := range parts {
		decoded, err := decodeBase64URL(part)
		if err != nil {
			return nil, false
		}
		key = append(key, decoded...)
	}
	iv, err := decodeBase64URL(playback.IV)
	if err != nil {
		return nil, false
	}
	payload, err := decodeBase64URL(playback.Payload)
	if err != nil {
		return nil, false
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, false
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(iv) != gcm.NonceSize() {
		return nil, false
	}
	plain, err := gcm.Open(nil, iv, payload, nil)
	return plain, err == nil
}

func decodeBase64URL(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	if decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(value, "=")); err == nil {
		return decoded, nil
	}
	if decoded, err := base64.URLEncoding.DecodeString(value); err == nil {
		return decoded, nil
	}
	if decoded, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "=")); err == nil {
		return decoded, nil
	}
	return base64.StdEncoding.DecodeString(value)
}
