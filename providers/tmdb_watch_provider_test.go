package providers

import (
	"encoding/json"
	"testing"
)

func TestTMDBWatchProviderUsesTMDBPayloadFields(t *testing.T) {
	var raw tmdbWatchProviderRaw
	if err := json.Unmarshal([]byte(`{"provider_id":8,"provider_name":"Netflix","logo_path":"/netflix.png"}`), &raw); err != nil {
		t.Fatalf("decode TMDB provider: %v", err)
	}
	provider := raw.toTMDBWatchProvider()
	if provider.ID != 8 || provider.Name != "Netflix" || provider.LogoPath != "/netflix.png" {
		t.Fatalf("mapped provider = %#v, want Netflix (id 8) with logo", provider)
	}
}
