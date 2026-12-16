package providers

import "testing"

func TestFindYouTubeBrowseID(t *testing.T) {
	input := map[string]any{
		"navigationEndpoint": map[string]any{
			"browseEndpoint": map[string]any{"browseId": "UC0123456789012345678901"},
		},
	}
	if got := findYouTubeBrowseID(input); got != "UC0123456789012345678901" {
		t.Fatalf("browse ID = %q", got)
	}
	if got := findYouTubeBrowseID(map[string]any{"browseId": "not-a-channel"}); got != "" {
		t.Fatalf("unexpected browse ID %q", got)
	}
}
