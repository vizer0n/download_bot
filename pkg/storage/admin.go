package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var ErrNotFound = errors.New("storage: not found")

type User struct {
	ID           int64
	Username     string
	Role         string
	IsBlocked    bool
	CreatedAt    int64
	LastActiveAt int64
}

type UserStats struct {
	Total        int64
	Active24h    int64
	Active7d     int64
	Active       int64
	NewToday     int64
	NewYesterday int64
}

type Broadcast struct {
	ID          int64
	AdminID     int64
	MessageText string
	FromChatID  int64
	MessageID   int
	Status      string
	SentCount   int64
	FailedCount int64
	CreatedAt   int64
	UpdatedAt   int64
}

type BotLog struct {
	ID        int64
	Level     string
	Event     string
	Details   string
	CreatedAt int64
}

const usersSchema = `
CREATE TABLE IF NOT EXISTS users (
	id BIGINT PRIMARY KEY,
	username TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT 'user',
	is_blocked INTEGER NOT NULL DEFAULT 0,
	created_at BIGINT NOT NULL,
	last_active_at BIGINT NOT NULL
)`

func broadcastsSchema(driver string) string {
	id := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if driver == "postgres" {
		id = "BIGSERIAL PRIMARY KEY"
	}
	return fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS broadcasts (
	id %s,
	admin_id BIGINT NOT NULL,
	message_text TEXT NOT NULL DEFAULT '',
	from_chat_id BIGINT NOT NULL DEFAULT 0,
	message_id BIGINT NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'draft',
	sent_count BIGINT NOT NULL DEFAULT 0,
	failed_count BIGINT NOT NULL DEFAULT 0,
	created_at BIGINT NOT NULL,
	updated_at BIGINT NOT NULL
)`, id)
}

func botLogsSchema(driver string) string {
	id := "INTEGER PRIMARY KEY AUTOINCREMENT"
	if driver == "postgres" {
		id = "BIGSERIAL PRIMARY KEY"
	}
	return fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS bot_logs (
	id %s,
	level TEXT NOT NULL,
	event TEXT NOT NULL,
	details TEXT NOT NULL DEFAULT '{}',
	created_at BIGINT NOT NULL
)`, id)
}

func (s *Store) initAdminSchema(ctx context.Context) error {
	statements := []string{
		usersSchema,
		`CREATE INDEX IF NOT EXISTS idx_aliases_link ON tiktok_video_aliases(link)`,
		`CREATE INDEX IF NOT EXISTS idx_cache_updated ON tiktok_video_cache(updated_at)`,
		broadcastsSchema(s.driver),
		botLogsSchema(s.driver),
		`CREATE INDEX IF NOT EXISTS idx_users_last_active ON users(last_active_at)`,
		`CREATE INDEX IF NOT EXISTS idx_bot_logs_level_id ON bot_logs(level, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_broadcasts_status ON broadcasts(status)`,
	}
	for _, statement := range statements {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("storage: create admin schema: %w", err)
		}
	}
	return nil
}

// TouchUser records a user's activity. Incoming activity also clears is_blocked
// because a user who writes to the bot has unblocked it.
func (s *Store) TouchUser(ctx context.Context, id int64, username string, isAdmin bool) error {
	if id == 0 {
		return nil
	}
	role := "user"
	if isAdmin {
		role = "admin"
	}
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, s.rebind(`
		INSERT INTO users (id, username, role, is_blocked, created_at, last_active_at)
		VALUES (?, ?, ?, 0, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			username = excluded.username,
			role = CASE WHEN excluded.role = 'admin' OR users.role = 'admin' THEN 'admin' ELSE 'user' END,
			is_blocked = 0,
			last_active_at = excluded.last_active_at`),
		id, username, role, now, now,
	)
	if err != nil {
		return fmt.Errorf("storage: touch user: %w", err)
	}
	return nil
}

func (s *Store) MarkUserBlocked(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, s.rebind(`UPDATE users SET is_blocked = 1 WHERE id = ?`), id); err != nil {
		return fmt.Errorf("storage: mark user blocked: %w", err)
	}
	return nil
}

// ListActiveUsersAfter returns active users ordered by id for batched broadcasts.
func (s *Store) ListActiveUsersAfter(ctx context.Context, afterID int64, limit int) ([]User, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(`
		SELECT id, username, role, is_blocked, created_at, last_active_at
		FROM users
		WHERE is_blocked = 0 AND id > ?
		ORDER BY id
		LIMIT ?`), afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("storage: list active users: %w", err)
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		var user User
		var blocked int
		if err := rows.Scan(&user.ID, &user.Username, &user.Role, &blocked, &user.CreatedAt, &user.LastActiveAt); err != nil {
			return nil, fmt.Errorf("storage: scan active user: %w", err)
		}
		user.IsBlocked = blocked != 0
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: iterate active users: %w", err)
	}
	return users, nil
}

// GetUserStats returns all dashboard counters using one aggregate SQL query.
func (s *Store) GetUserStats(ctx context.Context, now time.Time) (UserStats, error) {
	startOfToday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	startOfYesterday := startOfToday.AddDate(0, 0, -1)
	var stats UserStats
	err := s.db.QueryRowContext(ctx, s.rebind(`
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN last_active_at >= ? THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN last_active_at >= ? THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN is_blocked = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN created_at >= ? THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN created_at >= ? AND created_at < ? THEN 1 ELSE 0 END), 0)
		FROM users`),
		now.Add(-24*time.Hour).Unix(),
		now.Add(-7*24*time.Hour).Unix(),
		startOfToday.Unix(),
		startOfYesterday.Unix(),
		startOfToday.Unix(),
	).Scan(
		&stats.Total, &stats.Active24h, &stats.Active7d, &stats.Active,
		&stats.NewToday, &stats.NewYesterday,
	)
	if err != nil {
		return UserStats{}, fmt.Errorf("storage: user stats: %w", err)
	}
	return stats, nil
}

func (s *Store) CreateBroadcast(ctx context.Context, adminID int64, messageText string, fromChatID int64, messageID int) (int64, error) {
	now := time.Now().Unix()
	var id int64
	err := s.db.QueryRowContext(ctx, s.rebind(`
		INSERT INTO broadcasts
			(admin_id, message_text, from_chat_id, message_id, status, sent_count, failed_count, created_at, updated_at)
		VALUES (?, ?, ?, ?, 'draft', 0, 0, ?, ?)
		RETURNING id`),
		adminID, messageText, fromChatID, messageID, now, now,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("storage: create broadcast: %w", err)
	}
	return id, nil
}

func (s *Store) GetBroadcast(ctx context.Context, id int64) (Broadcast, error) {
	var broadcast Broadcast
	err := s.db.QueryRowContext(ctx, s.rebind(`
		SELECT id, admin_id, message_text, from_chat_id, message_id, status,
		       sent_count, failed_count, created_at, updated_at
		FROM broadcasts WHERE id = ?`), id,
	).Scan(
		&broadcast.ID, &broadcast.AdminID, &broadcast.MessageText,
		&broadcast.FromChatID, &broadcast.MessageID, &broadcast.Status,
		&broadcast.SentCount, &broadcast.FailedCount, &broadcast.CreatedAt, &broadcast.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Broadcast{}, ErrNotFound
	}
	if err != nil {
		return Broadcast{}, fmt.Errorf("storage: get broadcast: %w", err)
	}
	return broadcast, nil
}

func (s *Store) UpdateBroadcastStatus(ctx context.Context, id int64, status string) error {
	// Only one concurrent start/cancel may claim a draft, even across instances.
	previous := "draft"
	if status == "done" || status == "interrupted" {
		previous = "running"
	} else if status != "running" && status != "cancelled" {
		return fmt.Errorf("storage: unknown broadcast status %q", status)
	}
	result, err := s.db.ExecContext(ctx, s.rebind(`
        UPDATE broadcasts SET status = ?, updated_at = ? WHERE id = ? AND status = ?`),
		status, time.Now().Unix(), id, previous,
	)
	if err != nil {
		return fmt.Errorf("storage: update broadcast status: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil {
		return err
	} else if changed != 1 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateBroadcastProgress(ctx context.Context, id, sent, failed int64) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`
		UPDATE broadcasts SET sent_count = ?, failed_count = ?, updated_at = ? WHERE id = ?`),
		sent, failed, time.Now().Unix(), id,
	)
	if err != nil {
		return fmt.Errorf("storage: update broadcast progress: %w", err)
	}
	return nil
}

func (s *Store) InsertBotLog(ctx context.Context, level, event, details string) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`
		INSERT INTO bot_logs (level, event, details, created_at) VALUES (?, ?, ?, ?)`),
		level, event, details, time.Now().Unix(),
	)
	if err != nil {
		return fmt.Errorf("storage: insert bot log: %w", err)
	}
	return nil
}

func (s *Store) RecentBotLogs(ctx context.Context, level string, limit int) ([]BotLog, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 1000 {
		limit = 1000
	}
	query := `
		SELECT id, level, event, details, created_at
		FROM bot_logs
		WHERE level = ?
		ORDER BY id DESC
		LIMIT ?`
	if level == "" {
		query = `
		SELECT id, level, event, details, created_at
		FROM bot_logs
		ORDER BY id DESC
		LIMIT ?`
	}
	var rows *sql.Rows
	var err error
	if level == "" {
		rows, err = s.db.QueryContext(ctx, s.rebind(query), limit)
	} else {
		rows, err = s.db.QueryContext(ctx, s.rebind(query), level, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("storage: recent bot logs: %w", err)
	}
	defer rows.Close()

	var logs []BotLog
	for rows.Next() {
		var entry BotLog
		if err := rows.Scan(&entry.ID, &entry.Level, &entry.Event, &entry.Details, &entry.CreatedAt); err != nil {
			return nil, fmt.Errorf("storage: scan bot log: %w", err)
		}
		logs = append(logs, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: iterate bot logs: %w", err)
	}
	return logs, nil
}
