package web

import (
	"strings"
	"testing"
)

func TestSettingsPageIncludesAppearanceMenuControls(t *testing.T) {
	for _, want := range []string{
		"id=\"settingsThemeDark\"",
		"id=\"settingsThemeLight\"",
		"id=\"settingsAccentCoral\"",
		"id=\"settingsAccentOcean\"",
		"id=\"settingsAccentForest\"",
		"id=\"settingsAccentViolet\"",
		"id=\"settingsLangTr\"",
		"id=\"settingsLangEn\"",
		"id=\"settingsSyncAppearanceBtn\"",
		"id=\"settingsAdminTokenInput\"",
		"id=\"settingsMovieOfTheNightApiKeyInput\"",
		"saveAtlasAdminToken('settingsAdminTokenInput')",
		"saveMovieOfTheNightApiKey('settingsMovieOfTheNightApiKeyInput')",
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("settings page is missing appearance control %q", want)
		}
	}
}
