package providers

import (
	"context"
	"reflect"
	"testing"
)

func TestMergeMovieTitleVariants(t *testing.T) {
	got := mergeMovieTitleVariants(" Recep İvedik 8 ", "Recep İvedik 8", "Recep İvedik Eight", "", "Живот")
	want := []string{"Recep İvedik 8", "Recep İvedik Eight"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergeMovieTitleVariants() = %#v, want %#v", got, want)
	}
}

func TestGetTMDBMovieTitlesRejectsInvalidID(t *testing.T) {
	if _, _, err := GetTMDBMovieTitles(context.Background(), 0); err == nil {
		t.Fatal("GetTMDBMovieTitles() with an invalid ID should return an error")
	}
}
