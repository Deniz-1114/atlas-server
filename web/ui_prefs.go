package web

import (
	"strings"
	"sync"
)

// UIPrefs stores default Web UI appearance settings synced from the Android host app
// or updated via /api/ui-prefs.
type UIPrefs struct {
	Theme   string `json:"theme"`
	Palette string `json:"palette"`
	Lang    string `json:"lang"`
}

var (
	uiPrefsMu sync.RWMutex
	uiPrefs   = UIPrefs{
		Theme:   "dark",
		Palette: "coral",
		Lang:    "tr",
	}
)

func sanitizeUIPrefs(in UIPrefs) UIPrefs {
	theme := strings.ToLower(strings.TrimSpace(in.Theme))
	if theme != "light" {
		theme = "dark"
	}
	palette := strings.ToLower(strings.TrimSpace(in.Palette))
	switch palette {
	case "coral", "ocean", "forest", "violet":
	default:
		palette = "coral"
	}
	lang := strings.ToLower(strings.TrimSpace(in.Lang))
	if strings.HasPrefix(lang, "en") {
		lang = "en"
	} else {
		lang = "tr"
	}
	return UIPrefs{
		Theme:   theme,
		Palette: palette,
		Lang:    lang,
	}
}

// SetDefaultUIPrefs updates the server-side default Web UI theme, accent palette, and language.
func SetDefaultUIPrefs(theme, palette, lang string) UIPrefs {
	clean := sanitizeUIPrefs(UIPrefs{Theme: theme, Palette: palette, Lang: lang})
	uiPrefsMu.Lock()
	uiPrefs = clean
	uiPrefsMu.Unlock()
	return clean
}

// GetDefaultUIPrefs returns the current server-side default Web UI appearance preferences.
func GetDefaultUIPrefs() UIPrefs {
	uiPrefsMu.RLock()
	defer uiPrefsMu.RUnlock()
	return uiPrefs
}
