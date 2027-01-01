package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedLog struct {
	level, event, details string
}

type fakeRecorder struct {
	mu   sync.Mutex
	logs []recordedLog
}

func (r *fakeRecorder) InsertBotLog(_ context.Context, level, event, details string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, recordedLog{level: level, event: event, details: details})
	return nil
}

func (r *fakeRecorder) snapshot() []recordedLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedLog(nil), r.logs...)
}

type fakeAlert struct {
	mu   sync.Mutex
	text []string
}

func (a *fakeAlert) send(_ context.Context, text string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.text = append(a.text, text)
	return nil
}

func (a *fakeAlert) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.text)
}

func newTestLogger() (*slog.Logger, *AlertHandler, *fakeRecorder, *fakeAlert) {
	recorder := &fakeRecorder{}
	alert := &fakeAlert{}
	ignore := slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelInfo})
	handler := NewAlertHandler(ignore, recorder, alert.send)
	return slog.New(handler), handler, recorder, alert
}

func TestAlertHandlerRecordsInfoAndErrors(t *testing.T) {
	logger, handler, recorder, alerts := newTestLogger()
	logger.Info("started", "component", "worker")
	handler.Flush()
	logs := recorder.snapshot()
	if len(logs) != 1 || logs[0].level != "INFO" || logs[0].event != "started" {
		t.Fatalf("recorded logs = %+v", logs)
	}
	if !strings.Contains(logs[0].details, `"component":"worker"`) {
		t.Fatalf("details = %s", logs[0].details)
	}
	if alerts.count() != 0 {
		t.Fatalf("INFO produced %d alerts", alerts.count())
	}

	logger.Error("download failed", "err", errors.New("boom"))
	handler.Flush()
	logs = recorder.snapshot()
	if len(logs) != 2 || logs[1].level != "ERROR" || logs[1].event != "download failed" {
		t.Fatalf("recorded logs after error = %+v", logs)
	}
	var details map[string]interface{}
	if err := json.Unmarshal([]byte(logs[1].details), &details); err != nil {
		t.Fatalf("details is not JSON: %v (%s)", err, logs[1].details)
	}
	if details["err"] != "boom" {
		t.Fatalf("error attr missing in details: %v", details)
	}
	if alerts.count() != 1 {
		t.Fatalf("ERROR produced %d alerts, want 1", alerts.count())
	}
}

func TestAlertHandlerDeduplicatesSameErrorForOneMinute(t *testing.T) {
	logger, handler, recorder, alerts := newTestLogger()
	now := time.Unix(1000, 0)
	handler.state.now = func() time.Time { return now }

	logger.With("component", "broadcast").Error("send failed", "err", errors.New("403"))
	handler.Flush()
	if alerts.count() != 1 {
		t.Fatalf("alerts = %d, want 1", alerts.count())
	}

	now = now.Add(30 * time.Second)
	logger.With("component", "broadcast").Error("send failed", "err", errors.New("403"))
	handler.Flush()
	if alerts.count() != 1 {
		t.Fatalf("duplicate alert was sent within a minute: %d", alerts.count())
	}
	if len(recorder.snapshot()) != 2 {
		t.Fatalf("logs = %d, want both errors recorded", len(recorder.snapshot()))
	}

	now = now.Add(31 * time.Second)
	logger.With("component", "broadcast").Error("send failed", "err", errors.New("403"))
	handler.Flush()
	if alerts.count() != 2 {
		t.Fatalf("alerts after a minute = %d, want 2", alerts.count())
	}
}

func TestAlertHandlerWithGroup(t *testing.T) {
	logger, handler, recorder, alerts := newTestLogger()
	logger.WithGroup("video").Error("processing failed", "key", "tiktok:video:1")
	handler.Flush()
	logs := recorder.snapshot()
	if len(logs) != 1 || !strings.Contains(logs[0].details, `"video.key":"tiktok:video:1"`) {
		t.Fatalf("grouped details = %+v", logs)
	}
	if alerts.count() != 1 || !strings.Contains(alerts.text[0], "processing failed") {
		t.Fatalf("alerts = %+v", alerts.text)
	}
}

func TestRedactionCoversAllSinks(t *testing.T) {
	var stderr bytes.Buffer
	db, alerts := &fakeRecorder{}, &fakeAlert{}
	h := NewAlertHandler(slog.NewTextHandler(&stderr, nil), db, alerts.send, "test-secret", "")
	slog.New(h).With("context", "test-secret").Error("failed test-secret",
		"err", errors.New("Post https://api.telegram.org/bot123/sendMessage: timeout"),
		slog.Group("media", "url", "https://cdn.example/video?sig=private"))
	h.Flush()
	if alerts.count() != 1 || len(db.snapshot()) != 1 {
		t.Fatal("missing log output")
	}
	record := db.snapshot()[0]
	for _, output := range []string{stderr.String(), record.event + record.details, alerts.text[0]} {
		for _, raw := range []string{"test-secret", "bot123", "sig=private"} {
			if strings.Contains(output, raw) {
				t.Errorf("unredacted %q", raw)
			}
		}
		if !strings.Contains(output, "timeout") {
			t.Error("lost useful diagnostics")
		}
	}
}

type unavailableRecorder struct{}

func (unavailableRecorder) InsertBotLog(context.Context, string, string, string) error {
	return errors.New("unavailable")
}

func TestRecorderFailureBypassesDefaultLogger(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	h := NewAlertHandler(nil, unavailableRecorder{}, nil)
	slog.New(h).Error("failed")
	h.Flush()
	if output.Len() != 0 {
		t.Fatal("recursive logging via log.Default")
	}
}
