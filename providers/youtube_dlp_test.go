package providers

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestParseYouTubeDLPFormatsKeepsPlayableProgressiveAndHLS(t *testing.T) {
	info := ytDLPVideoInfo{
		Title: "Example video",
		Formats: []ytDLPFormat{
			{URL: "https://rr.googlevideo.com/video-1080.mp4", Ext: "mp4", Protocol: "https", Height: 1080, VCodec: "avc1", ACodec: "mp4a", HTTPHeaders: map[string]string{"User-Agent": "yt-dlp", "Cookie": "must-not-forward"}},
			{URL: "https://rr.googlevideo.com/video-1440.webm", Ext: "webm", Protocol: "https", Height: 1440, VCodec: "vp9", ACodec: "none"},
			{URL: "https://rr.googlevideo.com/video-720.m3u8", Ext: "mp4", Protocol: "m3u8_native", Height: 720, VCodec: "avc1", ACodec: "mp4a"},
			{URL: "https://rr.googlevideo.com/video-dash.mp4", Ext: "mp4", Protocol: "http_dash_segments", Height: 2160, VCodec: "av01", ACodec: "mp4a"},
		},
	}

	got := parseYouTubeDLPFormats(info)
	if len(got) != 2 {
		t.Fatalf("expected progressive MP4 and HLS only, got %#v", got)
	}
	if got[0].Quality != "1080p" || got[0].Format != "mp4" || got[0].IsHLS {
		t.Errorf("unexpected MP4 source: %#v", got[0])
	}
	if got[1].Quality != "720p" || got[1].Format != "hls" || !got[1].IsHLS {
		t.Errorf("unexpected HLS source: %#v", got[1])
	}
	if _, exists := got[0].Headers["Cookie"]; exists {
		t.Error("sensitive cookie header should not be forwarded to the browser proxy")
	}
	if got[0].Headers["User-Agent"] != "yt-dlp" {
		t.Errorf("expected yt-dlp User-Agent to be preserved, got %#v", got[0].Headers)
	}
}

func TestParseYouTubeDLPFormatsSupportsSingleDirectResult(t *testing.T) {
	got := parseYouTubeDLPFormats(ytDLPVideoInfo{
		Title: "Direct",
		URL: "https://rr.googlevideo.com/video.mp4",
		Ext: "mp4", Protocol: "https", Height: 360,
		VCodec: "avc1", ACodec: "mp4a",
	})
	if len(got) != 1 || got[0].Quality != "360p" {
		t.Fatalf("unexpected direct format result: %#v", got)
	}
}

func TestParseYouTubeDLPFormatsPrioritizesOriginalAudio(t *testing.T) {
	info := ytDLPVideoInfo{
		Title: "Multi-language video",
		Formats: []ytDLPFormat{
			{URL: "https://rr.googlevideo.com/english-720.mp4", Ext: "mp4", Protocol: "https", Height: 720, VCodec: "avc1", ACodec: "mp4a", FormatNote: "English", Language: "en"},
			{URL: "https://rr.googlevideo.com/turkish-original-360.mp4", Ext: "mp4", Protocol: "https", Height: 360, VCodec: "avc1", ACodec: "mp4a", FormatNote: "Turkish (Original)", Language: "tr"},
		},
	}
	sources := parseYouTubeDLPFormats(info)
	if len(sources) != 2 || sources[0].URL != "https://rr.googlevideo.com/turkish-original-360.mp4" || sources[0].AudioType != AudioTypeOriginal || sources[0].AudioLang != "tr" {
		t.Fatalf("original audio was not prioritized: %#v", sources)
	}
}

func TestYouTubeDLPResolversParseJSONFromConfiguredBinary(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "fake-yt-dlp")
	script := `#!/bin/sh
case "$*" in
  *ytsearch*) printf '%s' '{"entries":[{"id":"abcdefghijk","title":"Search result","channel":"Creator","channel_id":"UC0123456789012345678901","duration":65.4,"upload_date":"20250102","thumbnail":"https://i.ytimg.com/example.jpg"}]}' ;;
  *) printf '%s' '{"id":"abcdefghijk","title":"Resolved video","formats":[{"url":"https://rr.googlevideo.com/videoplayback?itag=18","ext":"mp4","protocol":"https","height":360,"vcodec":"avc1","acodec":"mp4a"}]}' ;;
esac
`
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ATLAS_YTDLP_PATH", binary)

	results, err := SearchYouTubeDLP(context.Background(), "some query", 5)
	if err != nil {
		t.Fatalf("SearchYouTubeDLP returned error: %v", err)
	}
	if len(results) != 1 || results[0].VideoID != "abcdefghijk" || results[0].Thumbnail != "https://i.ytimg.com/example.jpg" || results[0].DurationSec != 65 || results[0].PublishedAt.Format("2006-01-02") != "2025-01-02" {
		t.Fatalf("unexpected search results: %#v", results)
	}

	resolved, err := ResolveYouTubeDLP(context.Background(), "abcdefghijk")
	if err != nil {
		t.Fatalf("ResolveYouTubeDLP returned error: %v", err)
	}
	if resolved.Title != "Resolved video" || len(resolved.Sources) != 1 || resolved.Sources[0].Quality != "360p" {
		t.Fatalf("unexpected resolved video: %#v", resolved)
	}
}

func TestFormatYouTubeDLPDuration(t *testing.T) {
	for _, test := range []struct {
		seconds float64
		want    string
	}{
		{0, ""}, {59.6, "1:00"}, {125, "2:05"}, {3661, "1:01:01"},
	} {
		if got := formatYouTubeDLPDuration(test.seconds); got != test.want {
			t.Errorf("formatYouTubeDLPDuration(%v) = %q, want %q", test.seconds, got, test.want)
		}
	}
}
