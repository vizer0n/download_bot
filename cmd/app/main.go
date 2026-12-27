package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	hd "download_bot/pkg/handlers"
	rt "download_bot/pkg/router"
	"download_bot/pkg/storage"
	tt "download_bot/pkg/tiktok"

	"github.com/joho/godotenv"
	tele "gopkg.in/telebot.v4"
)

const defaultDBPath = "download_bot.db"

func envPositiveInt(name string, fallback int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer, got %q", name, raw)
	}
	return value, nil
}

func loadConfig() (string, string, hd.Options, error) {
	// Variables already present in the environment take precedence over .env.
	_ = godotenv.Load()

	token := os.Getenv("TOKEN")
	if token == "" {
		return "", "", hd.Options{}, errors.New("TOKEN is not set")
	}

	dbPath := strings.TrimSpace(os.Getenv("DB_PATH"))
	if dbPath == "" {
		dbPath = defaultDBPath
	}

	opts := hd.DefaultOptions()
	var err error
	if opts.Workers, err = envPositiveInt("BOT_WORKERS", opts.Workers); err != nil {
		return "", "", hd.Options{}, err
	}
	if opts.QueueSize, err = envPositiveInt("BOT_QUEUE_SIZE", opts.QueueSize); err != nil {
		return "", "", hd.Options{}, err
	}
	if opts.RateLimit, err = envPositiveInt("RATE_LIMIT_MAX", opts.RateLimit); err != nil {
		return "", "", hd.Options{}, err
	}
	windowSeconds, err := envPositiveInt("RATE_LIMIT_WINDOW_SECONDS", int(opts.RateLimitWindow/time.Second))
	if err != nil {
		return "", "", hd.Options{}, err
	}
	opts.RateLimitWindow = time.Duration(windowSeconds) * time.Second

	return token, dbPath, opts, nil
}

func main() {
	token, dbPath, opts, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}

	store, err := storage.Open(dbPath)
	if err != nil {
		log.Fatalf("Не удалось открыть базу данных %s: %v", dbPath, err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("Не удалось закрыть базу данных: %v", err)
		}
	}()

	tiktok := tt.NewTiktokClient()
	appRouter := rt.NewRouter(tiktok)

	pref := tele.Settings{
		Token:  token,
		Poller: &tele.LongPoller{Timeout: 10 * time.Second},
	}
	bot, err := tele.NewBot(pref)
	if err != nil {
		log.Fatal(err)
	}

	queue := hd.RegisterHandlers(bot, appRouter, store, opts)
	defer queue.Stop()

	log.Printf(
		"База данных кэша: %s; воркеры: %d; размер очереди: %d; лимит: %d запросов за %s",
		dbPath, opts.Workers, opts.QueueSize, opts.RateLimit, opts.RateLimitWindow,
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
		log.Print("Бот остановлен")
	case <-done:
		log.Print("Бот остановлен")
	}
}
