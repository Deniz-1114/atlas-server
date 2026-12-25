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

func TestSettingsControlsAreNotDuplicatedInTopBar(t *testing.T) {
	headerStart := strings.Index(material3HTML, `<header class="m3-top-app-bar">`)
	headerEnd := strings.Index(material3HTML, `</header>`)
	if headerStart < 0 || headerEnd <= headerStart {
		t.Fatal("could not locate the top app bar")
	}
	header := material3HTML[headerStart:headerEnd]
	for _, removed := range []string{
		`id="atlasAppearanceMenu"`,
		`id="atlasAdminTokenInput"`,
		`id="movieOfTheNightApiKeyInput"`,
	} {
		if strings.Contains(header, removed) {
			t.Errorf("duplicate Settings control remains in the top bar: %s", removed)
		}
	}
	for _, canonical := range []string{
		`id="settingsAdminTokenInput"`,
		`id="settingsMovieOfTheNightApiKeyInput"`,
		`id="settingsThemeDark"`,
		`id="settingsLangEn"`,
	} {
		if count := strings.Count(material3HTML, canonical); count != 1 {
			t.Errorf("expected one canonical Settings control %s, found %d", canonical, count)
		}
	}
}
