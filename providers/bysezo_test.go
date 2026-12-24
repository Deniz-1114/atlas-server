package providers

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExtractBysezoDecryptsPlaybackAndReturnsTracks(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	plaintext, err := json.Marshal(map[string]any{
		"sources": []map[string]any{{
			"url":       "https://media.example/master.m3u8",
			"label":     "1080p",
			"mime_type": "application/vnd.apple.mpegurl",
		}},
		"tracks": []map[string]string{{
			"file":  "https://media.example/tr.vtt",
			"lang":  "tr",
			"label": "Türkçe",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ciphertext := gcm.Seal(nil, nonce, plaintext, nil)

	keyParts := make([]string, 30)
	keyParts[0] = base64.RawURLEncoding.EncodeToString(key[:16])
	keyParts[29] = base64.RawURLEncoding.EncodeToString(key[16:])
	apiResponse, err := json.Marshal(map[string]any{
		"playback": map[string]any{
			"key_parts": keyParts,
			"version":   1,
			"iv":        base64.RawURLEncoding.EncodeToString(nonce),
			"payload":   base64.RawURLEncoding.EncodeToString(ciphertext),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/videos/code123" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(apiResponse)
	}))
	defer server.Close()

	got := ExtractBysezo(t.Context(), server.URL+"/e/code123")
	if len(got) != 1 {
		t.Fatalf("ExtractBysezo() returned %d streams, want 1", len(got))
	}
	stream := got[0]
	if stream.URL != "https://media.example/master.m3u8" || stream.Format != "hls" || !stream.IsHLS {
		t.Errorf("unexpected stream details: %+v", stream)
	}
	if len(stream.Subtitles) != 1 {
		t.Fatalf("got %d subtitles, want 1", len(stream.Subtitles))
	}
	if stream.Subtitles[0].URL != "https://media.example/tr.vtt" || stream.Subtitles[0].Language != "tr" {
		t.Errorf("unexpected subtitle: %+v", stream.Subtitles[0])
	}
}

func TestVidMolyCandidatesTryKnownAliases(t *testing.T) {
	got := vidMolyCandidates("https://vidmoly.me/dl/abc123.html")
	want := []string{
		"https://vidmoly.me/dl/abc123.html",
		"https://vidmoly.biz/embed-abc123.html",
		"https://vidmoly.net/embed-abc123.html",
		"https://vidmoly.to/embed-abc123.html",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v candidates, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("candidate %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestIsBysezoEmbed(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://bysezoxexe.com/e/abc1234567", true},
		{"https://filemoon.sx/e/abc1234567", true},
		{"https://n1mwq.org/e/abc1234567", true},
		{"https://video.example/e/12345678", false},
	} {
		if got := isBysezoEmbed(tc.url); got != tc.want {
			t.Errorf("isBysezoEmbed(%q) = %t, want %t", tc.url, got, tc.want)
		}
	}
}
