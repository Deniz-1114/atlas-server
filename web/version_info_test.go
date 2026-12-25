package web

import (
	"strings"
	"testing"
)

func TestVersionBadgeOpensRunningBuildDetails(t *testing.T) {
	for _, want := range []string{
		`id="atlasVersionBadge" type="button"`,
		`onclick="openVersionInfo()"`,
		`id="atlasVersionModal"`,
		`id="atlasVersionInfoVersion"`,
		`id="atlasVersionInfoRevision"`,
		`id="atlasVersionInfoTime"`,
		`id="atlasVersionInfoGo"`,
		`id="atlasVersionInfoModified"`,
		`data.build_revision`,
		`data.build_time`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("running build details UI is missing %q", want)
		}
	}
}

func TestTopBarOmitsOnlineChipNextToVersion(t *testing.T) {
	start := strings.Index(material3HTML, `<div class="m3-top-brand">`)
	if start < 0 {
		t.Fatal("top bar markup not found")
	}
	end := strings.Index(material3HTML[start:], `<div class="m3-top-actions">`)
	if end < 0 {
		t.Fatal("top bar actions not found")
	}
	topBrand := material3HTML[start : start+end]
	if strings.Contains(topBrand, `Çevrimiçi`) || strings.Contains(topBrand, `class="m3-status-chip"`) {
		t.Fatal("online status chip should be removed from the top brand")
	}
	if !strings.Contains(topBrand, `id="atlasVersionBadge"`) {
		t.Fatal("version badge should remain in the top brand")
	}
}

func TestCurrentBuildMetadataIncludesGoRuntime(t *testing.T) {
	metadata := currentBuildMetadata()
	if version, ok := metadata["go_version"].(string); !ok || version == "" {
		t.Fatal("build metadata should report the Go runtime version")
	}
}
