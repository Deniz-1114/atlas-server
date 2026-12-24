package providers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMovieOfTheNightAPIKeyPersistence(t *testing.T) {
	dir := t.TempDir()
	key, err := LoadMovieOfTheNightAPIKey(dir)
	if err != nil || key != "" {
		t.Fatalf("missing key = %q, err = %v", key, err)
	}

	want := "  api-key-value  "
	if err := SaveMovieOfTheNightAPIKey(dir, want); err != nil {
		t.Fatalf("save key: %v", err)
	}
	got, err := LoadMovieOfTheNightAPIKey(dir)
	if err != nil || got != strings.TrimSpace(want) {
		t.Fatalf("loaded key = %q, err = %v", got, err)
	}

	info, err := os.Stat(filepath.Join(dir, movieOfTheNightKeyFile))
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if info.Mode().Perm()&0077 != 0 {
		t.Fatalf("key file permissions = %o, want no group/other access", info.Mode().Perm())
	}

	if err := SaveMovieOfTheNightAPIKey(dir, " \n "); err == nil {
		t.Fatal("saving an empty API key succeeded")
	}
	if err := SaveMovieOfTheNightAPIKey(dir, strings.Repeat("x", 2049)); err == nil {
		t.Fatal("saving an oversized API key succeeded")
	}

	if err := DeleteMovieOfTheNightAPIKey(dir); err != nil {
		t.Fatalf("delete key: %v", err)
	}
	if got, err := LoadMovieOfTheNightAPIKey(dir); err != nil || got != "" {
		t.Fatalf("key after delete = %q, err = %v", got, err)
	}
}
