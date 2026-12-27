package handlers

import (
	"fmt"
	"log"
	"runtime/debug"
	"strconv"
	"strings"
	"unicode"

	"download_bot/pkg/router"

	tele "gopkg.in/telebot.v4"
)

// ChatAllowlist is the set of Telegram chat IDs allowed to use the bot.
type ChatAllowlist map[int64]struct{}

// ParseAllowedChats parses a comma, semicolon or whitespace separated list of chat IDs.
func ParseAllowedChats(value string) (ChatAllowlist, error) {
	allowed := make(ChatAllowlist)
	for _, part := range strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ';' || unicode.IsSpace(r)
	}) {
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id == 0 {
			return nil, fmt.Errorf("handlers: invalid chat id %q", part)
		}
		allowed[id] = struct{}{}
	}
	return allowed, nil
}

func (a ChatAllowlist) Contains(id int64) bool {
	_, ok := a[id]
	return ok
}

func RegisterHandlers(bot *tele.Bot, rt *router.Router, allowed ChatAllowlist) {
	bot.Handle("/start", withRecover(allowed, startHandler(allowed)))
	bot.Handle(tele.OnText, withRecover(allowed, textHandler(rt, allowed)))
}

func withRecover(allowed ChatAllowlist, next tele.HandlerFunc) tele.HandlerFunc {
	return func(c tele.Context) (err error) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("Паника при обработке сообщения: %v\n%s", r, debug.Stack())
				if allowed.Contains(c.Chat().ID) {
					if sendErr := c.Send("Произошла внутренняя ошибка, попробуйте позже"); sendErr != nil {
						log.Printf("Не удалось отправить сообщение об ошибке: %v", sendErr)
					}
				}
				err = fmt.Errorf("handlers: panic: %v", r)
			}
		}()
		return next(c)
	}
}

func startHandler(allowed ChatAllowlist) tele.HandlerFunc {
	return func(c tele.Context) error {
		if !allowed.Contains(c.Chat().ID) {
			log.Printf("Чат %d не входит в список разрешённых, сообщение проигнорировано", c.Chat().ID)
			return nil
		}
		return c.Send("Привет! Отправь ссылку на видео TikTok, и я скачаю его")
	}
}

func textHandler(rt *router.Router, allowed ChatAllowlist) tele.HandlerFunc {
	return func(c tele.Context) error {
		chat := c.Chat()
		if !allowed.Contains(chat.ID) {
			log.Printf("Чат %d не входит в список разрешённых, сообщение проигнорировано", chat.ID)
			return nil
		}

		message := c.Message()
		if message == nil {
			return nil
		}
		user := chat.Username
		if user == "" {
			user = fmt.Sprintf("id=%d", chat.ID)
		}
		text := strings.TrimSpace(message.Text)
		log.Printf("Пользователь %s отправил текст: %q", user, text)

		service, err := rt.Resolve(text)
		if err != nil {
			return c.Send(err.Error())
		}

		video := service.NewVideo(text)
		defer func() {
			if err := video.Cleanup(); err != nil {
				log.Printf("Не удалось удалить временные файлы: %v", err)
			}
		}()

		if err := video.GetHTML(); err != nil {
			log.Printf("Не удалось получить страницу: %v", err)
			return c.Send("Произошла ошибка, попробуйте позже")
		}
		if err := video.GetVideoInfo(); err != nil {
			log.Printf("Не удалось получить информацию о видео: %v", err)
			return c.Send("Произошла ошибка, попробуйте позже")
		}

		log.Print("Начата загрузка видео...")
		if err := video.DownloadAll(); err != nil {
			log.Printf("Не удалось скачать видео: %v", err)
			return c.Send("Не удалось скачать видео, отправьте ссылку ещё раз")
		}

		uploadVideo := &tele.Video{
			File:      tele.FromDisk(video.GetVideoPath()),
			Duration:  int(video.GetDuration()),
			Width:     int(video.GetWidth()),
			Height:    int(video.GetHeight()),
			Streaming: true,
			FileName:  video.GetVideoName(),
		}
		if thumbnailPath := video.GetThumbnailPath(); thumbnailPath != "" {
			uploadVideo.Thumbnail = &tele.Photo{File: tele.FromDisk(thumbnailPath)}
		}

		if err := c.Notify(tele.UploadingVideo); err != nil {
			log.Printf("Не удалось отправить статус загрузки: %v", err)
		}
		if err := c.Send(uploadVideo); err != nil {
			log.Printf("Не удалось отправить видео: %v", err)
			return c.Send("Произошла ошибка при отправке видео, приносим свои извинения")
		}
		log.Print("Видео отправлено!")

		if soundPath := video.GetSoundPath(); soundPath != "" {
			uploadSound := &tele.Audio{
				File:      tele.FromDisk(soundPath),
				Duration:  int(video.GetSoundDuration()),
				Title:     video.GetSoundTitle(),
				Performer: video.GetSoundPerformer(),
				FileName:  video.GetSoundName(),
			}
			if err := c.Send(uploadSound); err != nil {
				log.Printf("Не удалось отправить звук: %v", err)
				return c.Send("Видео отправлено, но звук отправить не удалось")
			}
			log.Print("Звук отправлен!")
		}

		return nil
	}
}
