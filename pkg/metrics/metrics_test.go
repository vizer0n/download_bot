package metrics

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPrometheusHandler(t *testing.T) {
	m := New()
	m.CacheHit()
	m.CacheHit()
	m.CacheMiss()
	m.RateLimited()
	m.QueueBusy()
	m.QueueFull()
	m.ObserveRequest(2 * time.Second)
	m.ObserveRequest(500 * time.Millisecond)
	m.ObserveFresh(time.Second, nil)
	m.ObserveFresh(3*time.Second, errors.New("boom"))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	for _, want := range []string{
		"bot_cache_hits_total 2",
		"bot_cache_misses_total 1",
		"bot_requests_processed_total 2",
		"bot_request_processing_seconds_sum 2.500000",
		"bot_request_processing_seconds_count 2",
		"bot_fresh_downloads_total 2",
		"bot_fresh_download_errors_total 1",
		"bot_fresh_processing_seconds_sum 4.000000",
		"bot_fresh_processing_seconds_count 2",
		"bot_rate_limited_total 1",
		"bot_queue_busy_total 1",
		"bot_queue_full_total 1",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output does not contain %q:\n%s", want, body)
		}
	}
}

func TestMetricsNilReceiver(t *testing.T) {
	var m *Metrics
	m.CacheHit()
	m.CacheMiss()
	m.ObserveFresh(time.Second, nil)
	m.ObserveRequest(time.Second)
	m.RateLimited()
	m.QueueBusy()
	m.QueueFull()
}

func TestHealthz(t *testing.T) {
	rec := httptest.NewRecorder()
	New().Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok\n" {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
}
