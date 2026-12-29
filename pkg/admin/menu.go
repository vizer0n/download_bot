package admin

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"html"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"download_bot/pkg/storage"

	tele "gopkg.in/telebot.v4"
)

func (s *Service) handleAdminCommand(c tele.Context) error {
	sender := c.Sender()
	if sender == nil || !s.isAdmin(sender.ID) {
		return c.Send("⛔ Доступ запрещён.")
	}
	s.clearState(sender.ID)
	text, markup := mainMenu()
	return c.Send(text, markup, tele.ModeHTML)
}

func (s *Service) handleCallback(c tele.Context) error {
	callback := c.Callback()
	if callback == nil || callback.Sender == nil {
		return nil
	}
	if callback.Message == nil {
		_ = c.Respond()
		return nil
	}
	if !s.isAdmin(callback.Sender.ID) {
		ack(c, "⛔ Доступ запрещён.", true)
		return nil
	}

	data := callback.Data
	switch {
	case data == callbackPrefix+"menu":
		ack(c, "", false)
		text, markup := mainMenu()
		return editScreen(c, text, markup)
	case data == callbackPrefix+"stats" || data == callbackPrefix+"stats:refresh":
		ack(c, "Обновляю статистику…", false)
		return s.editStats(c)
	case data == callbackPrefix+"errors":
		ack(c, "", false)
		return s.editErrors(c)
	case data == callbackPrefix+"errors:csv":
		ack(c, "Готовлю CSV…", false)
		return s.sendErrorsCSV(c)
	case data == callbackPrefix+"bc:new":
		ack(c, "", false)
		return s.startBroadcastInput(c)
	case data == callbackPrefix+"bc:newcancel":
		s.clearState(callback.Sender.ID)
		ack(c, "Создание рассылки отменено.", false)
		text, markup := mainMenu()
		return editScreen(c, text, markup)
	case strings.HasPrefix(data, callbackPrefix+"bc:start:"):
		return s.startBroadcastCallback(c, data)
	case strings.HasPrefix(data, callbackPrefix+"bc:cancel:"):
		return s.cancelBroadcastCallback(c, data)
	default:
		ack(c, "Неизвестное действие", true)
		return nil
	}
}

func ack(c tele.Context, text string, alert bool) {
	_ = c.Respond(&tele.CallbackResponse{Text: text, ShowAlert: alert})
}

func editScreen(c tele.Context, text string, markup *tele.ReplyMarkup) error {
	err := c.Edit(text, markup, tele.ModeHTML)
	if err != nil && strings.Contains(err.Error(), "message is not modified") {
		return nil
	}
	return err
}

func button(text, data string) tele.InlineButton {
	return tele.InlineButton{Text: text, Data: data}
}

func mainMenu() (string, *tele.ReplyMarkup) {
	markup := &tele.ReplyMarkup{InlineKeyboard: [][]tele.InlineButton{
		{button("📊 Статистика", callbackPrefix+"stats")},
		{button("✉️ Новая рассылка", callbackPrefix+"bc:new")},
		{button("⚠️ Последние ошибки", callbackPrefix+"errors")},
		{button("📄 Скачать ошибки CSV", callbackPrefix+"errors:csv")},
	}}
	return "<b>🛠 Админ-панель</b>\nВыберите раздел:", markup
}

func (s *Service) editStats(c tele.Context) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stats, err := s.store.GetUserStats(ctx, time.Now())
	if err != nil {
		slog.Error("admin_stats_failed", "err", err)
		markup := &tele.ReplyMarkup{InlineKeyboard: [][]tele.InlineButton{
			{button("🔄 Обновить", callbackPrefix+"stats:refresh")},
			{button("⬅️ Назад", callbackPrefix+"menu")},
		}}
		return editScreen(c, "<b>📊 Статистика</b>\nНе удалось получить данные.", markup)
	}
	markup := &tele.ReplyMarkup{InlineKeyboard: [][]tele.InlineButton{
		{button("🔄 Обновить", callbackPrefix+"stats:refresh")},
		{button("⬅️ Назад", callbackPrefix+"menu")},
	}}
	return editScreen(c, formatUserStats(stats), markup)
}

func formatUserStats(stats storage.UserStats) string {
	livePercent := 0.0
	if stats.Total > 0 {
		livePercent = 100 * float64(stats.Active) / float64(stats.Total)
	}
	return fmt.Sprintf(`<b>📊 Статистика</b>
Всего пользователей: %d
Активных за 24 часа: %d
Активных за 7 дней: %d
Новых сегодня: %d
Новых вчера: %d
Живая аудитория: %.1f%% (%d из %d)`,
		stats.Total, stats.Active24h, stats.Active7d, stats.NewToday, stats.NewYesterday,
		livePercent, stats.Active, stats.Total,
	)
}

func (s *Service) editErrors(c tele.Context) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	logs, err := s.store.RecentBotLogs(ctx, "ERROR", 10)
	if err != nil {
		slog.Error("admin_errors_read_failed", "err", err)
		return editScreen(c, "<b>⚠️ Последние ошибки</b>\nНе удалось прочитать журнал.", errorsMenuMarkup())
	}
	return editScreen(c, renderErrors(logs), errorsMenuMarkup())
}

func errorsMenuMarkup() *tele.ReplyMarkup {
	return &tele.ReplyMarkup{InlineKeyboard: [][]tele.InlineButton{
		{button("🔄 Обновить", callbackPrefix+"errors")},
		{button("📄 Скачать CSV", callbackPrefix+"errors:csv")},
		{button("⬅️ Назад", callbackPrefix+"menu")},
	}}
}

func renderErrors(logs []storage.BotLog) string {
	if len(logs) == 0 {
		return "<b>⚠️ Последние ошибки</b>\nОшибок пока нет."
	}
	var b strings.Builder
	b.WriteString("<b>⚠️ Последние ошибки</b>\n<pre>")
	for _, entry := range logs {
		line := fmt.Sprintf("#%d %s\n%s\n%s\n\n",
			entry.ID,
			time.Unix(entry.CreatedAt, 0).Format("02.01 15:04:05"),
			entry.Event,
			truncateRunes(entry.Details, 220),
		)
		b.WriteString(html.EscapeString(line))
	}
	b.WriteString("</pre>")
	return b.String()
}

func truncateRunes(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max]) + "…"
}

func (s *Service) sendErrorsCSV(c tele.Context) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	logs, err := s.store.RecentBotLogs(ctx, "ERROR", 1000)
	if err != nil {
		slog.Error("admin_errors_export_failed", "err", err)
		return c.Send("Не удалось получить ошибки для экспорта.")
	}
	if len(logs) == 0 {
		return c.Send("Ошибок пока нет.")
	}
	data, err := formatErrorsCSV(logs)
	if err != nil {
		slog.Error("admin_errors_csv_failed", "err", err)
		return c.Send("Не удалось сформировать CSV.")
	}
	document := &tele.Document{
		File:     tele.FromReader(bytes.NewReader(data)),
		FileName: "bot_logs_errors.csv",
		MIME:     "text/csv",
	}
	return c.Send(document)
}

func formatErrorsCSV(logs []storage.BotLog) ([]byte, error) {
	var buffer bytes.Buffer
	writer := csv.NewWriter(&buffer)
	if err := writer.Write([]string{"id", "created_at", "level", "event", "details"}); err != nil {
		return nil, err
	}
	for _, entry := range logs {
		row := []string{
			strconv.FormatInt(entry.ID, 10),
			time.Unix(entry.CreatedAt, 0).Format(time.RFC3339),
			entry.Level,
			entry.Event,
			entry.Details,
		}
		if err := writer.Write(row); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}
