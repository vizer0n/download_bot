package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"download_bot/pkg/storage"

	tele "gopkg.in/telebot.v4"
)

func (s *Service) startBroadcastInput(c tele.Context) error {
	sender := c.Sender()
	if sender == nil || !s.isAdmin(sender.ID) {
		return c.Send("⛔ Доступ запрещён.")
	}
	s.setState(sender.ID, stateAwaitingBroadcast)
	markup := &tele.ReplyMarkup{InlineKeyboard: [][]tele.InlineButton{
		{button("❌ Отмена", callbackPrefix+"bc:newcancel")},
	}}
	return editScreen(c,
		"<b>✉️ Новая рассылка</b>\nПришлите сообщение для рассылки: текст, фото, видео или документ. "+
			"Разметка, подпись и вложения сохранятся.\n\n/cancel — отмена.",
		markup,
	)
}

func previewMarkup(broadcastID int64) *tele.ReplyMarkup {
	return &tele.ReplyMarkup{InlineKeyboard: [][]tele.InlineButton{
		{button("🚀 Запустить", callbackPrefix+"bc:start:"+strconv.FormatInt(broadcastID, 10))},
		{button("❌ Отмена", callbackPrefix+"bc:cancel:"+strconv.FormatInt(broadcastID, 10))},
	}}
}

func contentText(message *tele.Message) string {
	switch {
	case message.Text != "":
		return message.Text
	case message.Caption != "":
		return message.Caption
	default:
		return "[медиа]"
	}
}

func (s *Service) handleBroadcastContent(c tele.Context) error {
	message := c.Message()
	sender := c.Sender()
	if message == nil || sender == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	broadcastID, err := s.store.CreateBroadcast(ctx, sender.ID, contentText(message), c.Chat().ID, message.ID)
	if err != nil {
		slog.Error("broadcast_create_failed", "err", err)
		return c.Send("Не удалось сохранить рассылку. Попробуйте ещё раз.")
	}
	if _, err := s.api.Copy(c.Recipient(), message, previewMarkup(broadcastID)); err != nil {
		slog.Error("broadcast_preview_failed", "err", err, "broadcast_id", broadcastID)
		return c.Send("Не удалось создать предпросмотр. Откройте /admin и попробуйте снова.")
	}
	return nil
}

func parseBroadcastID(data, prefix string) (int64, bool) {
	if !strings.HasPrefix(data, prefix) {
		return 0, false
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(data, prefix), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func (s *Service) startBroadcastCallback(c tele.Context, data string) error {
	id, ok := parseBroadcastID(data, callbackPrefix+"bc:start:")
	if !ok {
		ack(c, "Некорректный идентификатор рассылки", true)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	broadcast, err := s.store.GetBroadcast(ctx, id)
	if err != nil {
		slog.Error("broadcast_lookup_failed", "err", err, "broadcast_id", id)
		ack(c, "Рассылка не найдена", true)
		return nil
	}
	if broadcast.AdminID != c.Sender().ID || broadcast.Status != "draft" {
		ack(c, "Этот черновик недоступен", true)
		return nil
	}

	s.broadcastMu.Lock()
	if s.broadcastRunning {
		s.broadcastMu.Unlock()
		ack(c, "Другая рассылка уже выполняется. Дождитесь её завершения.", true)
		return nil
	}
	s.broadcastRunning = true
	s.broadcastMu.Unlock()

	if err := s.store.UpdateBroadcastStatus(ctx, id, "running"); err != nil {
		s.broadcastMu.Lock()
		s.broadcastRunning = false
		s.broadcastMu.Unlock()
		slog.Error("broadcast_start_failed", "err", err, "broadcast_id", id)
		ack(c, "Не удалось запустить рассылку", true)
		return nil
	}
	if callback := c.Callback(); callback != nil && callback.Message != nil {
		if _, err := s.api.EditReplyMarkup(callback.Message, &tele.ReplyMarkup{}); err != nil &&
			!strings.Contains(err.Error(), "message is not modified") {
			slog.Error("broadcast_preview_edit_failed", "err", err, "broadcast_id", id)
		}
	}
	ack(c, "Рассылка запущена", false)

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runBroadcast(s.bgCtx, broadcast)
	}()
	return nil
}

func (s *Service) cancelBroadcastCallback(c tele.Context, data string) error {
	id, ok := parseBroadcastID(data, callbackPrefix+"bc:cancel:")
	if !ok {
		ack(c, "Некорректный идентификатор рассылки", true)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	broadcast, err := s.store.GetBroadcast(ctx, id)
	if err != nil {
		ack(c, "Рассылка не найдена", true)
		return nil
	}
	if broadcast.AdminID != c.Sender().ID || broadcast.Status != "draft" {
		ack(c, "Эту рассылку уже нельзя отменить", true)
		return nil
	}
	if err := s.store.UpdateBroadcastStatus(ctx, id, "cancelled"); err != nil {
		slog.Error("broadcast_cancel_failed", "err", err, "broadcast_id", id)
		ack(c, "Не удалось отменить рассылку", true)
		return nil
	}
	if callback := c.Callback(); callback != nil && callback.Message != nil {
		if _, err := s.api.EditReplyMarkup(callback.Message, &tele.ReplyMarkup{}); err != nil &&
			!strings.Contains(err.Error(), "message is not modified") {
			slog.Error("broadcast_cancel_markup_failed", "err", err, "broadcast_id", id)
		}
	}
	ack(c, "Рассылка отменена", false)
	return nil
}

func (s *Service) copyBroadcast(ctx context.Context, source *tele.Message, userID int64) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		_, err := s.api.Copy(&tele.User{ID: userID}, source)
		if err == nil {
			return nil
		}
		lastErr = err
		var flood tele.FloodError
		if errors.As(err, &flood) {
			wait := time.Duration(flood.RetryAfter) * time.Second
			if wait < 0 {
				wait = 0
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			continue
		}
		return err
	}
	return lastErr
}

func isUserBlockedError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *tele.Error
	if errors.As(err, &apiErr) && apiErr.Code == 403 &&
		strings.Contains(strings.ToLower(apiErr.Description), "blocked by the user") {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "bot was blocked by the user")
}

func (s *Service) saveBroadcastProgress(id, sent, failed int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.store.UpdateBroadcastProgress(ctx, id, sent, failed); err != nil {
		slog.Error("broadcast_progress_failed", "err", err, "broadcast_id", id)
	}
}

func (s *Service) runBroadcast(ctx context.Context, broadcast storage.Broadcast) {
	defer func() {
		s.broadcastMu.Lock()
		s.broadcastRunning = false
		s.broadcastMu.Unlock()
	}()

	source := &tele.Message{
		ID:   broadcast.MessageID,
		Chat: &tele.Chat{ID: broadcast.FromChatID},
	}
	ticker := time.NewTicker(s.broadcastInterval)
	defer ticker.Stop()

	var sent, failed, blocked int64
	lastID := int64(0)
	processed := 0
	var stopErr error

loop:
	for {
		users, err := s.store.ListActiveUsersAfter(ctx, lastID, 100)
		if err != nil {
			stopErr = err
			slog.Error("broadcast_list_users_failed", "err", err, "broadcast_id", broadcast.ID)
			break
		}
		if len(users) == 0 {
			break
		}
		for _, user := range users {
			select {
			case <-ctx.Done():
				stopErr = ctx.Err()
				break loop
			case <-ticker.C:
			}
			if err := s.copyBroadcast(ctx, source, user.ID); err != nil {
				failed++
				if isUserBlockedError(err) {
					blocked++
					markCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					if markErr := s.store.MarkUserBlocked(markCtx, user.ID); markErr != nil {
						slog.Error("broadcast_mark_blocked_failed", "err", markErr, "user_id", user.ID)
					}
					cancel()
				} else {
					slog.Error("broadcast_send_failed", "err", err, "broadcast_id", broadcast.ID, "user_id", user.ID)
				}
			} else {
				sent++
			}
			lastID = user.ID
			processed++
			if processed%25 == 0 {
				s.saveBroadcastProgress(broadcast.ID, sent, failed)
			}
		}
	}

	s.saveBroadcastProgress(broadcast.ID, sent, failed)
	finishCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	status := "done"
	if stopErr != nil {
		status = "interrupted"
	}
	if err := s.store.UpdateBroadcastStatus(finishCtx, broadcast.ID, status); err != nil {
		slog.Error("broadcast_finish_failed", "err", err, "broadcast_id", broadcast.ID)
	}
	cancel()

	report := fmt.Sprintf("📣 Рассылка #%d завершена.\nДоставлено: %d\nЗаблокировали бота: %d", broadcast.ID, sent, blocked)
	if failed > blocked {
		report += fmt.Sprintf("\nПрочие ошибки: %d", failed-blocked)
	}
	if stopErr != nil {
		if errors.Is(stopErr, context.Canceled) {
			report += "\n⚠️ Остановлена при завершении работы"
		} else {
			report += "\n⚠️ Рассылка остановлена из-за ошибки. Проверьте журнал."
		}
	}
	if _, err := s.api.Send(&tele.User{ID: broadcast.AdminID}, report); err != nil {
		slog.Error("broadcast_report_failed", "err", err, "broadcast_id", broadcast.ID)
	}
}
