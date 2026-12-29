package admin

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"download_bot/pkg/storage"

	tele "gopkg.in/telebot.v4"
)

const (
	stateAwaitingBroadcast = "awaiting_broadcast"
	callbackPrefix         = "adm:"
)

type Config struct {
	AdminIDs          map[int64]struct{}
	BroadcastInterval time.Duration
}

// ParseAdminIDs parses a comma, semicolon or whitespace separated list of Telegram IDs.
func ParseAdminIDs(value string) (map[int64]struct{}, error) {
	ids := make(map[int64]struct{})
	for _, part := range strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ';' || unicode.IsSpace(r)
	}) {
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id == 0 {
			return nil, fmt.Errorf("admin: invalid admin id %q", part)
		}
		ids[id] = struct{}{}
	}
	return ids, nil
}

type Service struct {
	api               tele.API
	store             *storage.Store
	admins            map[int64]struct{}
	broadcastInterval time.Duration

	mu     sync.RWMutex
	states map[int64]string

	bgCtx    context.Context
	cancelBG context.CancelFunc
	wg       sync.WaitGroup

	broadcastMu      sync.Mutex
	broadcastRunning bool
}

func New(api tele.API, store *storage.Store, cfg Config) *Service {
	interval := cfg.BroadcastInterval
	if interval <= 0 {
		interval = 40 * time.Millisecond
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{
		api:               api,
		store:             store,
		admins:            cfg.AdminIDs,
		broadcastInterval: interval,
		states:            make(map[int64]string),
		bgCtx:             ctx,
		cancelBG:          cancel,
	}
}

// Close cancels background broadcasts and waits for their goroutines.
func (s *Service) Close() {
	s.cancelBG()
	s.wg.Wait()
}

func (s *Service) isAdmin(id int64) bool {
	_, ok := s.admins[id]
	return ok
}

func (s *Service) getState(id int64) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.states[id]
}

func (s *Service) setState(id int64, state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state == "" {
		delete(s.states, id)
		return
	}
	s.states[id] = state
}

func (s *Service) clearState(id int64) {
	s.setState(id, "")
}

// Middleware records user activity and consumes a broadcast message from an
// admin who is currently in the awaiting_broadcast state.
func (s *Service) Middleware() tele.MiddlewareFunc {
	return func(next tele.HandlerFunc) tele.HandlerFunc {
		return func(c tele.Context) error {
			s.trackUser(c)
			if consumed, err := s.consumeBroadcastContent(c); consumed || err != nil {
				return err
			}
			return next(c)
		}
	}
}

func (s *Service) trackUser(c tele.Context) {
	sender := c.Sender()
	if sender == nil || sender.IsBot {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.store.TouchUser(ctx, sender.ID, sender.Username, s.isAdmin(sender.ID)); err != nil {
		slog.Error("user_tracking_failed", "err", err, "user_id", sender.ID)
	}
}

func (s *Service) consumeBroadcastContent(c tele.Context) (bool, error) {
	message := c.Message()
	sender := c.Sender()
	if message == nil || sender == nil || !s.isAdmin(sender.ID) {
		return false, nil
	}
	if s.getState(sender.ID) != stateAwaitingBroadcast {
		return false, nil
	}

	trimmed := strings.TrimSpace(message.Text)
	if strings.HasPrefix(trimmed, "/") {
		s.clearState(sender.ID)
		if strings.HasPrefix(trimmed, "/cancel") {
			return true, c.Send("Создание рассылки отменено.")
		}
		// Let other commands (for example /admin) work normally.
		return false, nil
	}
	return true, s.handleBroadcastContent(c)
}

func (s *Service) Register(bot *tele.Bot) {
	bot.Handle("/admin", withRecover(s.handleAdminCommand))
	bot.Handle(tele.OnCallback, withRecover(s.handleCallback))
}

func withRecover(next tele.HandlerFunc) tele.HandlerFunc {
	return func(c tele.Context) (err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("admin_handler_panic", "panic", recovered, "stack", string(debug.Stack()))
				_ = c.Send("Произошла внутренняя ошибка админ-панели")
				err = fmt.Errorf("admin: panic: %v", recovered)
			}
		}()
		return next(c)
	}
}
