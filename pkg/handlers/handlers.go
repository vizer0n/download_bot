package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"download_bot/pkg/dispatcher"
	"download_bot/pkg/interfaces"
	"download_bot/pkg/metrics"
	"download_bot/pkg/ratelimit"
	"download_bot/pkg/router"
	"download_bot/pkg/storage"

	"golang.org/x/sync/singleflight"
	tele "gopkg.in/telebot.v4"
)

const (
	cacheOperationTimeout = 2 * time.Second
	lockOperationTimeout  = 3 * time.Second
	linkWaitTimeout       = 10 * time.Minute
)

var (
	errFetchStage     = errors.New("handlers: fetch failed")
	errDownloadStage  = errors.New("handlers: download failed")
	errVideoSendStage = errors.New("handlers: video send failed")
)

type Options struct {
	Workers         int
	QueueSize       int
	RateLimit       int
	RateLimitWindow time.Duration
	Metrics         *metrics.Metrics
}

func DefaultOptions() Options {
	return Options{
		Workers:         3,
		QueueSize:       100,
		RateLimit:       5,
		RateLimitWindow: time.Minute,
	}
}

func (o Options) withDefaults() Options {
	defaults := DefaultOptions()
	if o.Workers <= 0 {
		o.Workers = defaults.Workers
	}
	if o.QueueSize <= 0 {
		o.QueueSize = defaults.QueueSize
	}
	if o.RateLimit <= 0 {
		o.RateLimit = defaults.RateLimit
	}
	if o.RateLimitWindow <= 0 {
		o.RateLimitWindow = defaults.RateLimitWindow
	}
	return o
}

type processor struct {
	router  *router.Router
	cache   storage.Cache
	locker  storage.Locker
	metrics *metrics.Metrics
	group   singleflight.Group
}

type freshResult struct {
	entry       storage.Entry
	deliveredTo int64
	audioFailed bool
}

func newProcessor(rt *router.Router, cache storage.Cache) *processor {
	p := &processor{router: rt, cache: cache}
	if locker, ok := cache.(storage.Locker); ok {
		p.locker = locker
	}
	return p
}

// RegisterHandlers wires handlers and returns the dispatcher that must be stopped on shutdown.
func RegisterHandlers(bot *tele.Bot, rt *router.Router, cache storage.Cache, opts Options) *dispatcher.Dispatcher {
	opts = opts.withDefaults()
	proc := newProcessor(rt, cache)
	if opts.Metrics == nil {
		opts.Metrics = metrics.New()
	}
	proc.metrics = opts.Metrics
	limiter := ratelimit.New(opts.RateLimit, opts.RateLimitWindow)
	queue := dispatcher.New(opts.Workers, opts.QueueSize, func(err error) {
		slog.Error("handler_worker_error", "err", err)
	})

	bot.Handle("/start", withRecover(startHandler()))
	bot.Handle(tele.OnText, withRecover(textHandler(proc, queue, limiter)))
	return queue
}

func runSafely(c tele.Context, fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("handler_panic", "panic", r, "stack", string(debug.Stack()))
			if sendErr := c.Send("Произошла внутренняя ошибка, попробуйте позже"); sendErr != nil {
				slog.Error("handler_error_notice_failed", "err", sendErr)
			}
			err = fmt.Errorf("handlers: panic: %v", r)
		}
	}()
	return fn()
}

func withRecover(next tele.HandlerFunc) tele.HandlerFunc {
	return func(c tele.Context) error {
		return runSafely(c, func() error { return next(c) })
	}
}

func startHandler() tele.HandlerFunc {
	return func(c tele.Context) error {
		return c.Send("Привет! Отправь ссылку на видео TikTok, и я скачаю его")
	}
}

func rateKey(c tele.Context) int64 {
	if message := c.Message(); message != nil && message.Sender != nil && message.Sender.ID != 0 {
		return message.Sender.ID
	}
	return c.Chat().ID
}

func retrySeconds(d time.Duration) int {
	seconds := int(math.Ceil(d.Seconds()))
	if seconds < 1 {
		return 1
	}
	return seconds
}

func textHandler(proc *processor, queue *dispatcher.Dispatcher, limiter *ratelimit.Limiter) tele.HandlerFunc {
	return func(c tele.Context) error {
		message := c.Message()
		if message == nil {
			return nil
		}

		chat := c.Chat()
		text := strings.TrimSpace(message.Text)
		if limiter != nil {
			if allowed, retryAfter := limiter.Allow(rateKey(c)); !allowed {
				proc.metrics.RateLimited()
				return c.Send(fmt.Sprintf(
					"Слишком много запросов. Попробуйте через %d сек.", retrySeconds(retryAfter),
				))
			}
		}

		// Reject non-video messages before they take a place in the shared queue.
		service, link, err := normalizeInput(proc.router, text)
		if err != nil {
			return c.Send(err.Error())
		}

		err = queue.Submit(chat.ID, func() error {
			return runSafely(c, func() error {
				// A queued job must not hold a PostgreSQL connection.
				releaseChat, acquired := proc.tryLock("chat", strconv.FormatInt(chat.ID, 10))
				if !acquired {
					proc.metrics.QueueBusy()
					return c.Send("Предыдущий запрос ещё обрабатывается. Дождитесь ответа.")
				}
				defer releaseChat()
				return proc.handleVideo(c, service, link)
			})
		})
		switch {
		case errors.Is(err, dispatcher.ErrBusy):
			proc.metrics.QueueBusy()
			return c.Send("Предыдущий запрос ещё обрабатывается. Дождитесь ответа.")
		case errors.Is(err, dispatcher.ErrQueueFull):
			proc.metrics.QueueFull()
			return c.Send("Сейчас слишком много запросов. Попробуйте позже.")
		case err != nil:
			return err
		default:
			return nil
		}
	}
}

func (p *processor) handleVideo(c tele.Context, service interfaces.VideoService, text string) error {
	started := time.Now()
	defer func() { p.metrics.ObserveRequest(time.Since(started)) }()

	key := storage.CacheKey(text)
	if entry, ok := getCached(p.cache, key); ok {
		videoSent, cacheErr := sendCached(c, entry)
		if cacheErr == nil {
			p.metrics.CacheHit()
			log.Print("Видео отправлено из кэша")
			return nil
		}
		log.Printf("Не удалось отправить запись кэша: %v", cacheErr)
		if !invalidFileID(cacheErr) {
			if videoSent {
				return nil
			}
			return cacheErr
		}
		deleteCached(p.cache, key)
		if videoSent {
			p.metrics.CacheHit()
			return nil
		}
	}
	p.metrics.CacheMiss()

	// Coalesce concurrent requests for the same link: one worker downloads and uploads
	// the media, while the others receive the resulting file_id and send it themselves.
	value, err, _ := p.group.Do(key, func() (interface{}, error) {
		return p.freshOrWait(c, service, text, key)
	})
	if err != nil {
		slog.Error("video_processing_failed", "key", key, "err", err)
		return c.Send(userMessage(err))
	}
	result, ok := value.(freshResult)
	if !ok {
		return errors.New("handlers: unexpected singleflight result")
	}

	if result.deliveredTo == c.Chat().ID {
		if result.audioFailed {
			notifyAudioFailure(c)
		}
		return nil
	}

	if result.entry.VideoFileID == "" {
		return c.Send("Произошла ошибка при отправке видео, приносим свои извинения")
	}
	videoSent, cacheErr := sendCached(c, result.entry)
	if cacheErr != nil {
		slog.Error("shared_result_send_failed", "key", key, "err", cacheErr)
		if invalidFileID(cacheErr) {
			deleteCached(p.cache, key)
		}
		if videoSent {
			return nil
		}
		return c.Send("Произошла ошибка при отправке видео, приносим свои извинения")
	}
	log.Print("Видео отправлено из общего результата")
	if result.audioFailed {
		notifyAudioFailure(c)
	}
	return nil
}

func (p *processor) tryLock(namespace, id string) (func(), bool) {
	if p.locker == nil {
		return func() {}, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), lockOperationTimeout)
	defer cancel()
	release, acquired, err := p.locker.TryLock(ctx, namespace, id)
	if err != nil {
		slog.Error("distributed_lock_failed", "namespace", namespace, "id", id, "err", err)
		return func() {}, true
	}
	if !acquired {
		return nil, false
	}
	if release == nil {
		release = func() {}
	}
	return release, true
}

// freshOrWait serializes downloads of one link across instances. The first
// instance with the PostgreSQL advisory lock downloads and uploads the video;
// the others wait for the cache row and send it using file_id.
func (p *processor) freshOrWait(c tele.Context, service interfaces.VideoService, text, key string) (freshResult, error) {
	deadline := time.Now().Add(linkWaitTimeout)
	for {
		release, acquired := p.tryLock("link", key)
		if acquired {
			defer release()
			if entry, ok := getCached(p.cache, key); ok {
				return freshResult{entry: entry}, nil
			}
			return p.fresh(c, service, text, key)
		}
		if entry, ok := getCached(p.cache, key); ok {
			return freshResult{entry: entry}, nil
		}
		if time.Now().After(deadline) {
			return freshResult{}, errors.New("handlers: timed out waiting for video from another instance")
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func (p *processor) fresh(c tele.Context, service interfaces.VideoService, text, key string) (result freshResult, err error) {
	started := time.Now()
	defer func() { p.metrics.ObserveFresh(time.Since(started), err) }()

	video := service.NewVideo(text)
	defer func() {
		if err := video.Cleanup(); err != nil {
			slog.Error("temp_cleanup_failed", "err", err)
		}
	}()

	if err := video.GetHTML(); err != nil {
		return freshResult{}, fmt.Errorf("%w: %v", errFetchStage, err)
	}
	if err := video.GetVideoInfo(); err != nil {
		return freshResult{}, fmt.Errorf("%w: %v", errFetchStage, err)
	}

	log.Print("Начата загрузка видео...")
	if err := video.DownloadAll(); err != nil {
		return freshResult{}, fmt.Errorf("%w: %v", errDownloadStage, err)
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
		return freshResult{}, fmt.Errorf("%w: %v", errVideoSendStage, err)
	}
	log.Print("Видео отправлено!")

	var entry storage.Entry
	if sentVideo != nil && sentVideo.Video != nil {
		entry.VideoFileID = sentVideo.Video.FileID
	}

	audioFailed := false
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
			audioFailed = true
			canCache = false
			slog.Error("audio_send_failed", "err", sendErr)
		} else {
			if sentAudio != nil && sentAudio.Audio != nil {
				entry.AudioFileID = sentAudio.Audio.FileID
			} else {
				canCache = false
			}
			log.Print("Звук отправлен!")
		}
	}

	if canCache {
		canonical := key
		if id := video.GetVideoID(); id != "" {
			canonical = storage.VideoCacheKey(id)
		}
		saveCached(p.cache, canonical, entry)
		if canonical != key {
			saveAliasCached(p.cache, key, canonical)
		}
	} else {
		log.Print("Кэш не сохранён: не все медиа удалось отправить")
	}

	return freshResult{entry: entry, deliveredTo: c.Chat().ID, audioFailed: audioFailed}, nil
}

func userMessage(err error) string {
	switch {
	case errors.Is(err, errFetchStage):
		return "Произошла ошибка, попробуйте позже"
	case errors.Is(err, errDownloadStage):
		return "Не удалось скачать видео, отправьте ссылку ещё раз"
	case errors.Is(err, errVideoSendStage):
		return "Произошла ошибка при отправке видео, приносим свои извинения"
	default:
		return "Произошла ошибка, попробуйте позже"
	}
}

func notifyAudioFailure(c tele.Context) {
	if err := c.Send("Видео отправлено, но звук отправить не удалось"); err != nil {
		slog.Error("audio_failure_notice_failed", "err", err)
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

// Only invalidate shared media when Telegram rejects the file identifier.
// Flood limits, chat permissions and network failures are unrelated to the cache.
func invalidFileID(err error) bool {
	var apiErr *tele.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 400 {
		return false
	}
	msg := strings.ToLower(apiErr.Description)
	return strings.Contains(msg, "wrong file identifier") ||
		strings.Contains(msg, "wrong remote file id") ||
		strings.Contains(msg, "file_reference_expired") ||
		strings.Contains(msg, "file_id_invalid")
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
		notifyAudioFailure(c)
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
		slog.Error("cache_read_failed", "key", key, "err", err)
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
		slog.Error("cache_save_failed", "key", key, "err", err)
		return
	}
	log.Print("Медиа сохранены в кэш")
}

func saveAliasCached(cache storage.Cache, alias, target string) {
	if cache == nil || alias == "" || alias == target {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cacheOperationTimeout)
	defer cancel()
	if err := cache.SaveAlias(ctx, alias, target); err != nil {
		slog.Error("cache_alias_save_failed", "alias", alias, "target", target, "err", err)
		return
	}
	log.Print("Сохранён алиас кэша")
}

func deleteCached(cache storage.Cache, key string) {
	if cache == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), cacheOperationTimeout)
	defer cancel()
	if err := cache.Delete(ctx, key); err != nil {
		slog.Error("cache_delete_failed", "key", key, "err", err)
	}
}
