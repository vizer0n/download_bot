package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"download_bot/pkg/admin"
	hd "download_bot/pkg/handlers"
	"download_bot/pkg/logging"
	"download_bot/pkg/metrics"
	rt "download_bot/pkg/router"
	"download_bot/pkg/storage"
	tt "download_bot/pkg/tiktok"

	"github.com/joho/godotenv"
	tele "gopkg.in/telebot.v4"
)

const (
	defaultDBPath      = "download_bot.db"
	defaultMetricsAddr = "127.0.0.1:9090"
)

type config struct {
	Token                string
	DBDriver             string
	DBPath               string
	DatabaseURL          string
	MetricsAddr          string
	WebhookURL           string
	WebhookListen        string
	WebhookSecret        string
	CacheTTL             time.Duration
	CacheCleanupInterval time.Duration
	HandlerOptions       hd.Options
	AdminIDs             map[int64]struct{}
	AlertChatID          int64
	AlertThreadID        int
}

func envIntAtLeast(name string, fallback, minimum int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum {
		return 0, fmt.Errorf("%s must be an integer >= %d, got %q", name, minimum, raw)
	}
	return value, nil
}

func envInt64(name string, fallback int64) (int64, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer, got %q", name, raw)
	}
	return value, nil
}

func loadConfig() (config, error) {
	// Variables already present in the environment take precedence over .env.
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Parser errors may contain the offending line, including credentials.
		return config{}, errors.New("cannot read .env: check permissions and syntax")
	}

	var cfg config
	cfg.Token = strings.TrimSpace(os.Getenv("TOKEN"))
	if cfg.Token == "" {
		return cfg, errors.New("TOKEN is not set")
	}

	cfg.DBPath = strings.TrimSpace(os.Getenv("DB_PATH"))
	if cfg.DBPath == "" {
		cfg.DBPath = defaultDBPath
	}
	cfg.DatabaseURL = strings.TrimSpace(os.Getenv("DATABASE_URL"))
	cfg.DBDriver = strings.ToLower(strings.TrimSpace(os.Getenv("DB_DRIVER")))
	if cfg.DBDriver == "" {
		if cfg.DatabaseURL != "" {
			cfg.DBDriver = "postgres"
		} else {
			cfg.DBDriver = "sqlite"
		}
	}
	switch cfg.DBDriver {
	case "sqlite":
	case "postgres", "postgresql":
		if cfg.DatabaseURL == "" {
			return cfg, errors.New("DATABASE_URL is required for DB_DRIVER=postgres")
		}
	default:
		return cfg, fmt.Errorf("unsupported DB_DRIVER %q (want sqlite or postgres)", cfg.DBDriver)
	}

	if raw, ok := os.LookupEnv("METRICS_ADDR"); ok {
		raw = strings.TrimSpace(raw)
		switch strings.ToLower(raw) {
		case "", "off", "none":
			cfg.MetricsAddr = ""
		default:
			cfg.MetricsAddr = raw
		}
	} else {
		cfg.MetricsAddr = defaultMetricsAddr
	}

	cfg.WebhookURL = strings.TrimSpace(os.Getenv("WEBHOOK_URL"))
	if cfg.WebhookURL != "" {
		cfg.WebhookListen = strings.TrimSpace(os.Getenv("WEBHOOK_LISTEN"))
		if cfg.WebhookListen == "" {
			cfg.WebhookListen = "127.0.0.1:8080"
		}
		cfg.WebhookSecret = os.Getenv("WEBHOOK_SECRET")
		if err := validateWebhook(cfg.WebhookURL, cfg.WebhookSecret); err != nil {
			return cfg, err
		}
	}

	opts := hd.DefaultOptions()
	var err error
	if opts.Workers, err = envIntAtLeast("BOT_WORKERS", opts.Workers, 1); err != nil {
		return cfg, err
	}
	if opts.QueueSize, err = envIntAtLeast("BOT_QUEUE_SIZE", opts.QueueSize, 1); err != nil {
		return cfg, err
	}
	if opts.RateLimit, err = envIntAtLeast("RATE_LIMIT_MAX", opts.RateLimit, 1); err != nil {
		return cfg, err
	}
	windowSeconds, err := envIntAtLeast("RATE_LIMIT_WINDOW_SECONDS", int(opts.RateLimitWindow/time.Second), 1)
	if err != nil {
		return cfg, err
	}
	opts.RateLimitWindow = time.Duration(windowSeconds) * time.Second
	cfg.HandlerOptions = opts

	ttlDays, err := envIntAtLeast("CACHE_TTL_DAYS", 30, 0)
	if err != nil {
		return cfg, err
	}
	cleanupMinutes, err := envIntAtLeast("CACHE_CLEANUP_INTERVAL_MINUTES", 60, 0)
	if err != nil {
		return cfg, err
	}
	cfg.CacheTTL = time.Duration(ttlDays) * 24 * time.Hour
	cfg.CacheCleanupInterval = time.Duration(cleanupMinutes) * time.Minute

	adminIDs, firstAdmin, err := admin.ParseAdminIDs(os.Getenv("ADMIN_IDS"))
	if err != nil {
		return cfg, err
	}
	cfg.AdminIDs = adminIDs
	if cfg.AlertChatID, err = envInt64("ALERT_CHAT_ID", firstAdmin); err != nil {
		return cfg, err
	}
	alertThreadID, err := envInt64("ALERT_THREAD_ID", 0)
	if err != nil || alertThreadID < 0 {
		return cfg, fmt.Errorf("ALERT_THREAD_ID must be a non-negative integer: %q", os.Getenv("ALERT_THREAD_ID"))
	}
	cfg.AlertThreadID = int(alertThreadID)
	return cfg, nil
}

var webhookSecretPattern = regexp.MustCompile("^[A-Za-z0-9_-]{32,256}$")

func validateWebhook(rawURL, secret string) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("WEBHOOK_URL must be an HTTPS URL without credentials or fragment")
	}
	if !webhookSecretPattern.MatchString(secret) {
		return errors.New("WEBHOOK_SECRET must contain 32–256 characters (A-Z, a-z, 0-9, _ or -) when WEBHOOK_URL is set")
	}
	return nil
}

func openStore(cfg config) (*storage.Store, error) {
	switch cfg.DBDriver {
	case "postgres", "postgresql":
		return storage.OpenPostgres(cfg.DatabaseURL)
	default:
		return storage.Open(cfg.DBPath)
	}
}

func newPoller(cfg config) tele.Poller {
	if cfg.WebhookURL != "" {
		return &tele.Webhook{
			Listen:         cfg.WebhookListen,
			Endpoint:       &tele.WebhookEndpoint{PublicURL: cfg.WebhookURL},
			SecretToken:    cfg.WebhookSecret,
			MaxConnections: 40,
		}
	}
	return &tele.LongPoller{Timeout: 10 * time.Second}
}

func runCacheCleanup(ctx context.Context, store *storage.Store, ttl, interval time.Duration) {
	if ttl <= 0 || interval <= 0 {
		return
	}
	cleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		deleted, err := store.DeleteOlderThan(cleanupCtx, time.Now().Add(-ttl))
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("Ошибка очистки кэша: %v", err)
			}
			return
		}
		if deleted > 0 {
			log.Printf("Из кэша удалено старых записей: %d", deleted)
		}
	}

	cleanup()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cleanup()
		}
	}
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}

	store, err := openStore(cfg)
	if err != nil {
		if cfg.DatabaseURL != "" {
			log.Fatal("Не удалось открыть хранилище. Проверьте DATABASE_URL и доступ к базе.")
		}
		log.Fatalf("Не удалось открыть хранилище: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("Не удалось закрыть хранилище: %v", err)
		}
	}()

	appCtx, cancelApp := context.WithCancel(context.Background())
	defer cancelApp()

	m := metrics.New()
	cfg.HandlerOptions.Metrics = m
	if cfg.MetricsAddr != "" {
		go func() {
			if err := metrics.Serve(appCtx, cfg.MetricsAddr, m); err != nil {
				log.Printf("HTTP-сервер метрик остановлен с ошибкой: %v", err)
			}
		}()
		log.Printf("Метрики: http://%s/metrics", cfg.MetricsAddr)
	}
	if cfg.CacheTTL > 0 && cfg.CacheCleanupInterval > 0 {
		go runCacheCleanup(appCtx, store, cfg.CacheTTL, cfg.CacheCleanupInterval)
		log.Printf("Очистка кэша: TTL %s, интервал %s", cfg.CacheTTL, cfg.CacheCleanupInterval)
	}

	tiktok := tt.NewTiktokClient()
	appRouter := rt.NewRouter(tiktok)

	pref := tele.Settings{
		Token:  cfg.Token,
		Poller: newPoller(cfg),
		OnError: func(err error, _ tele.Context) {
			log.Printf("Ошибка telebot: %v", err)
		},
	}
	bot, err := tele.NewBot(pref)
	if err != nil {
		log.Fatal("Не удалось подключиться к Telegram. Проверьте TOKEN и доступ к сети.")
	}

	alertChatID := cfg.AlertChatID
	var alertFunc logging.AlertFunc
	if alertChatID != 0 {
		alertFunc = func(ctx context.Context, text string) error {
			var opts []interface{}
			if cfg.AlertThreadID != 0 {
				opts = append(opts, &tele.Topic{ThreadID: cfg.AlertThreadID})
			}
			_, err := bot.Send(&tele.Chat{ID: alertChatID}, text, opts...)
			return err
		}
	}
	alertHandler := logging.NewAlertHandler(
		slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}),
		store,
		alertFunc, cfg.Token, cfg.WebhookSecret, cfg.DatabaseURL,
	)
	slog.SetDefault(slog.New(alertHandler))
	defer alertHandler.Flush()

	if cfg.WebhookURL != "" {
		webhook := pref.Poller.(*tele.Webhook)
		if err := bot.SetWebhook(webhook); err != nil {
			log.Fatal("Не удалось установить webhook. Проверьте WEBHOOK_URL и доступ к Telegram.")
		}
		webhook.IgnoreSetWebhook = true
		log.Printf("Режим webhook (локальный адрес %s)", cfg.WebhookListen)
	} else {
		if err := bot.RemoveWebhook(false); err != nil {
			log.Printf("Не удалось удалить старый webhook: %v", err)
		}
		log.Print("Режим long polling")
	}

	adminService := admin.New(bot, store, admin.Config{AdminIDs: cfg.AdminIDs})
	defer adminService.Close()
	bot.Use(adminService.Middleware())
	adminService.Register(bot)
	log.Printf("Администраторов: %d, алерты включены: %t", len(cfg.AdminIDs), alertChatID != 0)

	queue := hd.RegisterHandlers(bot, appRouter, store, cfg.HandlerOptions)
	defer queue.Stop()

	log.Printf(
		"Хранилище: %s (%s); воркеры: %d; размер очереди: %d; лимит: %d запросов за %s",
		cfg.DBPath, cfg.DBDriver, cfg.HandlerOptions.Workers, cfg.HandlerOptions.QueueSize,
		cfg.HandlerOptions.RateLimit, cfg.HandlerOptions.RateLimitWindow,
	)

	done := make(chan struct{})
	go func() {
		defer close(done)
		bot.Start()
	}()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	select {
	case sig := <-signals:
		log.Printf("Получен сигнал %s, остановка бота...", sig)
		bot.Stop()
		<-done
		queue.Stop()
		adminService.Close()
		cancelApp()
		alertHandler.Flush()
		log.Print("Бот остановлен")
	case <-done:
		log.Print("Бот остановлен")
	}
}
