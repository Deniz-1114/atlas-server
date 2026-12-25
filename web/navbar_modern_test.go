package web

import (
	"strings"
	"testing"
)

func TestAtlasLogoIsShownBesideTopBarName(t *testing.T) {
	if !strings.Contains(material3HTML, `class="atlas-top-logo-button"`) || !strings.Contains(material3HTML, `class="m3-top-title">Atlas</span>`) {
		t.Fatal("Atlas logo should appear alongside the name in the top bar")
	}
	if strings.Contains(material3HTML, `class="m3-rail-brand"`) {
		t.Fatal("the Atlas logo should no longer occupy a separate rail brand slot")
	}
}

func TestNavigationUsesModernFloatingSurfaces(t *testing.T) {
	for _, want := range []string{
		`@media (min-width: 840px)`,
		`.m3-nav-rail {`,
		`border-radius: 26px;`,
		`backdrop-filter: blur(22px) saturate(1.25);`,
		`@media (max-width: 839px)`,
		`.m3-bottom-nav {`,
		`border-radius: 24px;`,
		`backdrop-filter: blur(22px) saturate(1.3);`,
		`env(safe-area-inset-bottom, 0px)`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("modern navigation styling is missing %q", want)
		}
	}
}
