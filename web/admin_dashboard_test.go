package web

import (
	"strings"
	"testing"
)

func TestAdminDashboardIsTokenGatedAndProvidesManagementActions(t *testing.T) {
	for _, want := range []string{
		`id="settingsAdminTokenInput"`,
		`PC Launcher`,
		`id="railTabAdmin"`,
		`id="bottomTabAdmin"`,
		`id="tab-admin"`,
		`switchTab('admin')`,
		`if (tab === 'admin' && !atlasAdminToken)`,
		`/api/status`,
		`/api/live/epg/refresh`,
		`/api/live/reload`,
		`/api/live/health/check?force=1`,
		`/api/backup?download=1`,
		`openExtraSourcesModal`,
		`openMediaRadioModal`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("admin dashboard is missing expected token-gated control %q", want)
		}
	}
}
