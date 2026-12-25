package web

import (
	"strings"
	"testing"
)

func TestFeaturedHeroAppearsBeforeWatchProgress(t *testing.T) {
	discover := strings.Index(material3HTML, `id="discoverHeroContainer"`)
	watchProgress := strings.Index(material3HTML, `id="watchProgressSection"`)
	if discover < 0 || watchProgress < 0 || discover > watchProgress {
		t.Fatal("featured hero should be placed before the continue-watching section")
	}
}
