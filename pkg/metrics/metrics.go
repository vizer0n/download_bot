package metrics

import (
	"fmt"
	"io"
	"sync/atomic"
	"time"
)

// Metrics holds in-memory counters for one bot instance.
type Metrics struct {
	cacheHits    atomic.Int64
	cacheMisses  atomic.Int64
	rateLimited  atomic.Int64
	queueBusy    atomic.Int64
	queueFull    atomic.Int64
	requests     atomic.Int64
	requestNanos atomic.Int64
	freshTotal   atomic.Int64
	freshErrors  atomic.Int64
	freshNanos   atomic.Int64
}

func New() *Metrics {
	return &Metrics{}
}

func (m *Metrics) CacheHit() {
	if m != nil {
		m.cacheHits.Add(1)
	}
}

func (m *Metrics) CacheMiss() {
	if m != nil {
		m.cacheMisses.Add(1)
	}
}

func (m *Metrics) RateLimited() {
	if m != nil {
		m.rateLimited.Add(1)
	}
}

func (m *Metrics) QueueBusy() {
	if m != nil {
		m.queueBusy.Add(1)
	}
}

func (m *Metrics) QueueFull() {
	if m != nil {
		m.queueFull.Add(1)
	}
}

// ObserveRequest records the total time a queued request spent in the processor.
func (m *Metrics) ObserveRequest(duration time.Duration) {
	if m != nil {
		m.requests.Add(1)
		m.requestNanos.Add(duration.Nanoseconds())
	}
}

// ObserveFresh records a cache miss that required downloading from TikTok.
func (m *Metrics) ObserveFresh(duration time.Duration, err error) {
	if m != nil {
		m.freshTotal.Add(1)
		m.freshNanos.Add(duration.Nanoseconds())
		if err != nil {
			m.freshErrors.Add(1)
		}
	}
}

// WritePrometheus writes metrics in the Prometheus text exposition format.
func (m *Metrics) WritePrometheus(w io.Writer) {
	if m == nil {
		return
	}
	requests := m.requests.Load()
	fmt.Fprintf(w, "# HELP bot_cache_hits_total Requests satisfied by a cache hit on first lookup.\n")
	fmt.Fprintf(w, "# TYPE bot_cache_hits_total counter\n")
	fmt.Fprintf(w, "bot_cache_hits_total %d\n", m.cacheHits.Load())
	fmt.Fprintf(w, "# HELP bot_cache_misses_total Requests whose first cache lookup missed.\n")
	fmt.Fprintf(w, "# TYPE bot_cache_misses_total counter\n")
	fmt.Fprintf(w, "bot_cache_misses_total %d\n", m.cacheMisses.Load())
	fmt.Fprintf(w, "# HELP bot_requests_processed_total Requests finished by this instance.\n")
	fmt.Fprintf(w, "# TYPE bot_requests_processed_total counter\n")
	fmt.Fprintf(w, "bot_requests_processed_total %d\n", requests)
	fmt.Fprintf(w, "# HELP bot_request_processing_seconds Total time spent processing requests.\n")
	fmt.Fprintf(w, "# TYPE bot_request_processing_seconds summary\n")
	fmt.Fprintf(w, "bot_request_processing_seconds_sum %.6f\n", float64(m.requestNanos.Load())/float64(time.Second))
	fmt.Fprintf(w, "bot_request_processing_seconds_count %d\n", requests)
	fmt.Fprintf(w, "# HELP bot_fresh_downloads_total Downloads started from TikTok on cache miss.\n")
	fmt.Fprintf(w, "# TYPE bot_fresh_downloads_total counter\n")
	fmt.Fprintf(w, "bot_fresh_downloads_total %d\n", m.freshTotal.Load())
	fmt.Fprintf(w, "# HELP bot_fresh_download_errors_total Failed fresh downloads.\n")
	fmt.Fprintf(w, "# TYPE bot_fresh_download_errors_total counter\n")
	fmt.Fprintf(w, "bot_fresh_download_errors_total %d\n", m.freshErrors.Load())
	fmt.Fprintf(w, "# HELP bot_fresh_processing_seconds Total time spent on fresh downloads.\n")
	fmt.Fprintf(w, "# TYPE bot_fresh_processing_seconds summary\n")
	fmt.Fprintf(w, "bot_fresh_processing_seconds_sum %.6f\n", float64(m.freshNanos.Load())/float64(time.Second))
	fmt.Fprintf(w, "bot_fresh_processing_seconds_count %d\n", m.freshTotal.Load())
	fmt.Fprintf(w, "# HELP bot_rate_limited_total Requests rejected by the per-user rate limit.\n")
	fmt.Fprintf(w, "# TYPE bot_rate_limited_total counter\n")
	fmt.Fprintf(w, "bot_rate_limited_total %d\n", m.rateLimited.Load())
	fmt.Fprintf(w, "# HELP bot_queue_busy_total Requests rejected because the chat already had a job.\n")
	fmt.Fprintf(w, "# TYPE bot_queue_busy_total counter\n")
	fmt.Fprintf(w, "bot_queue_busy_total %d\n", m.queueBusy.Load())
	fmt.Fprintf(w, "# HELP bot_queue_full_total Requests rejected because the queue was full.\n")
	fmt.Fprintf(w, "# TYPE bot_queue_full_total counter\n")
	fmt.Fprintf(w, "bot_queue_full_total %d\n", m.queueFull.Load())
}
