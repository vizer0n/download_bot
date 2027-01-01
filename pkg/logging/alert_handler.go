package logging

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Recorder stores a structured log record in bot_logs.
type Recorder interface {
	InsertBotLog(ctx context.Context, level, event, details string) error
}

// AlertFunc sends a plain-text alert to a private operations chat.
type AlertFunc func(ctx context.Context, text string) error

type alertState struct {
	recorder    Recorder
	alert       AlertFunc
	dedupWindow time.Duration
	now         func() time.Time
	mu          sync.Mutex
	lastAlert   map[string]time.Time
	slots       chan struct{}
	// A flush excludes new submissions while waiting for in-flight writes.
	submit  sync.RWMutex
	wg      sync.WaitGroup
	secrets []string
}

// AlertHandler is a slog.Handler decorator. ERROR-and-above records are
// written to bot_logs and, with one-minute deduplication, pushed to the
// configured alert chat asynchronously.
type AlertHandler struct {
	state  *alertState
	next   slog.Handler
	attrs  []slog.Attr
	groups []string
}

func NewAlertHandler(next slog.Handler, recorder Recorder, alert AlertFunc, secrets ...string) *AlertHandler {
	return &AlertHandler{
		state: &alertState{
			recorder:    recorder,
			slots:       make(chan struct{}, 32),
			secrets:     secrets,
			alert:       alert,
			dedupWindow: time.Minute,
			now:         time.Now,
			lastAlert:   make(map[string]time.Time),
		},
		next: next,
	}
}

func (h *AlertHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if level >= slog.LevelError {
		return true
	}
	return h.next != nil && h.next.Enabled(ctx, level)
}

func (h *AlertHandler) Handle(ctx context.Context, record slog.Record) error {
	clean := slog.NewRecord(record.Time, record.Level, h.state.redact(record.Message), record.PC)
	record.Attrs(func(a slog.Attr) bool {
		clean.AddAttrs(h.state.safeAttr(a))
		return true
	})
	record = clean
	var nextErr error
	if h.next != nil {
		nextErr = h.next.Handle(ctx, record)
	}
	if h.state.recorder != nil || (record.Level >= slog.LevelError && h.state.alert != nil) {
		// Keep stderr available even if the database or Telegram is stalled.
		h.state.submit.RLock()
		defer h.state.submit.RUnlock()
		select {
		case h.state.slots <- struct{}{}:
		default:
			return nextErr
		}
		clone := record.Clone()
		attrs := append([]slog.Attr(nil), h.attrs...)
		groups := append([]string(nil), h.groups...)
		h.state.wg.Add(1)
		go func() {
			defer h.state.wg.Done()
			defer func() { <-h.state.slots }()
			h.state.process(context.WithoutCancel(ctx), clone, attrs, groups)
		}()
	}
	return nextErr
}

func (h *AlertHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	for i, attr := range attrs {
		attrs[i] = h.state.safeAttr(attr)
	}
	clone := *h
	clone.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	if h.next != nil {
		clone.next = h.next.WithAttrs(attrs)
	}
	return &clone
}

func (h *AlertHandler) WithGroup(name string) slog.Handler {
	clone := *h
	clone.groups = append(append([]string(nil), h.groups...), name)
	if h.next != nil {
		clone.next = h.next.WithGroup(name)
	}
	return &clone
}

// Flush waits for asynchronous log writes and alerts.
func (h *AlertHandler) Flush() {
	if h != nil && h.state != nil {
		h.state.submit.Lock()
		defer h.state.submit.Unlock()
		h.state.wg.Wait()
	}
}

func (s *alertState) process(ctx context.Context, record slog.Record, handlerAttrs []slog.Attr, groups []string) {
	details := map[string]interface{}{"message": record.Message}
	prefix := strings.Join(groups, ".")
	for _, attr := range handlerAttrs {
		addAttr(details, prefix, attr)
	}
	record.Attrs(func(attr slog.Attr) bool {
		addAttr(details, prefix, attr)
		return true
	})
	encoded, err := json.Marshal(details)
	if err != nil {
		encoded = []byte(fmt.Sprintf(`{"message":%q}`, record.Message))
	}
	detailsJSON := string(encoded)
	level := strings.ToUpper(record.Level.String())
	event := record.Message
	if event == "" {
		event = "log"
	}

	writeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if s.recorder != nil {
		if err := s.recorder.InsertBotLog(writeCtx, level, event, detailsJSON); err != nil {
			// log.Printf would route this failure back through slog.SetDefault.
			fmt.Fprintln(os.Stderr, "logging: не удалось записать bot_logs:", s.redact(err.Error()))
		}
	}
	if record.Level < slog.LevelError || s.alert == nil {
		return
	}

	key := event
	if errValue, ok := details["err"]; ok {
		key += "|" + fmt.Sprint(errValue)
	} else {
		key += "|" + detailsJSON
	}
	if !s.allowAlert(key) {
		return
	}
	text := fmt.Sprintf("🚨 %s: %s\n%s", level, event, truncate(detailsJSON, 3500))
	if err := s.alert(writeCtx, text); err != nil {
		fmt.Fprintln(os.Stderr, "logging: не удалось отправить алерт:", s.redact(err.Error()))
	}
}

func (s *alertState) allowAlert(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if previous, ok := s.lastAlert[key]; ok && now.Sub(previous) < s.dedupWindow {
		return false
	}
	if len(s.lastAlert) >= 1000 {
		for k, at := range s.lastAlert {
			if now.Sub(at) >= s.dedupWindow {
				delete(s.lastAlert, k)
			}
		}
		if len(s.lastAlert) >= 1000 {
			return false
		}
	}
	s.lastAlert[key] = now
	return true
}

// Network errors often include the full Bot API URL or a signed CDN link.
var logURL = regexp.MustCompile(`(?i)(https?|postgres(ql)?)://[^\s"']+`)

func (s *alertState) redact(text string) string {
	for _, secret := range s.secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return logURL.ReplaceAllString(text, "[url]")
}

func (s *alertState) safeAttr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindGroup:
		group := append([]slog.Attr(nil), v.Group()...)
		for i, nested := range group {
			group[i] = s.safeAttr(nested)
		}
		v = slog.GroupValue(group...)
	case slog.KindString, slog.KindAny:
		v = slog.StringValue(s.redact(v.String()))
	}
	return slog.Attr{Key: a.Key, Value: v}
}

func addAttr(details map[string]interface{}, prefix string, attr slog.Attr) {
	attr.Value = attr.Value.Resolve()
	key := attr.Key
	if prefix != "" {
		key = prefix + "." + key
	}
	if attr.Value.Kind() == slog.KindGroup {
		for _, nested := range attr.Value.Group() {
			addAttr(details, key, nested)
		}
		return
	}
	details[key] = attr.Value.Any()
}

func truncate(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max]) + "…"
}
