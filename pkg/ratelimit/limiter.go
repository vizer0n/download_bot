package ratelimit

import (
	"sync"
	"time"
)

// Limiter is a per-key sliding-window limiter.
type Limiter struct {
	mu           sync.Mutex
	max          int
	window       time.Duration
	now          func() time.Time
	hits         map[int64][]time.Time
	calls        int
	cleanupEvery int
}

func New(max int, window time.Duration) *Limiter {
	if max < 1 {
		max = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	return &Limiter{
		max:          max,
		window:       window,
		now:          time.Now,
		hits:         make(map[int64][]time.Time),
		cleanupEvery: 1024,
	}
}

// Allow takes one request from key's budget. If the budget is exhausted it
// returns false and the time until the next request is allowed.
func (l *Limiter) Allow(key int64) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	cutoff := now.Add(-l.window)
	times := l.hits[key]
	kept := times[:0]
	for _, at := range times {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	if len(kept) == 0 {
		delete(l.hits, key)
	} else {
		l.hits[key] = kept
	}

	if len(kept) >= l.max {
		retryAfter := kept[0].Add(l.window).Sub(now)
		if retryAfter < 0 {
			retryAfter = 0
		}
		return false, retryAfter
	}

	l.hits[key] = append(kept, now)
	l.calls++
	if l.calls%l.cleanupEvery == 0 {
		l.cleanupLocked(cutoff)
	}
	return true, 0
}

func (l *Limiter) cleanupLocked(cutoff time.Time) {
	for key, times := range l.hits {
		kept := times[:0]
		for _, at := range times {
			if at.After(cutoff) {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(l.hits, key)
		} else {
			l.hits[key] = kept
		}
	}
}
