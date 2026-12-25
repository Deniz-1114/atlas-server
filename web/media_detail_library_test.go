package web

import (
	"strings"
	"testing"
)

func TestMediaDetailLibraryActionReflectsMembership(t *testing.T) {
	for _, want := range []string{
		`renderDetailLibraryButton(d)`,
		`id="detailLibraryButton"`,
		`findCurrentDetailLibraryItem()`,
		`Kütüphaneye ekle`,
		`Kütüphaneden çıkar`,
		`removeFromLibrary(existing.id`,
		`updateDetailLibraryButton();`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("media detail library action is missing %q", want)
		}
	}
}
