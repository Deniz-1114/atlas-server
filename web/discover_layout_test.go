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

func TestStreamingServicesCalloutUsesCompactHorizontalLayout(t *testing.T) {
	for _, want := range []string{
		`class="atlas-streaming-cta"`,
		`class="atlas-streaming-cta-icon"`,
		`class="atlas-streaming-cta-copy"`,
		`class="atlas-streaming-cta-button"`,
		`.atlas-streaming-cta {`,
		`flex-direction: row;`,
		`@media (max-width: 600px)`,
		`onclick="openStreamingServicesPage()"`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("streaming-services callout is missing its compact layout element %q", want)
		}
	}
	if strings.Contains(material3HTML, `m3-banner-card" style="margin-top:18px;display:flex;align-items:center;justify-content:space-between;`) {
		t.Error("streaming-services callout still uses the oversized banner layout")
	}
}
