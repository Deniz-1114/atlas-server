package live

import (
	"testing"
)

func TestBGAnchorGroupArity(t *testing.T) {
	// parseBGTVSiteList reads the slug from group 2 when there are 4+ capture
	// groups, else group 1. Verify each profile actually matches its own
	// listing markup with the arity we assumed.
	samples := map[string]string{
		bgTVScraperID: `<a href="https://www.seirsanduk.us/btv-online">x</a>`,
	}
	for id, s := range samples {
		p := bgSiteByID(id)
		m := p.AnchorRE.FindAllStringSubmatch(s, -1)
		if len(m) != 1 {
			t.Fatalf("%s: pattern did not match its own sample", id)
		}
		// Each profile captures (href, slug, inner): parseBGTVSiteList reads the
		// slug from group 2 and the link HTML from group 3 when there are 4
		// groups.
		if got := len(m[0]) - 1; got != 3 {
			t.Fatalf("%s: %d capture groups, want 3", id, got)
		}
		t.Logf("%s: %d groups: %v", id, len(m[0])-1, m[0][1:])
	}
}
