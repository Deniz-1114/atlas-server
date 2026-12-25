package web

import (
	"strings"
	"testing"
)

func TestProvidersAreGroupedUnderSettings(t *testing.T) {
	if strings.Contains(material3HTML, `id="tab-providers"`) {
		t.Fatal("providers should no longer be a separate tab")
	}
	if strings.Contains(material3HTML, `id="railTabProviders"`) || strings.Contains(material3HTML, `id="bottomTabProviders"`) {
		t.Fatal("providers should not have a separate navigation item")
	}
	settings := strings.Index(material3HTML, `id="tab-settings"`)
	providers := strings.Index(material3HTML, `id="providersHeading"`)
	youtube := strings.Index(material3HTML, `id="tab-youtube"`)
	if settings < 0 || providers < settings || youtube < providers {
		t.Fatal("providers section should be rendered inside Settings")
	}
	if !strings.Contains(material3HTML, "if (tab === 'providers') tab = 'settings';") {
		t.Fatal("legacy providers navigation should redirect to Settings")
	}
}
