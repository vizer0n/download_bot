package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// Entry contains Telegram file IDs that can be used to resend media without uploading it again.
type Entry struct {
	VideoFileID string
	AudioFileID string
}

// Cache stores media file IDs by link.
type Cache interface {
	Get(ctx context.Context, link string) (Entry, bool, error)
	Save(ctx context.Context, link string, entry Entry) error
	SaveAlias(ctx context.Context, alias, target string) error
	Delete(ctx context.Context, link string) error
	Close() error
}

type Store struct {
	db     *sql.DB
	driver string
}

const schema = `
CREATE TABLE IF NOT EXISTS tiktok_video_cache (
	link TEXT PRIMARY KEY,
	video_file_id TEXT NOT NULL,
	audio_file_id TEXT NOT NULL DEFAULT '',
	created_at BIGINT NOT NULL,
	updated_at BIGINT NOT NULL
)`

const aliasSchema = `
CREATE TABLE IF NOT EXISTS tiktok_video_aliases (
	alias TEXT PRIMARY KEY,
	link TEXT NOT NULL REFERENCES tiktok_video_cache(link) ON DELETE CASCADE
)`

func Open(path string) (*Store, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("storage: empty database path")
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("storage: create database directory: %w", err)
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("storage: open database: %w", err)
	}
	// A single connection serializes the tiny cache queries and avoids SQLITE_BUSY.
	db.SetMaxOpenConns(1)

	store := &Store{db: db, driver: "sqlite"}
	for _, pragma := range []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA foreign_keys = ON",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("storage: configure database: %w", err)
		}
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("storage: create schema: %w", err)
	}
	if _, err := db.Exec(aliasSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("storage: create alias schema: %w", err)
	}
	if err := store.initAdminSchema(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

// OpenPostgres opens the shared cache in PostgreSQL. It is intended for
// multiple bot instances behind a webhook load balancer.
func OpenPostgres(dsn string) (*Store, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, errors.New("storage: empty PostgreSQL DSN")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("storage: open PostgreSQL: %w", err)
	}
	// Locks hold dedicated connections while a download is running, so leave
	// enough connections for several workers and regular cache queries.
	db.SetMaxOpenConns(32)
	db.SetMaxIdleConns(8)
	db.SetConnMaxIdleTime(5 * time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("storage: connect to PostgreSQL: %w", err)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("storage: create PostgreSQL schema: %w", err)
	}
	if _, err := db.ExecContext(ctx, aliasSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("storage: create PostgreSQL alias schema: %w", err)
	}
	store := &Store{db: db, driver: "postgres"}
	if err := store.initAdminSchema(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) rebind(query string) string {
	if s.driver != "postgres" {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 8)
	index := 1
	for _, r := range query {
		if r == '?' {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(index))
			index++
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (s *Store) Get(ctx context.Context, link string) (Entry, bool, error) {
	entry, ok, err := s.getDirect(ctx, link)
	if err != nil || ok {
		return entry, ok, err
	}

	var target string
	err = s.db.QueryRowContext(ctx, s.rebind(
		`SELECT link FROM tiktok_video_aliases WHERE alias = ?`), link,
	).Scan(&target)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Entry{}, false, nil
	case err != nil:
		return Entry{}, false, fmt.Errorf("storage: read cache alias: %w", err)
	default:
		return s.getDirect(ctx, target)
	}
}

func (s *Store) getDirect(ctx context.Context, link string) (Entry, bool, error) {
	var entry Entry
	err := s.db.QueryRowContext(ctx, s.rebind(
		`SELECT video_file_id, audio_file_id FROM tiktok_video_cache WHERE link = ?`), link,
	).Scan(&entry.VideoFileID, &entry.AudioFileID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Entry{}, false, nil
	case err != nil:
		return Entry{}, false, fmt.Errorf("storage: read cache entry: %w", err)
	case entry.VideoFileID == "":
		return Entry{}, false, nil
	default:
		return entry, true, nil
	}
}

// SaveAlias stores an alternative lookup key (for example a short vt.tiktok.com
// URL) without duplicating the cached media row.
func (s *Store) SaveAlias(ctx context.Context, alias, target string) error {
	if alias == "" || target == "" {
		return errors.New("storage: empty cache alias")
	}
	if alias == target {
		return nil
	}
	_, err := s.db.ExecContext(ctx, s.rebind(`
		INSERT INTO tiktok_video_aliases (alias, link) VALUES (?, ?)
		ON CONFLICT(alias) DO UPDATE SET link = excluded.link`),
		alias, target,
	)
	if err != nil {
		return fmt.Errorf("storage: save cache alias: %w", err)
	}
	return nil
}

func (s *Store) Save(ctx context.Context, link string, entry Entry) error {
	if entry.VideoFileID == "" {
		return errors.New("storage: video file id is empty")
	}
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, s.rebind(`
		INSERT INTO tiktok_video_cache (link, video_file_id, audio_file_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(link) DO UPDATE SET
			video_file_id = excluded.video_file_id,
			audio_file_id = excluded.audio_file_id,
			updated_at = excluded.updated_at`),
		link, entry.VideoFileID, entry.AudioFileID, now, now,
	)
	if err != nil {
		return fmt.Errorf("storage: save cache entry: %w", err)
	}
	return nil
}

func (s *Store) Delete(ctx context.Context, link string) error {
	original := link
	var target string
	err := s.db.QueryRowContext(ctx, s.rebind(
		`SELECT link FROM tiktok_video_aliases WHERE alias = ?`), link,
	).Scan(&target)
	if err == nil && target != "" {
		link = target
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("storage: resolve cache alias: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM tiktok_video_cache WHERE link = ?`), link); err != nil {
		return fmt.Errorf("storage: delete cache entry: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM tiktok_video_aliases WHERE alias = ?`), original); err != nil {
		return fmt.Errorf("storage: delete cache alias: %w", err)
	}
	return nil
}

// DeleteOlderThan removes cache entries that were not saved or updated since cutoff.
func (s *Store) DeleteOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx, s.rebind(
		`DELETE FROM tiktok_video_cache WHERE updated_at < ?`), cutoff.Unix(),
	)
	if err != nil {
		return 0, fmt.Errorf("storage: delete old cache entries: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("storage: count deleted cache entries: %w", err)
	}
	return deleted, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}
