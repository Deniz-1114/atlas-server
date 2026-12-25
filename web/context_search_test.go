package web

import (
	"strings"
	"testing"
)

func TestSearchDockFollowsCurrentPageContext(t *testing.T) {
	for _, want := range []string{
		`id="atlasContextSearchDock"`,
		`function currentPageSearchNode()`,
		`currentTab === 'search'`,
		`currentTab === 'library'`,
		`currentTab === 'live'`,
		`currentTab === 'media'`,
		`currentTab === 'settings'`,
		`currentTab === 'youtube'`,
		`updateContextSearchDock();`,
		`id="librarySearchInput"`,
		`id="streamingMoviesSearch"`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("page-specific search dock is missing %q", want)
		}
	}
}

func TestLibraryAndStreamingCatalogSearchFilterTheirOwnResults(t *testing.T) {
	for _, want := range []string{
		`var libraryQuery =`,
		`indexOf(libraryQuery) >= 0`,
		`var movieQuery =`,
		`indexOf(movieQuery) >= 0`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("page-specific search filtering is missing %q", want)
		}
	}
}
