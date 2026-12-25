package server

import "testing"

// The addon's stream resource and the media proxy share the /stream/ prefix, so
// the split has to be exact: a mistake here either breaks media playback or
// makes Stremio's stream list come back empty ("No streams were found"), which
// is what happened in the field.
func TestIsStremioStreamPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		// Stremio's stream resource, at either mount.
		{"/stream/tv/atlas:78TV.bg.json", true},
		{"/stream/tv/atlas:tv:TRT1.tr.json", true},
		{"/stream/tv/atlas:bTV.bg@SD.json", true},
		{"/stream/movie/atlas%3Amovie%3A550.json", true},

		// The media proxy's shapes must stay with the proxy.
		{"/stream/youtube/dQw4w9WgXcQ", false},
		{"/stream/anthology/movie-123", false},
		{"/stream/direct/abc", false},
		{"/stream/resolve", false},
		{"/stream/tv", false},
		{"/stream/", false},
		{"/other/tv/atlas:x.json", false},

		// Provider paths and malformed Stremio paths stay with the proxy / reject.
		{"/stream/tv/atlas:x", false},
		{"/stream/movie/notatlas", false},
		{"/stream/youtube/notatlas.json", false},
	}
	for _, c := range cases {
		if got := isStremioStreamPath(c.path); got != c.want {
			t.Errorf("isStremioStreamPath(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}
