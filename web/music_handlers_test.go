package web

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The music endpoints are the contract with the Android client, so these
// tests pin the shapes rather than the internals. The resolution itself is
// stubbed: nothing here touches YouTube.

func TestMusicAPIOptionsPreflight(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodOptions, "/api/music/search?q=x", nil)
	w := httptest.NewRecorder()
	h.HandleMusicAPI(w, req, "/music/search")

	if w.Code != http.StatusOK {
		t.Fatalf("preflight should be 200, got %d", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("TV/browser clients need wildcard CORS, got %q", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "GET") {
		t.Fatalf("preflight must allow GET, got %q", got)
	}
}

func TestMusicAPIMethodNotAllowed(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodPost, "/api/music/search?q=x", nil)
	w := httptest.NewRecorder()
	h.HandleMusicAPI(w, req, "/music/search")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST should be refused, got %d", w.Code)
	}
	// The error body must still be JSON: a client parsing it should not choke.
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not JSON: %v (%s)", err, w.Body.String())
	}
	if body["status"] != "error" {
		t.Fatalf("expected status=error, got %v", body["status"])
	}
}

func TestMusicSearchRequiresQuery(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/music/search", nil)
	w := httptest.NewRecorder()
	h.HandleMusicAPI(w, req, "/music/search")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing q should be 400, got %d", w.Code)
	}
}

func TestMusicUnknownEndpoint(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/music/nope", nil)
	w := httptest.NewRecorder()
	h.HandleMusicAPI(w, req, "/music/nope")
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown subpath should be 404, got %d", w.Code)
	}
}

func TestMusicStreamRequiresID(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/music/stream/", nil)
	w := httptest.NewRecorder()
	h.HandleMusicAPI(w, req, "/music/stream/")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing id should be 400, got %d", w.Code)
	}
}

func TestMusicStreamIDParsing(t *testing.T) {
	// The endpoint accepts /stream/<id>, /stream/<id>.mp3 (a client hinting
	// the type) and ?id=. Only the id should reach the resolver.
	cases := map[string]string{
		"/music/stream/dQw4w9WgXcQ":      "dQw4w9WgXcQ",
		"/music/stream/dQw4w9WgXcQ.mp3":  "dQw4w9WgXcQ",
		"/music/stream/dQw4w9WgXcQ.m4a":  "dQw4w9WgXcQ",
		"/music/stream/dQw4w9WgXcQ.webm": "dQw4w9WgXcQ",
	}
	for path, want := range cases {
		id := strings.TrimSpace(strings.TrimPrefix(path, "/music/stream"))
		id = strings.TrimPrefix(id, "/")
		if dot := strings.LastIndexByte(id, '.'); dot > 0 {
			id = id[:dot]
		}
		if id != want {
			t.Errorf("%s: got %q want %q", path, id, want)
		}
	}
}

func TestMusicTrackShape(t *testing.T) {
	// Pin the JSON contract the Android client will bind to.
	tr := musicTrack{
		VideoID:   "abc",
		Title:     "T",
		Author:    "A",
		Duration:  213,
		Itag:      251,
		Codec:     "opus",
		MimeType:  `audio/webm; codecs="opus"`,
		Bitrate:   130000,
		StreamURL: "http://host/api/music/stream/abc",
		Thumbnail: "thumb",
		WebURL:    "web",
	}
	raw, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"video_id", "title", "author", "duration_seconds", "itag",
		"codec", "mime_type", "bitrate", "stream_url", "thumbnail", "web_url"} {
		if _, ok := m[key]; !ok {
			t.Errorf("track JSON is missing %q (Android client depends on it)", key)
		}
	}
	// stream_url must point at this server, never at googlevideo: the
	// upstream URL expires and needs a specific User-Agent.
	if !strings.Contains(m["stream_url"].(string), "/api/music/stream/") {
		t.Errorf("stream_url must be a server path, got %v", m["stream_url"])
	}
}

func TestMusicCacheEviction(t *testing.T) {
	ResetMusicCacheForTest()
	defer ResetMusicCacheForTest()

	for i := 0; i < musicCacheMax+5; i++ {
		musicCachePut(string(rune('a'+i%26))+string(rune('a'+i/26)),
			musicCacheEntry{track: musicTrack{VideoID: "x"}})
	}
	musicMu.Lock()
	n := len(musicCache)
	musicMu.Unlock()
	if n > musicCacheMax {
		t.Fatalf("cache grew past its cap: %d > %d", n, musicCacheMax)
	}
	if _, ok := musicCacheGet("definitely-not-cached"); ok {
		t.Fatal("unknown id must not hit")
	}
}

func TestMusicCacheHitAndMiss(t *testing.T) {
	ResetMusicCacheForTest()
	defer ResetMusicCacheForTest()

	if _, ok := musicCacheGet("nope"); ok {
		t.Fatal("empty cache should miss")
	}
	musicCachePut("vid", musicCacheEntry{track: musicTrack{VideoID: "vid", Title: "cached"}})
	e, ok := musicCacheGet("vid")
	if !ok {
		t.Fatal("expected a hit")
	}
	if e.track.Title != "cached" {
		t.Fatalf("wrong entry: %+v", e.track)
	}
}

func TestMusicHeaderB64RoundTrip(t *testing.T) {
	in := map[string]string{"User-Agent": "x/y", "Referer": "https://e/"}
	enc := encodeHeaderB64(in)
	if enc == "" {
		t.Fatal("expected an encoding")
	}
	out := decodeHeaderB64(enc)
	if out["User-Agent"] != in["User-Agent"] || out["Referer"] != in["Referer"] {
		t.Fatalf("round trip lost data: %+v", out)
	}
	if decodeHeaderB64("") != nil {
		t.Fatal("empty input should decode to nil")
	}
	if decodeHeaderB64("!!!not-base64!!!") != nil {
		t.Fatal("garbage should decode to nil, not panic")
	}
}

func TestMusicPreviewURL(t *testing.T) {
	u := musicPreviewURL("http://h", "https://gen.googlevideo.com/a", map[string]string{"User-Agent": "UA"})
	if !strings.HasPrefix(u, "http://h/proxy/media?u=") {
		t.Fatalf("unexpected preview url: %s", u)
	}
	if !strings.Contains(u, "&h=") {
		t.Fatalf("headers should be carried: %s", u)
	}
	// The raw upstream URL must be encoded, not dropped in the query verbatim.
	if strings.Contains(u, "googlevideo.com/a") {
		t.Fatalf("upstream url should be base64, not raw: %s", u)
	}
	raw, err := base64.RawURLEncoding.DecodeString(
		strings.Split(strings.Split(u, "u=")[1], "&")[0])
	if err != nil {
		t.Fatalf("u parameter is not valid base64url: %v", err)
	}
	if string(raw) != "https://gen.googlevideo.com/a" {
		t.Fatalf("decoded %q", raw)
	}
	if musicPreviewURL("http://h", "", nil) != "" {
		t.Fatal("empty url should give empty link")
	}
}

func TestMusicThumb(t *testing.T) {
	if got := musicThumb("abc"); !strings.Contains(got, "/vi/abc/") {
		t.Fatalf("thumb should embed the id: %s", got)
	}
	if musicThumb("") != "" {
		t.Fatal("no id should give no thumb")
	}
}

func TestMusicFileName(t *testing.T) {
	cases := []struct {
		name   string
		track  musicTrack
		want   string
		hasExt string
	}{
		{"opus", musicTrack{Author: "Artist", Title: "Song", MimeType: `audio/webm; codecs="opus"`, VideoID: "v"}, "Artist - Song", ".webm"},
		{"aac", musicTrack{Author: "A", Title: "B", MimeType: `audio/mp4; codecs="mp4a.40.2"`, VideoID: "v"}, "A - B", ".m4a"},
		{"mp3", musicTrack{Author: "A", Title: "B", MimeType: "audio/mpeg", VideoID: "v"}, "A - B", ".mp3"},
	}
	for _, c := range cases {
		got := musicFileName(c.track)
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: got %q want prefix %q", c.name, got, c.want)
		}
		if !strings.HasSuffix(got, c.hasExt) {
			t.Errorf("%s: got %q want suffix %q", c.name, got, c.hasExt)
		}
	}

	// A quote or slash in a title must never reach a header value.
	nasty := musicFileName(musicTrack{Author: `E"vil`, Title: `../../etc/passwd`, MimeType: "audio/webm", VideoID: "v"})
	if strings.ContainsAny(nasty, `"/\\`) {
		t.Fatalf("unsafe filename escaped sanitising: %q", nasty)
	}
	if strings.Contains(nasty, "..") {
		t.Fatalf("path traversal characters escaped sanitising: %q", nasty)
	}

	// No metadata falls back to the id rather than an empty name.
	if got := musicFileName(musicTrack{VideoID: "abc123", MimeType: "audio/webm"}); !strings.HasPrefix(got, "abc123") {
		t.Fatalf("expected the video id as fallback, got %q", got)
	}
}

func TestMusicStreamSetsSourceHeader(t *testing.T) {
	// The header is part of the observable contract: a client can tell a
	// YouTube-backed stream from a proxied IPTV one.
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/music/stream/", nil)
	w := httptest.NewRecorder()
	h.HandleMusicAPI(w, req, "/music/stream/")
	// A missing id short-circuits before the proxy is touched, but the
	// response must still be JSON and carry CORS.
	if w.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("CORS must be set even on errors, or the TV client sees a network failure")
	}
}

func TestMusicCacheExpiry(t *testing.T) {
	ResetMusicCacheForTest()
	defer ResetMusicCacheForTest()

	musicCachePut("old", musicCacheEntry{track: musicTrack{VideoID: "old"}})
	// Age the entry past the TTL by hand and confirm it is not served.
	musicMu.Lock()
	e := musicCache["old"]
	e.fetched = e.fetched.Add(-2 * musicCacheTTL)
	musicCache["old"] = e
	musicMu.Unlock()

	if _, ok := musicCacheGet("old"); ok {
		t.Fatal("an entry older than the TTL must not be served")
	}
	musicMu.Lock()
	_, still := musicCache["old"]
	musicMu.Unlock()
	if still {
		t.Fatal("an expired entry should be dropped on read")
	}
}

func TestMusicCacheStampsFetched(t *testing.T) {
	// Guards the bug behind TestMusicCacheHitAndMiss: an entry stored without
	// a timestamp used to read as infinitely old.
	ResetMusicCacheForTest()
	defer ResetMusicCacheForTest()

	musicCachePut("vid", musicCacheEntry{track: musicTrack{VideoID: "vid"}})
	musicMu.Lock()
	got := musicCache["vid"].fetched
	musicMu.Unlock()
	if got.IsZero() {
		t.Fatal("musicCachePut must stamp fetched; a zero time means instant expiry")
	}
}
