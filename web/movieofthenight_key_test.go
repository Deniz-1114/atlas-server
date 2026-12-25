package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"anthology-dav/config"
	"anthology-dav/providers"
)

func TestMovieOfTheNightCatalogRejectsInvalidCountryWithoutNetwork(t *testing.T) {
	dir := t.TempDir()
	h := NewHandler(&config.Config{LibraryPath: filepath.Join(dir, "library.json")}, nil, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/movieofthenight/movies?country=bad&catalog=netflix", nil)
	h.HandleAPI(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid country status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestMovieOfTheNightAPIKeyIsStoredServerSideAndNeverReturned(t *testing.T) {
	dir := t.TempDir()
	h := NewHandler(&config.Config{LibraryPath: filepath.Join(dir, "library.json")}, nil, nil)

	getStatus := func() (int, string) {
		rec := httptest.NewRecorder()
		h.HandleAPI(rec, httptest.NewRequest(http.MethodGet, "/api/settings/movieofthenight-key", nil))
		return rec.Code, rec.Body.String()
	}
	if code, body := getStatus(); code != http.StatusOK {
		t.Fatalf("initial key status = %d %s, want 200", code, body)
	} else {
		var status struct {
			Configured bool `json:"configured"`
		}
		if err := json.Unmarshal([]byte(body), &status); err != nil || status.Configured {
			t.Fatalf("initial key status = %s, err = %v; want unconfigured", body, err)
		}
	}

	secret := "test-api-key-never-return-this"
	body, _ := json.Marshal(map[string]string{"api_key": secret})
	rec := httptest.NewRecorder()
	h.HandleAPI(rec, httptest.NewRequest(http.MethodPut, "/api/settings/movieofthenight-key", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("save status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if key, err := providers.LoadMovieOfTheNightAPIKey(dir); err != nil || key != secret {
		t.Fatalf("saved key = %q, err = %v", key, err)
	}
	if code, statusBody := getStatus(); code != http.StatusOK {
		t.Fatalf("saved key status = %d %s, want 200", code, statusBody)
	} else {
		var status struct {
			Configured bool `json:"configured"`
		}
		if err := json.Unmarshal([]byte(statusBody), &status); err != nil || !status.Configured || strings.Contains(statusBody, secret) {
			t.Fatalf("key status leaked secret or was incorrect: %s (decode error: %v)", statusBody, err)
		}
	}

	rec = httptest.NewRecorder()
	h.HandleAPI(rec, httptest.NewRequest(http.MethodDelete, "/api/settings/movieofthenight-key", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("clear status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if key, err := providers.LoadMovieOfTheNightAPIKey(dir); err != nil || key != "" {
		t.Fatalf("key after clear = %q, err = %v", key, err)
	}
}
