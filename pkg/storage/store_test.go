package storage

import (
	"context"
	"path/filepath"
	"testing"
)

func TestStoreLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "cache.db")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	ctx := context.Background()

	if _, ok, err := store.Get(ctx, "tiktok:video:1"); err != nil || ok {
		t.Fatalf("Get() on empty cache = ok %v, err %v", ok, err)
	}

	entry := Entry{VideoFileID: "video-id-1", AudioFileID: "audio-id-1"}
	if err := store.Save(ctx, "tiktok:video:1", entry); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	got, ok, err := store.Get(ctx, "tiktok:video:1")
	if err != nil || !ok || got != entry {
		t.Fatalf("Get() = %+v, %v, %v; want %+v", got, ok, err, entry)
	}

	updated := Entry{VideoFileID: "video-id-2"}
	if err := store.Save(ctx, "tiktok:video:1", updated); err != nil {
		t.Fatalf("Save() update error = %v", err)
	}
	got, ok, err = store.Get(ctx, "tiktok:video:1")
	if err != nil || !ok || got != updated {
		t.Fatalf("Get() after update = %+v, %v, %v; want %+v", got, ok, err, updated)
	}

	if err := store.Save(ctx, "tiktok:video:2", Entry{}); err == nil {
		t.Fatal("Save() with empty video file id error = nil")
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("Open() after reopen error = %v", err)
	}
	defer reopened.Close()
	got, ok, err = reopened.Get(ctx, "tiktok:video:1")
	if err != nil || !ok || got != updated {
		t.Fatalf("Get() after reopen = %+v, %v, %v; want %+v", got, ok, err, updated)
	}
	if err := reopened.Delete(ctx, "tiktok:video:1"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, ok, err := reopened.Get(ctx, "tiktok:video:1"); err != nil || ok {
		t.Fatalf("Get() after Delete = ok %v, err %v", ok, err)
	}
}

func TestOpenEmptyPath(t *testing.T) {
	if _, err := Open("  "); err == nil {
		t.Fatal("Open() with empty path error = nil")
	}
}
