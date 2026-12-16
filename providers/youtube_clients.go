package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"anthology-dav/config"
)

// TubeHaus resolves streams by asking YouTube's own player API as clients that
// currently return ordinary stream URLs. Keep the identity and client headers
// coherent: YouTube uses all of them when deciding what formats to return.
type youtubePlayerClient struct {
	name    string
	version string
	id      string
	ua      string
	fields  map[string]any
}

// Keep metadata labels stable, but do not use the client's locale as the audio
// preference. Audio selection below prioritizes YouTube's explicitly marked
// original track, regardless of its language.
const (
	youtubeMetadataLanguage = "en"
	youtubeMetadataRegion   = "US"
	youtubeAcceptLanguage   = "en-US,en;q=0.9"
)

var tubeHausPlayerClients = []youtubePlayerClient{
	{
		name: "VISIONOS", version: "1.02", id: "101",
		ua: "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_7_3) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15",
		fields: map[string]any{
			"deviceMake": "Apple", "deviceModel": "RealityDevice17,1",
			"osName": "visionOS", "osVersion": "26.5.23O471",
		},
	},
	{
		name: "IOS_PRODUCER", version: "0.147.945", id: "92",
		ua: "com.google.ios.youtubeproducer/0.147.945 (iPhone16,2; U; CPU iOS 18_3_2 like Mac OS X;)",
		fields: map[string]any{
			"deviceMake": "Apple", "deviceModel": "iPhone16,2",
			"osName": "iPhone", "osVersion": "18.3.2.22D82",
		},
	},
}

var youtubeVisitorDataRE = regexp.MustCompile(`"VISITOR_DATA"\s*:\s*"([^"]{20,})"`)

var youtubeVisitorCache struct {
	sync.Mutex
	value  string
	validTo time.Time
}

// ExtractYouTubePlayerClientStreams asks YouTube's player endpoint directly,
// trying the visionOS and iOS Producer clients in order. Those clients can
// return direct MP4 formats or an HLS manifest without yt-dlp.
func ExtractYouTubePlayerClientStreams(ctx context.Context, videoIDOrURL string) []StreamSource {
	videoID := ExtractYouTubeID(videoIDOrURL)
	if !validYouTubeDLPVideoID(videoID) {
		return nil
	}

	visitor := youtubeVisitorData(ctx)
	key := config.RemoteString("urls.youtube.innertube_key", "AIzaSyAO_FJ2SlqU8Q4STEHLGCilw_Y9_11qcW8")
	var out []StreamSource
	var lastFailure string
	seen := make(map[string]bool)
	for _, client := range tubeHausPlayerClients {
		attemptCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		payload := map[string]any{
			"context": map[string]any{"client": map[string]any{
				"clientName": client.name, "clientVersion": client.version,
				"hl": youtubeMetadataLanguage, "gl": youtubeMetadataRegion, "userAgent": client.ua,
			}},
			"videoId": videoID, "contentCheckOk": true, "racyCheckOk": true,
		}
		clientContext := payload["context"].(map[string]any)["client"].(map[string]any)
		for name, value := range client.fields {
			clientContext[name] = value
		}
		if visitor != "" {
			clientContext["visitorData"] = visitor
		}
		headers := map[string]string{
			"User-Agent": client.ua,
			"Origin": "https://www.youtube.com",
			"Referer": "https://www.youtube.com/",
			"Accept-Language": youtubeAcceptLanguage,
			"X-YouTube-Client-Name": client.id,
			"X-YouTube-Client-Version": client.version,
		}
		if visitor != "" {
			headers["X-Goog-Visitor-Id"] = visitor
		}
		body, status, err := PostJSON(attemptCtx, "https://www.youtube.com/youtubei/v1/player?key="+key, payload, headers)
		cancel()
		if err != nil {
			lastFailure = fmt.Sprintf("%s request failed: %v", client.name, err)
			continue
		}
		if status != http.StatusOK {
			lastFailure = fmt.Sprintf("%s returned HTTP %d", client.name, status)
			continue
		}
		for _, source := range parseYouTubeClientPlayerResponse(body, client, videoID) {
			if source.URL != "" && !seen[source.URL] {
				seen[source.URL] = true
				out = append(out, source)
			}
		}
		if len(out) > 0 {
			break
		}
		var info struct {
			PlayabilityStatus struct {
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"playabilityStatus"`
		}
		if json.Unmarshal(body, &info) == nil {
			lastFailure = fmt.Sprintf("%s returned no direct formats (%s: %s)", client.name, info.PlayabilityStatus.Status, info.PlayabilityStatus.Reason)
		} else {
			lastFailure = fmt.Sprintf("%s returned invalid player JSON", client.name)
		}
	}
	if len(out) == 0 && lastFailure != "" {
		if len(lastFailure) > 240 {
			lastFailure = lastFailure[:240]
		}
		log.Printf("YouTube player-client stream resolution failed for %s: %s", videoID, lastFailure)
	}
	return out
}

func youtubeVisitorData(ctx context.Context) string {
	youtubeVisitorCache.Lock()
	defer youtubeVisitorCache.Unlock()
	if youtubeVisitorCache.value != "" && time.Now().Before(youtubeVisitorCache.validTo) {
		return youtubeVisitorCache.value
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	body, status, _, _, err := FetchBytes(fetchCtx, http.MethodGet,
		"https://www.youtube.com/?hl=en&gl=US&persist_gl=1&persist_hl=1",
		map[string]string{
			"User-Agent": tubeHausPlayerClients[0].ua,
			"Accept-Language": youtubeAcceptLanguage,
		}, nil)
	if err != nil || status != http.StatusOK {
		return ""
	}
	match := youtubeVisitorDataRE.FindSubmatch(body)
	if len(match) != 2 {
		return ""
	}
	var visitor string
	if json.Unmarshal(append([]byte{'"'}, append(match[1], '"')...), &visitor) != nil {
		visitor = string(match[1])
	}
	youtubeVisitorCache.value = visitor
	youtubeVisitorCache.validTo = time.Now().Add(7 * 24 * time.Hour)
	return visitor
}

type youtubeClientAudioTrack struct {
	ID             string `json:"id"`
	DisplayName    string `json:"displayName"`
	AudioIsDefault bool   `json:"audioIsDefault"`
}

type youtubeClientFormat struct {
	URL          string                 `json:"url"`
	MimeType     string                 `json:"mimeType"`
	QualityLabel string                 `json:"qualityLabel"`
	Height       int                    `json:"height"`
	FPS          int                    `json:"fps"`
	Bitrate      int                    `json:"bitrate"`
	AudioTrack   youtubeClientAudioTrack `json:"audioTrack"`
}

type youtubeClientPlayerResponse struct {
	PlayabilityStatus struct {
		Status string `json:"status"`
	} `json:"playabilityStatus"`
	VideoDetails struct {
		VideoID string `json:"videoId"`
		Title   string `json:"title"`
	} `json:"videoDetails"`
	StreamingData struct {
		HLSManifestURL string                 `json:"hlsManifestUrl"`
		Formats        []youtubeClientFormat `json:"formats"`
		AdaptiveFormats []youtubeClientFormat `json:"adaptiveFormats"`
	} `json:"streamingData"`
}

func parseYouTubeClientPlayerResponse(body []byte, client youtubePlayerClient, expectedVideoID string) []StreamSource {
	var response youtubeClientPlayerResponse
	if json.Unmarshal(body, &response) != nil || response.PlayabilityStatus.Status != "OK" ||
		(response.VideoDetails.VideoID != "" && response.VideoDetails.VideoID != expectedVideoID) {
		return nil
	}
	headers := map[string]string{
		"User-Agent": client.ua,
		"Origin": "https://www.youtube.com",
		"Referer": "https://www.youtube.com/",
		"Accept-Language": youtubeAcceptLanguage,
	}
	var sources []StreamSource
	if response.StreamingData.HLSManifestURL != "" {
		sources = append(sources, StreamSource{
			Name: "YouTube " + client.name + " HLS",
			Title: response.VideoDetails.Title + " • HLS",
			URL: response.StreamingData.HLSManifestURL,
			Quality: "Auto", Format: "hls", IsHLS: true, Headers: headers,
		})
	}

	// `formats` are progressive (video and audio in one file). Adaptive video
	// and audio tracks are separate and cannot be handed to Atlas's HTML video
	// element as a single source, so only accept a combined adaptive entry.
	formats := append([]youtubeClientFormat(nil), response.StreamingData.Formats...)
	for _, format := range response.StreamingData.AdaptiveFormats {
		if formatHasVideoAndAudio(format.MimeType) {
			formats = append(formats, format)
		}
	}
	sort.SliceStable(formats, func(i, j int) bool {
		originalI := youtubeClientTrackIsOriginal(formats[i].AudioTrack)
		originalJ := youtubeClientTrackIsOriginal(formats[j].AudioTrack)
		if originalI != originalJ {
			return originalI
		}
		return formats[i].Height > formats[j].Height
	})
	seen := make(map[string]bool)
	for _, format := range formats {
		if format.URL == "" || seen[format.URL] || !strings.HasPrefix(strings.ToLower(format.MimeType), "video/") {
			continue
		}
		if !strings.Contains(strings.ToLower(format.MimeType), "mp4") {
			continue
		}
		quality := format.QualityLabel
		if quality == "" && format.Height > 0 {
			quality = strconv.Itoa(format.Height) + "p"
		}
		if quality == "" {
			quality = "Auto"
		}
		audioType := AudioTypeUnknown
		audioLanguage := youtubeClientTrackLanguage(format.AudioTrack.ID)
		if youtubeClientTrackIsOriginal(format.AudioTrack) {
			audioType = AudioTypeOriginal
		}
		sources = append(sources, StreamSource{
			Name: "YouTube " + client.name + " " + quality,
			Title: response.VideoDetails.Title + " • " + quality,
			URL: format.URL, Quality: quality, Format: "mp4", Headers: headers,
			AudioType: audioType, AudioLang: audioLanguage,
		})
		seen[format.URL] = true
	}
	return prioritizeOriginalYouTubeSources(sources)
}

func youtubeClientTrackIsOriginal(track youtubeClientAudioTrack) bool {
	return strings.Contains(strings.ToLower(track.DisplayName), "original") || strings.Contains(strings.ToLower(track.ID), "original")
}

func youtubeClientTrackLanguage(trackID string) string {
	language, _, _ := strings.Cut(trackID, ".")
	return strings.TrimSpace(language)
}

func prioritizeOriginalYouTubeSources(sources []StreamSource) []StreamSource {
	if len(sources) < 2 {
		return sources
	}
	prioritized := make([]StreamSource, 0, len(sources))
	remaining := make([]StreamSource, 0, len(sources))
	for _, source := range sources {
		if source.AudioType == AudioTypeOriginal {
			prioritized = append(prioritized, source)
		} else {
			remaining = append(remaining, source)
		}
	}
	return append(prioritized, remaining...)
}

func formatHasVideoAndAudio(mimeType string) bool {
	mimeType = strings.ToLower(mimeType)
	return strings.HasPrefix(mimeType, "video/") &&
		(strings.Contains(mimeType, "mp4a") || strings.Contains(mimeType, "opus") || strings.Contains(mimeType, "vorbis"))
}
