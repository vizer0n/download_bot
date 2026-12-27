package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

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
	Delete(ctx context.Context, link string) error
	Close() error
}

type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS tiktok_video_cache (
	link TEXT PRIMARY KEY,
	video_file_id TEXT NOT NULL,
	audio_file_id TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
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

	store := &Store{db: db}
	for _, pragma := range []string{
		"PRAGMA busy_timeout = 5000",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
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
	return store, nil
}

func (s *Store) Get(ctx context.Context, link string) (Entry, bool, error) {
	var entry Entry
	err := s.db.QueryRowContext(ctx,
		`SELECT video_file_id, audio_file_id FROM tiktok_video_cache WHERE link = ?`, link,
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

func (s *Store) Save(ctx context.Context, link string, entry Entry) error {
	if entry.VideoFileID == "" {
		return errors.New("storage: video file id is empty")
	}
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO tiktok_video_cache (link, video_file_id, audio_file_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(link) DO UPDATE SET
			video_file_id = excluded.video_file_id,
			audio_file_id = excluded.audio_file_id,
			updated_at = excluded.updated_at`,
		link, entry.VideoFileID, entry.AudioFileID, now, now,
	)
	if err != nil {
		return fmt.Errorf("storage: save cache entry: %w", err)
	}
	return nil
}

func (s *Store) Delete(ctx context.Context, link string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM tiktok_video_cache WHERE link = ?`, link); err != nil {
		return fmt.Errorf("storage: delete cache entry: %w", err)
	}
	return nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}
