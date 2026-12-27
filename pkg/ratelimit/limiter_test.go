package ratelimit

import (
	"testing"
	"time"
)

func TestLimiterSlidingWindow(t *testing.T) {
	now := time.Unix(1000, 0)
	limiter := New(2, time.Minute)
	limiter.now = func() time.Time { return now }

	if allowed, _ := limiter.Allow(1); !allowed {
		t.Fatal("first request denied")
	}
	if allowed, _ := limiter.Allow(1); !allowed {
		t.Fatal("second request denied")
	}
	allowed, retry := limiter.Allow(1)
	if allowed {
		t.Fatal("third request allowed, want denial")
	}
	if retry != time.Minute {
		t.Fatalf("retryAfter = %v, want 1m", retry)
	}
	if allowed, _ := limiter.Allow(2); !allowed {
		t.Fatal("another key should have its own budget")
	}

	now = now.Add(30 * time.Second)
	allowed, retry = limiter.Allow(1)
	if allowed {
		t.Fatal("request allowed before the window expired")
	}
	if retry != 30*time.Second {
		t.Fatalf("retryAfter = %v, want 30s", retry)
	}

	now = now.Add(31 * time.Second)
	if allowed, _ := limiter.Allow(1); !allowed {
		t.Fatal("request denied after the window expired")
	}
}
