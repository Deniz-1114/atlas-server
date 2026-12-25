package web

import (
	"strings"
	"testing"
)

func TestUIUsesCompactChannelAndRadioCategories(t *testing.T) {
	for _, want := range []string{
		"#liveGroupChips,",
		"#mrRadioGenreChips {",
		"flex-wrap: nowrap;",
		"height: 28px;",
		"overflow-x: auto;",
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("embedded UI is missing compact category styling %q", want)
		}
	}
}

func TestUIRestoresPersistentSessionState(t *testing.T) {
	for _, want := range []string{
		"atlas_ui_session_v1",
		"function restoreAtlasUIState()",
		"function saveAtlasUIState(skipScroll)",
		"state.scroll[currentTab]",
		"window.addEventListener('pagehide', saveAtlasUIState)",
		"'searchInput', 'librarySearchInput', 'liveSearchInput', 'providerSearchInput'",
		"if (atlasUIStateReady && !atlasRestoringUIState)",
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("embedded UI is missing persistent state behavior %q", want)
		}
	}
}
