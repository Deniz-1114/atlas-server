package youtube

import (
	"path/filepath"
	"testing"
)

func TestProfilesPersistAndStaySeparatedByAtlasUser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "youtube.json")
	store, err := NewStore(path)
	if err != nil { t.Fatal(err) }
	profiles, err := store.Profiles("user-a")
	if err != nil { t.Fatal(err) }
	if len(profiles) != 1 || profiles[0].ID != "default" { t.Fatalf("expected default profile, got %#v", profiles) }
	if _, err := store.CreateProfile("user-a", "Kids"); err != nil { t.Fatal(err) }
	other, err := store.Profiles("user-b")
	if err != nil { t.Fatal(err) }
	if len(other) != 1 || other[0].Name != "Personal" { t.Fatalf("user profiles leaked: %#v", other) }

	reloaded, err := NewStore(path)
	if err != nil { t.Fatal(err) }
	profiles, err = reloaded.Profiles("user-a")
	if err != nil { t.Fatal(err) }
	if len(profiles) != 2 || profiles[1].Name != "Kids" { t.Fatalf("profile persistence failed: %#v", profiles) }
}

func TestHistoryAndWatchLaterAreIndependent(t *testing.T) {
	store, err := NewStore("")
	if err != nil { t.Fatal(err) }
	video := Video{ID:"abc123", Title:"A video", Channel:"Example"}
	if err := store.RecordWatch("u", "default", video); err != nil { t.Fatal(err) }
	if err := store.AddWatchLater("u", "default", video); err != nil { t.Fatal(err) }
	p, err := store.Profile("u", "default")
	if err != nil { t.Fatal(err) }
	if len(p.History) != 1 || len(p.WatchLater) != 1 { t.Fatalf("unexpected library state: %#v", p) }
	if err := store.RemoveWatchLater("u", "default", video.ID); err != nil { t.Fatal(err) }
	p, err = store.Profile("u", "default")
	if err != nil { t.Fatal(err) }
	if len(p.History) != 1 || len(p.WatchLater) != 0 { t.Fatalf("watch later removal changed history: %#v", p) }
}

func TestProfileValidationAndDefaultCannotBeDeleted(t *testing.T) {
	store, err := NewStore("")
	if err != nil { t.Fatal(err) }
	if _, err := store.CreateProfile("u", " "); err == nil { t.Fatal("expected empty profile name to fail") }
	if err := store.DeleteProfile("u", "default"); err == nil { t.Fatal("expected default profile deletion to fail") }
}
