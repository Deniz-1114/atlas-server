package providers

import "testing"

func TestParseYouTubePlayerResponsePrefersHLS(t *testing.T) {
	body := []byte(`{"videoDetails":{"title":"Live event"},"streamingData":{"hlsManifestUrl":"https://manifest.googlevideo.com/live.m3u8","formats":[{"url":"https://rr.googlevideo.com/video.mp4","height":720}]}}`)
	source := parseYouTubePlayerResponse(body, "test-agent")
	if source == nil || source.Format != "hls" || source.URL != "https://manifest.googlevideo.com/live.m3u8" {
		t.Fatalf("unexpected HLS source: %#v", source)
	}
	if source.Headers["User-Agent"] != "test-agent" {
		t.Fatalf("source user-agent = %q", source.Headers["User-Agent"])
	}
}

func TestParseYouTubePlayerResponseSelectsHighestDirectFormat(t *testing.T) {
	body := []byte(`{"videoDetails":{"title":"A video"},"streamingData":{"formats":[{"url":"https://rr.googlevideo.com/360.mp4","qualityLabel":"360p","height":360},{"url":"https://rr.googlevideo.com/720.mp4","qualityLabel":"720p","height":720}]}}`)
	source := parseYouTubePlayerResponse(body, "test-agent")
	if source == nil || source.Format != "mp4" || source.Quality != "720p" || source.URL != "https://rr.googlevideo.com/720.mp4" {
		t.Fatalf("unexpected direct source: %#v", source)
	}
}

func TestParseYouTubePlayerResponseRejectsNoPlayableFormats(t *testing.T) {
	if source := parseYouTubePlayerResponse([]byte(`{"streamingData":{"formats":[{"signatureCipher":"encrypted"}]}}`), "test-agent"); source != nil {
		t.Fatalf("expected no source, got %#v", source)
	}
}

func TestFindYouTubeBrowseID(t *testing.T) {
	input := map[string]any{
		"navigationEndpoint": map[string]any{
			"browseEndpoint": map[string]any{"browseId": "UC0123456789012345678901"},
		},
	}
	if got := findYouTubeBrowseID(input); got != "UC0123456789012345678901" {
		t.Fatalf("browse ID = %q", got)
	}
	if got := findYouTubeBrowseID(map[string]any{"browseId": "not-a-channel"}); got != "" {
		t.Fatalf("unexpected browse ID %q", got)
	}
}
