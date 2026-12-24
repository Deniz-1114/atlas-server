package providers

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const movieOfTheNightKeyFile = "movieofthenight_api_key.json"

type movieOfTheNightKeyData struct {
	APIKey string `json:"api_key"`
}

// LoadMovieOfTheNightAPIKey reads the server-side key from the persistent data directory.
func LoadMovieOfTheNightAPIKey(dataDir string) (string, error) {
	path, err := movieOfTheNightKeyPath(dataDir)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	var data movieOfTheNightKeyData
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", fmt.Errorf("decode Movie of the Night key file: %w", err)
	}
	return strings.TrimSpace(data.APIKey), nil
}

// SaveMovieOfTheNightAPIKey writes the key with owner-only file permissions.
func SaveMovieOfTheNightAPIKey(dataDir, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("API key cannot be empty")
	}
	if len(key) > 2048 {
		return fmt.Errorf("API key is too long")
	}
	path, err := movieOfTheNightKeyPath(dataDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(movieOfTheNightKeyData{APIKey: key})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".movieofthenight-key-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	return nil
}

// DeleteMovieOfTheNightAPIKey removes the saved server-side key.
func DeleteMovieOfTheNightAPIKey(dataDir string) error {
	path, err := movieOfTheNightKeyPath(dataDir)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func movieOfTheNightKeyPath(dataDir string) (string, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return "", fmt.Errorf("persistent data directory is not configured")
	}
	return filepath.Join(dataDir, movieOfTheNightKeyFile), nil
}
