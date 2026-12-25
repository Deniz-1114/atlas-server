package web

import (
	"strings"
	"testing"
)

func TestSeriesEpisodesRenderTMDBStillPosters(t *testing.T) {
	for _, want := range []string{
		`ep.still_path`,
		`https://image.tmdb.org/t/p/w500`,
		`class="atlas-episode-still"`,
		`atlasCurrentDetail.backdrop_url || atlasCurrentDetail.poster_url`,
		`.atlas-episode-still { display:block; width:144px; aspect-ratio:16/9;`,
	} {
		if !strings.Contains(material3HTML, want) {
			t.Errorf("episode poster rendering is missing %q", want)
		}
	}
}
