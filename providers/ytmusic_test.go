package providers

import (
	"context"
	"os"
	"strings"
	"testing"
)

// ── Offline tests: parsing, format ranking, session rules ──
//
// These run in CI with no network. They cannot prove YouTube still serves
// VISIONOS clients; only the live probe below can do that.

const ytPlayerFixtureVOS = `{
  "playabilityStatus": {"status": "OK"},
  "videoDetails": {
    "videoId": "dQw4w9WgXcQ",
    "title": "Ornek Sarki",
    "author": "Sanatci - Topic",
    "lengthSeconds": "213",
    "isLiveContent": false
  },
  "streamingData": {
    "adaptiveFormats": [
      {"itag": 251, "url": "https://rr.googlevideo.com/a?itag=251", "mimeType": "audio/webm; codecs=\"opus\"", "bitrate": 130000},
      {"itag": 140, "url": "https://rr.googlevideo.com/a?itag=140", "mimeType": "audio/mp4; codecs=\"mp4a.40.2\"", "bitrate": 128000},
      {"itag": 249, "url": "https://rr.googlevideo.com/a?itag=249", "mimeType": "audio/webm; codecs=\"opus\"", "bitrate": 50000},
      {"itag": 137, "url": "https://rr.googlevideo.com/v?itag=137", "mimeType": "video/mp4; codecs=\"avc1.640028\"", "bitrate": 4000000}
    ],
    "formats": [
      {"itag": 18, "url": "https://rr.googlevideo.com/mux?itag=18", "mimeType": "video/mp4; codecs=\"avc1.42001E, mp4a.40.2\"", "bitrate": 900000}
    ]
  }
}`

func vsFixture(t *testing.T) *ytPlayerAnswer {
	t.Helper()
	a := parseYTPlayerAnswer([]byte(ytPlayerFixtureVOS))
	if a == nil {
		t.Fatal("fixture did not parse")
	}
	return a
}

func TestYTAudioFormatsBestFirst(t *testing.T) {
	got := vsFixture(t).audioFormats()
	if len(got) != 4 {
		t.Fatalf("expected 3 audio-only + 1 muxed, got %d: %+v", len(got), got)
	}
	// Audio-only before muxed, and within that the highest bitrate wins.
	if got[0].Itag != 251 {
		t.Fatalf("best should be itag 251 (opus 130k), got %d", got[0].Itag)
	}
	if got[1].Itag != 140 {
		t.Fatalf("second should be itag 140 (aac 128k), got %d", got[1].Itag)
	}
	if got[2].Itag != 249 {
		t.Fatalf("third should be itag 249 (opus 50k), got %d", got[2].Itag)
	}
	// The muxed format is kept but last: better than silence.
	last := got[len(got)-1]
	if !strings.HasPrefix(last.MimeType, "video/") {
		t.Fatalf("muxed format should be the last resort, got %+v", last)
	}
}

func TestYTFormatsSkipVideoOnly(t *testing.T) {
	for _, f := range vsFixture(t).audioFormats() {
		// Video-only (itag 137) must never be offered as audio.
		if f.Itag == 137 {
			t.Fatal("video-only format leaked into the audio list")
		}
	}
}

func TestYTCodecFromMime(t *testing.T) {
	cases := map[string]string{
		`audio/webm; codecs="opus"`:        "opus",
		`audio/mp4; codecs="mp4a.40.2"`:    "mp4a.40.2",
		`audio/webm`:                       "opus",
		`audio/mp4`:                        "aac",
		`audio/mpeg`:                       "mp3",
		`video/mp4; codecs="avc1.640028"`:  "avc1.640028",
		``:                                 "",
	}
	for mime, want := range cases {
		if got := ytCodecFromMime(mime); got != want {
			t.Errorf("mime %q: got %q want %q", mime, got, want)
		}
	}
}

func TestYTBotRefusalDetection(t *testing.T) {
	var a ytPlayerAnswer
	a.Playability.Status = "LOGIN_REQUIRED"
	a.Playability.Reason = "Sign in to confirm you're not a bot"
	if !a.isBotRefusal() {
		t.Fatal("bot refusal must be detected (it triggers a session reset)")
	}
	// A private video is NOT a session problem: resetting would not help.
	a.Playability.Reason = "This video is private"
	if a.isBotRefusal() {
		t.Fatal("private video must not look like a bot refusal")
	}
	// An age-gated answer is a different condition again.
	a.Playability.Status = "UNPLAYABLE"
	a.Playability.Reason = "Sign in to confirm your age"
	if a.isBotRefusal() {
		t.Fatal("age gate must not look like a bot refusal")
	}
}

func TestYTIsPlayable(t *testing.T) {
	if !vsFixture(t).isPlayable() {
		t.Fatal("fixture should be playable")
	}
	var empty ytPlayerAnswer
	if empty.isPlayable() {
		t.Fatal("empty answer must not be playable")
	}
	// A ciphered-only answer has no plain URL, so it is not directly playable.
	var ciphered ytPlayerAnswer
	ciphered.Streaming.Adaptive = append(ciphered.Streaming.Adaptive, struct {
		Itag      int    `json:"itag"`
		URL       string `json:"url"`
		MimeType  string `json:"mimeType"`
		Bitrate   int    `json:"bitrate"`
		Cipher    string `json:"signatureCipher"`
		CipherAlt string `json:"cipher"`
	}{Itag: 251, Cipher: "s=abc"})
	if ciphered.isPlayable() {
		t.Fatal("ciphered-only answer must not report playable")
	}
}

func TestYTCipheredFormatsRankedLast(t *testing.T) {
	var a ytPlayerAnswer
	a.Streaming.Adaptive = append(a.Streaming.Adaptive,
		struct {
			Itag      int    `json:"itag"`
			URL       string `json:"url"`
			MimeType  string `json:"mimeType"`
			Bitrate   int    `json:"bitrate"`
			Cipher    string `json:"signatureCipher"`
			CipherAlt string `json:"cipher"`
		}{Itag: 251, MimeType: "audio/webm", Bitrate: 130000, Cipher: "s=abc"},
		struct {
			Itag      int    `json:"itag"`
			URL       string `json:"url"`
			MimeType  string `json:"mimeType"`
			Bitrate   int    `json:"bitrate"`
			Cipher    string `json:"signatureCipher"`
			CipherAlt string `json:"cipher"`
		}{Itag: 140, URL: "u", MimeType: "audio/mp4", Bitrate: 128000},
	)
	got := a.audioFormats()
	if len(got) != 2 {
		t.Fatalf("expected 2 formats, got %d", len(got))
	}
	if got[0].Itag != 140 || got[0].Ciphered {
		t.Fatalf("plain format must come first, got %+v", got[0])
	}
	if !got[1].Ciphered {
		t.Fatalf("ciphered format must be flagged, got %+v", got[1])
	}
}

func TestYTPlayerPayloadShape(t *testing.T) {
	p := ytPlayerPayload("abc", "visitor-1")
	ctx := p["context"].(map[string]any)
	cl := ctx["client"].(map[string]any)
	if cl["clientName"] != "VISIONOS" {
		t.Fatalf("must use the VISIONOS profile, got %v", cl["clientName"])
	}
	if cl["visitorData"] != "visitor-1" {
		t.Fatalf("visitor data not passed: %v", cl["visitorData"])
	}
	if p["videoId"] != "abc" {
		t.Fatalf("videoId missing")
	}
	// Without a visitor id the field must be absent, not empty: YouTube
	// treats an explicit empty string differently from a missing one.
	p2 := ytPlayerPayload("abc", "")
	cl2 := p2["context"].(map[string]any)["client"].(map[string]any)
	if _, ok := cl2["visitorData"]; ok {
		t.Fatal("empty visitor data must be omitted")
	}
}

func TestYTSessionResetIsRateLimited(t *testing.T) {
	ytResetMusicSessionForTest()
	defer ytResetMusicSessionForTest()

	ytSession.mu.Lock()
	ytSession.visitorData = "v1"
	ytSession.mu.Unlock()

	ytSession.reset()
	ytSession.mu.Lock()
	first := ytSession.visitorData
	ytSession.mu.Unlock()
	if first != "" {
		t.Fatal("first reset should clear the visitor data")
	}

	// A second reset inside the cooldown must not count: a 403 storm must
	// not become a request storm.
	ytSession.mu.Lock()
	ytSession.visitorData = "v2"
	ytSession.mu.Unlock()
	ytSession.reset()
	ytSession.mu.Lock()
	still := ytSession.visitorData
	ytSession.mu.Unlock()
	if still != "v2" {
		t.Fatal("reset inside the cooldown window must be ignored")
	}
}

func TestResolveYTAudioRejectsNonVideo(t *testing.T) {
	// No network is touched: the id check comes first.
	if _, err := ResolveYTAudio(context.Background(), "not a video at all"); err == nil {
		t.Fatal("expected an error for a non-YouTube input")
	}
}

// ── Live probe: not run in CI ──
//
// Set SHADETUBE_LIVE_YT=1 (or run with -run TestLiveYTAudioProbe) to make a
// real request and see whether VISIONOS still hands out playable audio.
// CI never sets it, so this file stays offline by default.
func TestLiveYTAudioProbe(t *testing.T) {
	if testing.Short() || !ytProbeEnabled() {
		t.Skip("live YouTube probe skipped (set ATLAS_LIVE_YT=1 to run)")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stream, err := ResolveYTAudio(ctx, "dQw4w9WgXcQ")
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	t.Logf("resolved: itag=%d codec=%s bitrate=%d title=%q", stream.Itag, stream.Codec, stream.Bitrate, stream.Title)

	code, err := ProbeYTAudioURL(ctx, stream.URL, stream.Headers)
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	if code != 206 && code != 200 {
		t.Fatalf("audio URL answered %d, expected 206/200", code)
	}
	t.Logf("probe: HTTP %d", code)
}

func ytProbeEnabled() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("ATLAS_LIVE_YT")))
	return v == "1" || v == "true" || v == "yes"
}
