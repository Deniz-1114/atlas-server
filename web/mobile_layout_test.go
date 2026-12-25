package web

import (
	"strings"
	"testing"
)

func TestPhoneLayoutUsesCompactCardsSafeAreaAndTouchTargets(t *testing.T) {
	for _, want := range []string{
		`@media (max-width: 839px)`,
		`grid-template-columns: repeat(auto-fill, minmax(145px, 1fr)); gap: 12px;`,
		`@media (max-width: 600px)`,
		`min-height: 40px;`,
		`env(safe-area-inset-bottom, 0px)`,
		`@media (max-width: 380px)`,
		`flex: 1 1 0;`,
		`@media (hover: none)`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("mobile layout is missing responsive rule %q", want)
		}
	}
}
