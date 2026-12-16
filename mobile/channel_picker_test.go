package mobile

import (
	"encoding/json"
	"testing"
)

// The picker is searched by name, so a query with no match must come back empty
// rather than dumping the catalog, and the response must stay valid JSON.
func TestListChannelsForPickerEmptyQueryReturnsJSON(t *testing.T) {
	raw := ListChannelsForPicker("", "zzz-no-such-channel-zzz", false, 50)
	var page struct {
		Status   string               `json:"status"`
		Query    string               `json:"query"`
		Total    int                  `json:"total"`
		Returned int                  `json:"returned"`
		Channels []ChannelPickerEntry `json:"channels"`
	}
	if err := json.Unmarshal([]byte(raw), &page); err != nil {
		t.Fatalf("picker returned invalid JSON: %v (%q)", err, raw)
	}
	if page.Status != "ok" {
		t.Fatalf("unexpected status %q", page.Status)
	}
	if page.Returned != 0 || len(page.Channels) != 0 {
		t.Fatalf("a query that matches nothing must return no channels, got %d", page.Returned)
	}
}

func TestListChannelsForPickerDefaultsLimit(t *testing.T) {
	raw := ListChannelsForPicker("", "", false, 0)
	var page struct {
		Returned int `json:"returned"`
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err := json.Unmarshal([]byte(raw), &page); err != nil {
		t.Fatalf("picker returned invalid JSON: %v", err)
	}
	if page.Returned > 200 {
		t.Fatalf("default limit must cap the result at 200, got %d", page.Returned)
	}
	if page.Returned != len(page.Channels) {
		t.Fatalf("returned count %d does not match %d channels", page.Returned, len(page.Channels))
	}
	for _, ch := range page.Channels {
		if ch.ID == "" || ch.Name == "" {
			t.Fatalf("picker entry without id or name: %+v", ch)
		}
	}
}
