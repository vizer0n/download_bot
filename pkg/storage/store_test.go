package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"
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

func TestDeleteOlderThan(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	for _, link := range []string{"old", "fresh", "newer"} {
		if err := store.Save(ctx, link, Entry{VideoFileID: "v-" + link}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	updates := map[string]time.Time{
		"old":   now.Add(-48 * time.Hour),
		"fresh": now.Add(-2 * time.Hour),
		"newer": now.Add(-1 * time.Hour),
	}
	for link, updatedAt := range updates {
		if _, err := store.db.Exec(`UPDATE tiktok_video_cache SET updated_at = ? WHERE link = ?`, updatedAt.Unix(), link); err != nil {
			t.Fatal(err)
		}
	}

	deleted, err := store.DeleteOlderThan(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("DeleteOlderThan() error = %v", err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}
	if _, ok, err := store.Get(ctx, "old"); err != nil || ok {
		t.Fatalf("old entry still exists: ok=%v err=%v", ok, err)
	}
	for _, link := range []string{"fresh", "newer"} {
		if _, ok, err := store.Get(ctx, link); err != nil || !ok {
			t.Fatalf("entry %q was deleted: ok=%v err=%v", link, ok, err)
		}
	}
}

func TestRebindPostgresPlaceholders(t *testing.T) {
	store := &Store{driver: "postgres"}
	got := store.rebind(`SELECT video_file_id FROM tiktok_video_cache WHERE link = ? AND updated_at < ?`)
	want := `SELECT video_file_id FROM tiktok_video_cache WHERE link = $1 AND updated_at < $2`
	if got != want {
		t.Fatalf("rebind() = %q, want %q", got, want)
	}
	sqlite := &Store{driver: "sqlite"}
	query := `SELECT ?`
	if sqlite.rebind(query) != query {
		t.Fatalf("sqlite query changed: %q", sqlite.rebind(query))
	}
}

func TestAliasLookupAndDelete(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	canonical := "tiktok:video:7678326515695717639"
	alias := "https://vt.tiktok.com/ZStFqam62"
	entry := Entry{VideoFileID: "video-id", AudioFileID: "audio-id"}
	if err := store.Save(ctx, canonical, entry); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveAlias(ctx, alias, canonical); err != nil {
		t.Fatal(err)
	}

	got, ok, err := store.Get(ctx, alias)
	if err != nil || !ok || got != entry {
		t.Fatalf("Get(alias) = %+v, %v, %v; want %+v", got, ok, err, entry)
	}
	var cacheRows int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM tiktok_video_cache`).Scan(&cacheRows); err != nil {
		t.Fatal(err)
	}
	if cacheRows != 1 {
		t.Fatalf("cache rows = %d, want 1 (alias must not duplicate the media row)", cacheRows)
	}

	if err := store.Delete(ctx, alias); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.Get(ctx, canonical); err != nil || ok {
		t.Fatalf("Get(canonical) after Delete(alias) = %v, %v; want miss", ok, err)
	}
	if _, ok, err := store.Get(ctx, alias); err != nil || ok {
		t.Fatalf("Get(alias) after Delete(alias) = %v, %v; want miss", ok, err)
	}
}
