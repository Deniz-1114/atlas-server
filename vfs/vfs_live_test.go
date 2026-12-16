package vfs

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"anthology-dav/config"
)

func TestVFSLiveTVDirectoryAndStrm(t *testing.T) {
	cfg := config.Get()
	cache := NewMemoryCache()
	v := NewAnthologyVFS(cfg, cache)
	v.SetLiveChannelLister(func(ctx context.Context) []VFSLiveChannel {
		return []VFSLiveChannel{
			{ID: "tv:TRT1.tr", Name: "TRT 1", CleanGroup: "Ulusal"},
			{ID: "tv:beinsports1.tr", Name: "beIN Sports 1", CleanGroup: "Spor"},
		}
	})

	ctx := context.WithValue(context.Background(), RequestHostKey, "127.0.0.1:8085")

	// Root should expose Canli_TV
	rootFile, err := v.OpenFile(ctx, "/", os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("OpenFile(/) failed: %v", err)
	}
	defer rootFile.Close()
	entries, err := rootFile.Readdir(-1)
	if err != nil {
		t.Fatalf("Readdir(/) failed: %v", err)
	}
	var hasLive bool
	for _, e := range entries {
		if e.Name() == FolderLiveTV && e.IsDir() {
			hasLive = true
		}
	}
	if !hasLive {
		t.Fatalf("expected %s directory in VFS root", FolderLiveTV)
	}

	// /Canli_TV should expose Ulusal and Spor
	liveDir, err := v.OpenFile(ctx, "/"+FolderLiveTV, os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("OpenFile(/%s) failed: %v", FolderLiveTV, err)
	}
	defer liveDir.Close()
	groups, err := liveDir.Readdir(-1)
	if err != nil || len(groups) != 2 {
		t.Fatalf("expected 2 live groups, got %d (err=%v)", len(groups), err)
	}

	// /Canli_TV/Ulusal/TRT 1.strm should contain /live/stream?id=tv%3ATRT1.tr
	strmFile, err := v.OpenFile(ctx, "/"+FolderLiveTV+"/Ulusal/TRT 1.strm", os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("OpenFile(.strm) failed: %v", err)
	}
	defer strmFile.Close()
	data, err := io.ReadAll(strmFile)
	if err != nil {
		t.Fatalf("ReadAll(.strm) failed: %v", err)
	}
	got := strings.TrimSpace(string(data))
	want := "http://127.0.0.1:8085/live/stream?id=tv%3ATRT1.tr"
	if got != want {
		t.Fatalf("expected strm %q, got %q", want, got)
	}
}
