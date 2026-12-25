package web

import (
	"strings"
	"testing"
)

func TestAdminControlsAreDiscoverableInSettings(t *testing.T) {
	settings := strings.Index(material3HTML, `id="tab-settings"`)
	admin := strings.Index(material3HTML, `data-tr="Akış ve yönetici ayarları"`)
	providers := strings.Index(material3HTML, `id="providersHeading"`)
	youtube := strings.Index(material3HTML, `id="tab-youtube"`)
	if settings < 0 || admin < settings || providers < admin || youtube < providers {
		t.Fatal("admin controls should be grouped in Settings before the provider section")
	}
	for _, want := range []string{
		`onclick="openExtraSourcesModal()"`,
		`data-tr="M3U, EPG ve yedekleme ayarları"`,
		`onclick="triggerLiveHealthCheck()"`,
		`id="esBackupInput"`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("Settings admin controls should preserve access to %q", want)
		}
	}
}
