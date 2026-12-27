package handlers

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"
	"strings"
	"time"

	"download_bot/pkg/router"
	"download_bot/pkg/storage"

	tele "gopkg.in/telebot.v4"
)

const cacheOperationTimeout = 2 * time.Second

func RegisterHandlers(bot *tele.Bot, rt *router.Router, cache storage.Cache) {
	bot.Handle("/start", withRecover(startHandler()))
	bot.Handle(tele.OnText, withRecover(textHandler(rt, cache)))
}

func withRecover(next tele.HandlerFunc) tele.HandlerFunc {
	return func(c tele.Context) (err error) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("Паника при обработке сообщения: %v\n%s", r, debug.Stack())
				if sendErr := c.Send("Произошла внутренняя ошибка, попробуйте позже"); sendErr != nil {
					log.Printf("Не удалось отправить сообщение об ошибке: %v", sendErr)
				}
				err = fmt.Errorf("handlers: panic: %v", r)
			}
		}()
		return next(c)
	}
}

func startHandler() tele.HandlerFunc {
	return func(c tele.Context) error {
		return c.Send("Привет! Отправь ссылку на видео TikTok, и я скачаю его")
	}
}

func textHandler(rt *router.Router, cache storage.Cache) tele.HandlerFunc {
	return func(c tele.Context) error {
		message := c.Message()
		if message == nil {
			return nil
		}
		user := c.Chat().Username
		if user == "" {
			user = fmt.Sprintf("id=%d", c.Chat().ID)
		}
		text := strings.TrimSpace(message.Text)
		log.Printf("Пользователь %s отправил текст: %q", user, text)

		service, err := rt.Resolve(text)
		if err != nil {
			return c.Send(err.Error())
		}

		key := storage.CacheKey(text)
		if entry, ok := getCached(cache, key); ok {
			videoSent, cacheErr := sendCached(c, entry)
			if cacheErr == nil {
				log.Printf("Видео отправлено из кэша по ключу %s", key)
				return nil
			}
			log.Printf("Не удалось отправить запись кэша %s: %v", key, cacheErr)
			deleteCached(cache, key)
			if videoSent {
				// The video is already delivered; do not download and send it a second time.
				return nil
			}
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
		sentVideo, err := sendMedia(c, uploadVideo)
		if err != nil {
			log.Printf("Не удалось отправить видео: %v", err)
			return c.Send("Произошла ошибка при отправке видео, приносим свои извинения")
		}
		log.Print("Видео отправлено!")

		var videoFileID, audioFileID string
		if sentVideo != nil && sentVideo.Video != nil {
			videoFileID = sentVideo.Video.FileID
		}

		canCache := true
		if soundPath := video.GetSoundPath(); soundPath != "" {
			uploadSound := &tele.Audio{
				File:      tele.FromDisk(soundPath),
				Duration:  int(video.GetSoundDuration()),
				Title:     video.GetSoundTitle(),
				Performer: video.GetSoundPerformer(),
				FileName:  video.GetSoundName(),
			}
			sentAudio, sendErr := sendMedia(c, uploadSound)
			if sendErr != nil {
				canCache = false
				log.Printf("Не удалось отправить звук: %v", sendErr)
				if noticeErr := c.Send("Видео отправлено, но звук отправить не удалось"); noticeErr != nil {
					log.Printf("Не удалось отправить уведомление об ошибке звука: %v", noticeErr)
				}
			} else {
				if sentAudio != nil && sentAudio.Audio != nil {
					audioFileID = sentAudio.Audio.FileID
				} else {
					canCache = false
				}
				log.Print("Звук отправлен!")
			}
		}

		if canCache {
			saveCached(cache, key, storage.Entry{VideoFileID: videoFileID, AudioFileID: audioFileID})
		} else {
			log.Print("Кэш не сохранён: не все медиа удалось отправить")
		}
		return nil
	}
}

// sendMedia is like Context.Send, but returns the sent message so its file_id can be cached.
func sendMedia(c tele.Context, what interface{}) (*tele.Message, error) {
	var opts []interface{}
	if threadID := c.ThreadID(); threadID != 0 {
		opts = append(opts, &tele.Topic{ThreadID: threadID})
	}
	return c.Bot().Send(c.Recipient(), what, opts...)
}

// sendCached reports whether the video itself was delivered before an error occurred.
func sendCached(c tele.Context, entry storage.Entry) (bool, error) {
	if _, err := sendMedia(c, &tele.Video{File: tele.File{FileID: entry.VideoFileID}}); err != nil {
		return false, fmt.Errorf("send cached video: %w", err)
	}
	if entry.AudioFileID == "" {
		return true, nil
	}
	if _, err := sendMedia(c, &tele.Audio{File: tele.File{FileID: entry.AudioFileID}}); err != nil {
		log.Printf("Не удалось отправить звук из кэша: %v", err)
		if noticeErr := c.Send("Видео отправлено, но звук отправить не удалось"); noticeErr != nil {
			log.Printf("Не удалось отправить уведомление об ошибке звука: %v", noticeErr)
		}
		return true, fmt.Errorf("send cached audio: %w", err)
	}
	return true, nil
}

func getCached(cache storage.Cache, key string) (storage.Entry, bool) {
	if cache == nil {
		return storage.Entry{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), cacheOperationTimeout)
	defer cancel()
	entry, ok, err := cache.Get(ctx, key)
	if err != nil {
		log.Printf("Не удалось прочитать кэш для %s: %v", key, err)
		return storage.Entry{}, false
	}
	return entry, ok
}

func saveCached(cache storage.Cache, key string, entry storage.Entry) {
	if cache == nil || entry.VideoFileID == "" {
		if entry.VideoFileID == "" {
			log.Print("Telegram не вернул file_id видео, запись в кэш не сохранена")
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cacheOperationTimeout)
	defer cancel()
	if err := cache.Save(ctx, key, entry); err != nil {
		log.Printf("Не удалось сохранить видео в кэш: %v", err)
		return
	}
	log.Printf("Видео и file_id сообщений сохранены в кэш: %s", key)
}

func deleteCached(cache storage.Cache, key string) {
	if cache == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cacheOperationTimeout)
	defer cancel()
	if err := cache.Delete(ctx, key); err != nil {
		log.Printf("Не удалось удалить устаревшую запись кэша %s: %v", key, err)
	}
}
