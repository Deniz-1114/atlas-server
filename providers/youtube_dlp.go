package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

var ErrYouTubeDLPNotInstalled = errors.New("yt-dlp is not installed; install yt-dlp and make it available on PATH")

const maxYouTubeDLPOutput = 12 << 20

// YouTubeDLPResult contains the video title and browser-ready stream candidates
// returned by yt-dlp. Only formats directly playable by Atlas's HTML video player
// are included (progressive MP4 or HLS).
type YouTubeDLPResult struct {
	Title   string
	Sources []StreamSource
}

func youtubeDLPVideoDate(uploadDate string, timestamp, releaseTimestamp int64) time.Time {
	if releaseTimestamp > 0 {
		return time.Unix(releaseTimestamp, 0).UTC()
	}
	if timestamp > 0 {
		return time.Unix(timestamp, 0).UTC()
	}
	if uploadDate != "" {
		if parsed, err := time.ParseInLocation("20060102", uploadDate, time.UTC); err == nil {
			return parsed
		}
	}
	return time.Time{}
}

type ytDLPFormat struct {
	URL          string            `json:"url"`
	FormatID     string            `json:"format_id"`
	Format       string            `json:"format"`
	Ext          string            `json:"ext"`
	Protocol     string            `json:"protocol"`
	Quality      string            `json:"quality"`
	QualityLabel string            `json:"quality_label"`
	FormatNote   string            `json:"format_note"`
	Language     string            `json:"language"`
	Height       int               `json:"height"`
	VCodec       string            `json:"vcodec"`
	ACodec       string            `json:"acodec"`
	HTTPHeaders  map[string]string `json:"http_headers"`
}

type ytDLPVideoInfo struct {
	ID          string            `json:"id"`
	Title       string            `json:"title"`
	URL         string            `json:"url"`
	Ext         string            `json:"ext"`
	Protocol    string            `json:"protocol"`
	Quality     string            `json:"quality"`
	QualityLabel string           `json:"quality_label"`
	FormatNote  string            `json:"format_note"`
	Language    string            `json:"language"`
	Height      int               `json:"height"`
	VCodec      string            `json:"vcodec"`
	ACodec      string            `json:"acodec"`
	HTTPHeaders map[string]string `json:"http_headers"`
	Formats     []ytDLPFormat     `json:"formats"`
	Entries     []ytDLPVideoInfo  `json:"entries"`
	Channel     string            `json:"channel"`
	Uploader    string            `json:"uploader"`
	ChannelID   string            `json:"channel_id"`
	UploaderID      string            `json:"uploader_id"`
	ChannelThumbnail string            `json:"channel_thumbnail"`
	Thumbnail       string            `json:"thumbnail"`
	Thumbnails  []struct {
		URL string `json:"url"`
	} `json:"thumbnails"`
	Duration         float64 `json:"duration"`
	UploadDate       string  `json:"upload_date"`
	Timestamp        int64   `json:"timestamp"`
	ReleaseTimestamp int64   `json:"release_timestamp"`
}

// ResolveYouTubeDLP asks yt-dlp for the available formats and keeps only direct
// MP4-with-audio and HLS sources that Atlas can proxy to the in-page video player.
func ResolveYouTubeDLP(ctx context.Context, videoID string) (*YouTubeDLPResult, error) {
	videoID = ExtractYouTubeID(videoID)
	if !validYouTubeDLPVideoID(videoID) {
		return nil, fmt.Errorf("invalid YouTube video ID")
	}
	watchURL := "https://www.youtube.com/watch?v=" + videoID
	body, err := runYouTubeDLP(ctx, watchURL, false)
	if err != nil {
		return nil, err
	}
	var info ytDLPVideoInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("yt-dlp returned invalid video metadata")
	}
	sources := parseYouTubeDLPFormats(info)
	if len(sources) == 0 {
		return nil, fmt.Errorf("yt-dlp found no directly playable MP4 or HLS formats")
	}
	return &YouTubeDLPResult{Title: info.Title, Sources: sources}, nil
}

// SearchYouTubeDLP performs YouTube search through yt-dlp's ytsearch extractor.
func SearchYouTubeDLP(ctx context.Context, query string, limit int) ([]YouTubeSearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" || len(query) > 160 {
		return []YouTubeSearchResult{}, nil
	}
	if limit < 1 {
		limit = 12
	}
	if limit > 25 {
		limit = 25
	}
	searchURL := fmt.Sprintf("ytsearch%d:%s", limit, query)
	body, err := runYouTubeDLP(ctx, searchURL, true)
	if err != nil {
		return nil, err
	}
	var info ytDLPVideoInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("yt-dlp returned invalid search results")
	}
	results := make([]YouTubeSearchResult, 0, len(info.Entries))
	for _, entry := range info.Entries {
		if !validYouTubeDLPVideoID(entry.ID) {
			continue
		}
		channel := entry.Channel
		if channel == "" {
			channel = entry.Uploader
		}
		channelID := entry.ChannelID
		if channelID == "" {
			channelID = entry.UploaderID
		}
		thumbnail := entry.Thumbnail
		if thumbnail == "" && len(entry.Thumbnails) > 0 {
			thumbnail = entry.Thumbnails[len(entry.Thumbnails)-1].URL
		}
		results = append(results, YouTubeSearchResult{
			VideoID: entry.ID, Title: entry.Title, Channel: channel,
			ChannelID: channelID, ChannelThumbnail: entry.ChannelThumbnail, Duration: formatYouTubeDLPDuration(entry.Duration),
			DurationSec: youtubeDLPDurationSeconds(entry.Duration), Thumbnail: thumbnail,
			PublishedAt: youtubeDLPVideoDate(entry.UploadDate, entry.Timestamp, entry.ReleaseTimestamp),
		})
	}
	return results, nil
}

func runYouTubeDLP(ctx context.Context, target string, flatPlaylist bool) ([]byte, error) {
	binary := strings.TrimSpace(os.Getenv("ATLAS_YTDLP_PATH"))
	if binary == "" {
		binary = "yt-dlp"
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		return nil, ErrYouTubeDLPNotInstalled
	}
	args := []string{
		"--ignore-config", "--no-warnings", "--no-progress",
		"--dump-single-json", "--skip-download", "--no-cache-dir", "--no-plugin-dirs",
		"--js-runtimes", "node",
	}
	if flatPlaylist {
		args = append(args, "--flat-playlist")
	} else {
		args = append(args, "--no-playlist", "--no-check-formats")
	}
	// Optionally point at a mounted Netscape-format cookie file, as supported by yt-dlp.
	if cookiesFile := strings.TrimSpace(os.Getenv("ATLAS_YOUTUBE_COOKIES_FILE")); cookiesFile != "" {
		args = append(args, "--cookies", cookiesFile)
	}
	args = append(args, "--", target)

	cmd := exec.CommandContext(ctx, path, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedBuffer{buffer: &stdout, limit: maxYouTubeDLPOutput}
	cmd.Stderr = &limitedBuffer{buffer: &stderr, limit: 256 << 10}
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("yt-dlp timed out while resolving YouTube")
		}
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			detail = strings.ReplaceAll(detail, "\n", " ")
			if len(detail) > 300 {
				detail = detail[:300]
			}
			return nil, fmt.Errorf("yt-dlp could not resolve this YouTube request: %s", detail)
		}
		return nil, fmt.Errorf("yt-dlp could not resolve this YouTube request")
	}
	return stdout.Bytes(), nil
}

type limitedBuffer struct {
	buffer *bytes.Buffer
	limit  int
}

func (w *limitedBuffer) Write(p []byte) (int, error) {
	if w.buffer.Len()+len(p) > w.limit {
		return 0, fmt.Errorf("yt-dlp output exceeded size limit")
	}
	return w.buffer.Write(p)
}

func parseYouTubeDLPFormats(info ytDLPVideoInfo) []StreamSource {
	formats := append([]ytDLPFormat(nil), info.Formats...)
	if info.URL != "" {
		formats = append(formats, ytDLPFormat{
			URL: info.URL, Ext: info.Ext, Protocol: info.Protocol,
			Quality: info.Quality, QualityLabel: info.QualityLabel,
			FormatNote: info.FormatNote, Language: info.Language, Height: info.Height,
			VCodec: info.VCodec, ACodec: info.ACodec,
			HTTPHeaders: info.HTTPHeaders,
		})
	}
	sort.SliceStable(formats, func(i, j int) bool {
		originalI := strings.Contains(strings.ToLower(formats[i].FormatNote), "original")
		originalJ := strings.Contains(strings.ToLower(formats[j].FormatNote), "original")
		if originalI != originalJ {
			return originalI
		}
		return formats[i].Height > formats[j].Height
	})

	seen := make(map[string]bool)
	sources := make([]StreamSource, 0, 8)
	for _, format := range formats {
		if format.URL == "" || format.VCodec == "none" || format.ACodec == "none" || seen[format.URL] {
			continue
		}
		protocol := strings.ToLower(format.Protocol)
		if strings.Contains(protocol, "dash") {
			continue
		}
		isHLS := strings.Contains(protocol, "m3u8") || strings.Contains(strings.ToLower(format.URL), ".m3u8")
		if !isHLS && !strings.EqualFold(format.Ext, "mp4") {
			continue
		}
		quality := format.QualityLabel
		if quality == "" {
			quality = format.FormatNote
		}
		if quality == "" && format.Height > 0 {
			quality = strconv.Itoa(format.Height) + "p"
		}
		if quality == "" {
			quality = "Auto"
		}
		streamFormat := "mp4"
		if isHLS {
			streamFormat = "hls"
		}
		name := "YouTube " + quality
		audioType := AudioTypeUnknown
		if strings.Contains(strings.ToLower(format.FormatNote), "original") {
			audioType = AudioTypeOriginal
		}
		sources = append(sources, StreamSource{
			Name: name, Title: info.Title + " • " + quality, URL: format.URL,
			Quality: quality, Format: streamFormat, IsHLS: isHLS,
			AudioType: audioType, AudioLang: format.Language,
			Headers: filterYouTubeDLPHeaders(format.HTTPHeaders),
		})
		seen[format.URL] = true
		if len(sources) == 12 {
			break
		}
	}
	return prioritizeOriginalYouTubeSources(sources)
}

func filterYouTubeDLPHeaders(headers map[string]string) map[string]string {
	allowed := map[string]bool{
		"accept": true, "accept-language": true, "origin": true,
		"referer": true, "user-agent": true,
	}
	filtered := make(map[string]string)
	for key, value := range headers {
		if allowed[strings.ToLower(key)] && strings.TrimSpace(value) != "" {
			filtered[key] = value
		}
	}
	return filtered
}

func youtubeDLPDurationSeconds(seconds float64) int {
	if seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0
	}
	return int(math.Round(seconds))
}

func formatYouTubeDLPDuration(seconds float64) string {
	total := youtubeDLPDurationSeconds(seconds)
	if total == 0 {
		return ""
	}
	if total >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", total/3600, (total%3600)/60, total%60)
	}
	return fmt.Sprintf("%d:%02d", total/60, total%60)
}

func validYouTubeDLPVideoID(id string) bool {
	if len(id) != 11 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}
