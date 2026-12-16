package stream

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"anthology-dav/config"
	"anthology-dav/vfs"
)

func TestHandleProxyMediaStreamsYouTubeHLSChunkWhosePathContainsM3U8(t *testing.T) {
	segment := []byte{0x47, 0x40, 0x00, 0x10, 't', 's', 'd', 'a', 't', 'a'}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/videoplayback/playlist/index.m3u8/chunk/itag/604/file/seg.ts" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(segment)
	}))
	defer upstream.Close()

	cfg := &config.Config{UserAgent: "Atlas test"}
	proxy := NewProxyHandler(cfg, vfs.NewMemoryCache())
	target := upstream.URL + "/videoplayback/playlist/index.m3u8/chunk/itag/604/file/seg.ts?file=seg.ts"
	query := url.Values{}
	query.Set("u", base64.RawURLEncoding.EncodeToString([]byte(target)))
	req := httptest.NewRequest(http.MethodGet, "/proxy/media?"+query.Encode(), nil)
	rec := httptest.NewRecorder()
	proxy.HandleProxyMedia(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("segment status = %d, body = %q", rec.Code, rec.Body.Bytes())
	}
	if got := rec.Body.Bytes(); string(got) != string(segment) {
		t.Fatalf("segment bytes were rewritten or lost: got %v, want %v", got, segment)
	}
}
