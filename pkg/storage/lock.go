package storage

import (
	"context"
	"database/sql/driver"
	"hash/fnv"
	"log"
	"sync"
	"time"
)

// Locker coordinates multiple bot instances. SQLite is single-instance and
// returns acquired=true immediately; PostgreSQL uses advisory locks.
type Locker interface {
	TryLock(ctx context.Context, namespace, id string) (release func(), acquired bool, err error)
}

var _ Locker = (*Store)(nil)

// TryLock takes a PostgreSQL session advisory lock for the duration of a
// download. Release must always be called after a successful acquisition.
func (s *Store) TryLock(ctx context.Context, namespace, id string) (func(), bool, error) {
	if s == nil || s.driver != "postgres" {
		return func() {}, true, nil
	}

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	key := advisoryKey(namespace, id)
	var acquired bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&acquired); err != nil {
		_ = conn.Close()
		return nil, false, err
	}
	if !acquired {
		_ = conn.Close()
		return nil, false, nil
	}

	var once sync.Once
	release := func() {
		once.Do(func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1)`, key); err != nil {
				log.Printf("storage: не удалось снять advisory lock %s/%s: %v", namespace, id, err)
				// Do not return a connection with a potentially held lock to the pool.
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
			_ = conn.Close()
		})
	}
	return release, true, nil
}

func advisoryKey(namespace, id string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(namespace))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(id))
	return int64(h.Sum64())
}
