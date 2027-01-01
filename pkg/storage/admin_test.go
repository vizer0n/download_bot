package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestUsersAndStats(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	if err := store.TouchUser(ctx, 1, "alice", false); err != nil {
		t.Fatal(err)
	}
	if err := store.TouchUser(ctx, 2, "admin", true); err != nil {
		t.Fatal(err)
	}
	if err := store.TouchUser(ctx, 3, "blocked_user", false); err != nil {
		t.Fatal(err)
	}
	// Admin role is sticky even if the id is no longer in ADMIN_IDS.
	if err := store.TouchUser(ctx, 2, "admin", false); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkUserBlocked(ctx, 3); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.Local)
	type row struct {
		createdAt, lastActive int64
	}
	updates := map[int64]row{
		1: {createdAt: now.Add(-48 * time.Hour).Unix(), lastActive: now.Add(-time.Hour).Unix()},
		2: {createdAt: now.Add(-10 * time.Hour).Unix(), lastActive: now.Add(-30 * time.Hour).Unix()},
		3: {createdAt: now.Add(-30 * time.Hour).Unix(), lastActive: now.Add(-8 * 24 * time.Hour).Unix()},
	}
	for id, values := range updates {
		if _, err := store.db.Exec(`UPDATE users SET created_at = ?, last_active_at = ? WHERE id = ?`,
			values.createdAt, values.lastActive, id); err != nil {
			t.Fatal(err)
		}
	}

	stats, err := store.GetUserStats(ctx, now)
	if err != nil {
		t.Fatalf("GetUserStats() error = %v", err)
	}
	want := UserStats{Total: 3, Active24h: 1, Active7d: 2, Active: 2, NewToday: 1, NewYesterday: 1}
	if stats != want {
		t.Fatalf("GetUserStats() = %+v, want %+v", stats, want)
	}

	users, err := store.ListActiveUsersAfter(ctx, 0, 1)
	if err != nil || len(users) != 1 || users[0].ID != 1 {
		t.Fatalf("first batch = %+v, err=%v", users, err)
	}
	users, err = store.ListActiveUsersAfter(ctx, 1, 100)
	if err != nil || len(users) != 1 || users[0].ID != 2 {
		t.Fatalf("second batch = %+v, err=%v", users, err)
	}
	var role string
	if err := store.db.QueryRow(`SELECT role FROM users WHERE id = 2`).Scan(&role); err != nil || role != "admin" {
		t.Fatalf("admin role = %q, err=%v", role, err)
	}
}

func TestBroadcastLifecycle(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	id, err := store.CreateBroadcast(ctx, 100, "hello", 100, 42)
	if err != nil {
		t.Fatalf("CreateBroadcast() error = %v", err)
	}
	broadcast, err := store.GetBroadcast(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if broadcast.AdminID != 100 || broadcast.MessageText != "hello" || broadcast.FromChatID != 100 ||
		broadcast.MessageID != 42 || broadcast.Status != "draft" || broadcast.SentCount != 0 || broadcast.FailedCount != 0 {
		t.Fatalf("created broadcast = %+v", broadcast)
	}
	if err := store.UpdateBroadcastStatus(ctx, id, "running"); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"running", "cancelled"} {
		if err := store.UpdateBroadcastStatus(ctx, id, status); err != ErrNotFound {
			t.Errorf("running -> %s: got %v, want rejected transition", status, err)
		}
	}
	if err := store.UpdateBroadcastProgress(ctx, id, 10, 2); err != nil {
		t.Fatal(err)
	}
	broadcast, err = store.GetBroadcast(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if broadcast.Status != "running" || broadcast.SentCount != 10 || broadcast.FailedCount != 2 {
		t.Fatalf("updated broadcast = %+v", broadcast)
	}
	if _, err := store.GetBroadcast(ctx, id+999); err != ErrNotFound {
		t.Fatalf("GetBroadcast(missing) error = %v, want ErrNotFound", err)
	}
}

func TestBotLogs(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	if err := store.InsertBotLog(ctx, "INFO", "started", `{"a":1}`); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertBotLog(ctx, "ERROR", "first_error", `{"n":1}`); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertBotLog(ctx, "ERROR", "second_error", `{"n":2}`); err != nil {
		t.Fatal(err)
	}
	logs, err := store.RecentBotLogs(ctx, "ERROR", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 2 || logs[0].Event != "second_error" || logs[1].Event != "first_error" {
		t.Fatalf("RecentBotLogs(ERROR) = %+v", logs)
	}
	if logs[0].Details != `{"n":2}` || logs[0].Level != "ERROR" || logs[0].ID == 0 {
		t.Fatalf("unexpected log row: %+v", logs[0])
	}
	all, err := store.RecentBotLogs(ctx, "", 10)
	if err != nil || len(all) != 3 {
		t.Fatalf("RecentBotLogs(all) = %d entries, err=%v", len(all), err)
	}
}
