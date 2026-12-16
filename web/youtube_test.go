package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"anthology-dav/config"
)

func TestYouTubeSectionIsIntegratedIntoMainUI(t *testing.T) {
	h := NewHandler(&config.Config{}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK { t.Fatalf("main page status = %d", rec.Code) }
	for _, want := range []string{`id="tab-youtube"`, `switchTab('youtube')`, "Your personal YouTube library", "ytViewFilters"} {
		if !bytes.Contains(rec.Body.Bytes(), []byte(want)) { t.Errorf("main page missing %q", want) }
	}
}

func TestYouTubeProfilesAndLibraryAPI(t *testing.T) {
	cfg := &config.Config{LibraryPath: filepath.Join(t.TempDir(), "library.json")}
	h := NewHandler(cfg, nil, nil)
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		var raw []byte
		if body != nil { raw, _ = json.Marshal(body) }
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		h.HandleAPI(rec, req)
		return rec
	}

	profiles := call(http.MethodGet, "/api/youtube/profiles", nil)
	if profiles.Code != http.StatusOK { t.Fatalf("profiles status = %d: %s", profiles.Code, profiles.Body) }
	var initial []struct { ID string `json:"id"`; Name string `json:"name"` }
	if err := json.Unmarshal(profiles.Body.Bytes(), &initial); err != nil { t.Fatal(err) }
	if len(initial) != 1 || initial[0].ID != "default" { t.Fatalf("unexpected initial profiles: %#v", initial) }

	added := call(http.MethodPost, "/api/youtube/subscriptions", map[string]string{
		"profile_id": "default", "channel_id": "UC0123456789012345678901", "channel_name": "Example",
	})
	if added.Code != http.StatusOK { t.Fatalf("follow status = %d: %s", added.Code, added.Body) }

	got := call(http.MethodGet, "/api/youtube/library?profile=default&kind=subscriptions", nil)
	if got.Code != http.StatusOK { t.Fatalf("library status = %d: %s", got.Code, got.Body) }
	var channels []struct { ID string `json:"id"`; Name string `json:"name"` }
	if err := json.Unmarshal(got.Body.Bytes(), &channels); err != nil { t.Fatal(err) }
	if len(channels) != 1 || channels[0].Name != "Example" { t.Fatalf("unexpected subscriptions: %#v", channels) }
}
