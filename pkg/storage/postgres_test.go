package storage

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set TEST_POSTGRES_DSN to run PostgreSQL integration tests")
	}
	// TTL cleanup deletes every old row in scope. Use a unique schema so that
	// tests cannot touch tables in the connection's default search path.
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid TEST_POSTGRES_DSN")
	}
	schemaName := fmt.Sprintf("download_bot_test_%d", time.Now().UnixNano())
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE SCHEMA " + schemaName); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec("DROP SCHEMA " + schemaName + " CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	cfg.RuntimeParams["search_path"] = schemaName
	isolated := stdlib.RegisterConnConfig(cfg)
	defer stdlib.UnregisterConnConfig(isolated)
	store, err := OpenPostgres(isolated)
	if err != nil {
		t.Fatalf("OpenPostgres() error = %v", err)
	}
	defer store.Close()
	ctx := context.Background()

	suffix := time.Now().UnixNano()
	oldLink := fmt.Sprintf("test:postgres:%d:old", suffix)
	freshLink := fmt.Sprintf("test:postgres:%d:fresh", suffix)
	defer func() {
		_ = store.Delete(ctx, oldLink)
		_ = store.Delete(ctx, freshLink)
	}()

	for _, link := range []string{oldLink, freshLink} {
		if err := store.Save(ctx, link, Entry{VideoFileID: "video-" + link, AudioFileID: "audio-" + link}); err != nil {
			t.Fatalf("Save() error = %v", err)
		}
	}
	entry, ok, err := store.Get(ctx, freshLink)
	if err != nil || !ok || entry.VideoFileID != "video-"+freshLink {
		t.Fatalf("Get() = %+v, %v, %v", entry, ok, err)
	}

	now := time.Now()
	query := store.rebind(`UPDATE tiktok_video_cache SET updated_at = ? WHERE link = ?`)
	if _, err := store.db.ExecContext(ctx, query, now.Add(-48*time.Hour).Unix(), oldLink); err != nil {
		t.Fatal(err)
	}
	deleted, err := store.DeleteOlderThan(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("DeleteOlderThan() error = %v", err)
	}
	if deleted < 1 {
		t.Fatalf("deleted = %d, want at least our old entry", deleted)
	}
	if _, ok, err := store.Get(ctx, oldLink); err != nil || ok {
		t.Fatalf("old entry still exists: ok=%v err=%v", ok, err)
	}

	aliasLink := freshLink + ":alias"
	defer func() { _ = store.Delete(ctx, aliasLink) }()
	if err := store.SaveAlias(ctx, aliasLink, freshLink); err != nil {
		t.Fatalf("SaveAlias() error = %v", err)
	}
	aliased, ok, err := store.Get(ctx, aliasLink)
	if err != nil || !ok || aliased.VideoFileID != "video-"+freshLink {
		t.Fatalf("Get(alias) = %+v, %v, %v", aliased, ok, err)
	}
	if err := store.Delete(ctx, aliasLink); err != nil {
		t.Fatalf("Delete(alias) error = %v", err)
	}
	if _, ok, err := store.Get(ctx, freshLink); err != nil || ok {
		t.Fatalf("canonical row remained after Delete(alias): ok=%v err=%v", ok, err)
	}

	testUserID := int64(1000000000) + suffix%1000000000
	if err := store.TouchUser(ctx, testUserID, "pg_test_user", false); err != nil {
		t.Fatalf("TouchUser() error = %v", err)
	}
	stats, err := store.GetUserStats(ctx, time.Now())
	if err != nil || stats.Total == 0 {
		t.Fatalf("GetUserStats() = %+v, err=%v", stats, err)
	}
	broadcastID, err := store.CreateBroadcast(ctx, testUserID, "pg broadcast", testUserID, 77)
	if err != nil {
		t.Fatalf("CreateBroadcast() error = %v", err)
	}
	if err := store.UpdateBroadcastProgress(ctx, broadcastID, 3, 1); err != nil {
		t.Fatalf("UpdateBroadcastProgress() error = %v", err)
	}
	broadcast, err := store.GetBroadcast(ctx, broadcastID)
	if err != nil || broadcast.SentCount != 3 || broadcast.FailedCount != 1 {
		t.Fatalf("GetBroadcast() = %+v, err=%v", broadcast, err)
	}
	if err := store.InsertBotLog(ctx, "ERROR", "pg_test_error", `{"test":true}`); err != nil {
		t.Fatalf("InsertBotLog() error = %v", err)
	}
	logs, err := store.RecentBotLogs(ctx, "ERROR", 10)
	if err != nil || len(logs) == 0 || logs[0].Event != "pg_test_error" {
		t.Fatalf("RecentBotLogs() = %+v, err=%v", logs, err)
	}

	lockID := fmt.Sprintf("%d", suffix)
	release, acquired, err := store.TryLock(ctx, "test-chat", lockID)
	if err != nil || !acquired {
		t.Fatalf("first TryLock() = acquired %v, err %v", acquired, err)
	}
	releaseOther, acquiredOther, err := store.TryLock(ctx, "test-chat", lockID)
	if err != nil {
		t.Fatalf("second TryLock() error = %v", err)
	}
	if acquiredOther {
		releaseOther()
		t.Fatal("second TryLock() acquired the same key while first lock is held")
	}
	release()
	releaseAgain, acquiredAgain, err := store.TryLock(ctx, "test-chat", lockID)
	if err != nil || !acquiredAgain {
		t.Fatalf("TryLock() after release = acquired %v, err %v", acquiredAgain, err)
	}
	releaseAgain()
}
