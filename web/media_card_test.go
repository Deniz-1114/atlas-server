package web

import (
	"strings"
	"testing"
)

func TestMovieCardsUseWiderResponsiveColumns(t *testing.T) {
	for _, want := range []string{
		`grid-template-columns: repeat(auto-fill, minmax(240px, 1fr));`,
		`grid-template-columns: repeat(auto-fill, minmax(175px, 1fr));`,
		`.m3-poster-box { height: auto; aspect-ratio: .71; }`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("wider responsive movie card styling is missing %q", want)
		}
	}
}

func TestMediaCardsDoNotRenderAddToLibraryButton(t *testing.T) {
	start := strings.Index(material3HTML, "function renderMediaCardItem(it)")
	if start < 0 {
		t.Fatal("renderMediaCardItem not found in embedded UI")
	}
	end := strings.Index(material3HTML[start:], "function renderDiscoverHome()")
	if end < 0 {
		t.Fatal("renderDiscoverHome boundary not found in embedded UI")
	}
	cardRenderer := material3HTML[start : start+end]
	for _, unwanted := range []string{"addToLibrary(", "m3-card-btn add-btn", "Add to Library", "Kütüphaneme Ekle"} {
		if strings.Contains(cardRenderer, unwanted) {
			t.Errorf("movie card renderer still contains %q", unwanted)
		}
	}
}
