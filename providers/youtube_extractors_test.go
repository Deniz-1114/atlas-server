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

func TestParseYouTubeClientPlayerResponsePrefersDirectHLSAndProgressiveFormats(t *testing.T) {
	client := tubeHausPlayerClients[0]
	body := []byte(`{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"abcdefghijk","title":"TubeHaus-style"},"streamingData":{"hlsManifestUrl":"https://manifest.googlevideo.com/live.m3u8","formats":[{"url":"https://rr.googlevideo.com/720.mp4","mimeType":"video/mp4; codecs=\"avc1.64001F, mp4a.40.2\"","qualityLabel":"720p","height":720}],"adaptiveFormats":[{"url":"https://rr.googlevideo.com/video-only.mp4","mimeType":"video/mp4; codecs=\"avc1.64001F\"","height":1080},{"url":"https://rr.googlevideo.com/audio-only.mp4","mimeType":"audio/mp4; codecs=\"mp4a.40.2\""}]}}`)
	sources := parseYouTubeClientPlayerResponse(body, client, "abcdefghijk")
	if len(sources) != 2 || sources[0].Format != "hls" || sources[1].Quality != "720p" {
		t.Fatalf("expected HLS and progressive MP4 only, got %#v", sources)
	}
	if sources[0].Headers["User-Agent"] != client.ua {
		t.Errorf("HLS User-Agent = %q, want %q", sources[0].Headers["User-Agent"], client.ua)
	}
}

func TestParseYouTubeClientPlayerResponseRejectsWrongVideoAndSplitTracks(t *testing.T) {
	client := tubeHausPlayerClients[0]
	body := []byte(`{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"wrongvideo1","title":"Wrong"},"streamingData":{"adaptiveFormats":[{"url":"https://rr.googlevideo.com/video-only.mp4","mimeType":"video/mp4; codecs=\"avc1.64001F\"","height":1080}]}}`)
	if sources := parseYouTubeClientPlayerResponse(body, client, "abcdefghijk"); len(sources) != 0 {
		t.Fatalf("expected mismatched/split stream response to be rejected, got %#v", sources)
	}
}

func TestParseYouTubePublishedText(t *testing.T) {
	for _, text := range []string{"2 days ago", "2 gün önce", "1 month ago", "1 yıl önce"} {
		if got := parseYouTubePublishedText(text); got.IsZero() { t.Errorf("could not parse relative upload time %q", text) }
	}
}

func TestExtractYouTubeChannelThumbnail(t *testing.T) {
	renderer := map[string]any{
		"channelThumbnailSupportedRenderers": map[string]any{
			"channelThumbnailWithLinkRenderer": map[string]any{
				"thumbnail": map[string]any{
					"thumbnails": []any{
						map[string]any{"url": "https://yt3.googleusercontent.com/avatar=s32"},
						map[string]any{"url": "https://yt3.googleusercontent.com/avatar=s88"},
					},
				},
			},
		},
	}
	if got := extractYouTubeChannelThumbnail(renderer); got != "https://yt3.googleusercontent.com/avatar=s88" {
		t.Fatalf("channel thumbnail = %q", got)
	}
	if got := extractYouTubeChannelThumbnail(map[string]any{}); got != "" {
		t.Fatalf("missing channel avatar = %q", got)
	}
}

func TestYouTubeClientPlayerResponsePrioritizesOriginalAudio(t *testing.T) {
	client := tubeHausPlayerClients[0]
	body := []byte(`{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"abcdefghijk","title":"Multi-language video"},"streamingData":{"hlsManifestUrl":"https://manifest.googlevideo.com/master.m3u8","formats":[{"url":"https://rr.googlevideo.com/english-720.mp4","mimeType":"video/mp4; codecs=\"avc1.64001F, mp4a.40.2\"","qualityLabel":"720p","height":720,"audioTrack":{"id":"en.1","displayName":"English (United States)"}},{"url":"https://rr.googlevideo.com/turkish-original-360.mp4","mimeType":"video/mp4; codecs=\"avc1.42001E, mp4a.40.2\"","qualityLabel":"360p","height":360,"audioTrack":{"id":"tr.1","displayName":"Turkish (Original)"}}]}}`)
	sources := parseYouTubeClientPlayerResponse(body, client, "abcdefghijk")
	if len(sources) != 3 {
		t.Fatalf("expected both progressive streams and HLS fallback, got %#v", sources)
	}
	if sources[0].URL != "https://rr.googlevideo.com/turkish-original-360.mp4" || sources[0].AudioType != AudioTypeOriginal || sources[0].AudioLang != "tr" {
		t.Fatalf("original audio was not selected first: %#v", sources)
	}
}

func TestTubeHausStreamClientOrder(t *testing.T) {
	want := []string{"VISIONOS", "IOS_PRODUCER"}
	if len(tubeHausPlayerClients) != len(want) {
		t.Fatalf("stream client count = %d, want %d", len(tubeHausPlayerClients), len(want))
	}
	for i := range want {
		if tubeHausPlayerClients[i].name != want[i] {
			t.Errorf("client[%d] = %q, want %q", i, tubeHausPlayerClients[i].name, want[i])
		}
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
