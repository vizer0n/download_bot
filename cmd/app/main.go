package main

import (
	"errors"
	"log"
	"os"
	"os/signal"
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

func loadConfig() (string, string, error) {
	// Variables already present in the environment take precedence over .env.
	_ = godotenv.Load()

	token := os.Getenv("TOKEN")
	if token == "" {
		return "", "", errors.New("TOKEN is not set")
	}

	dbPath := strings.TrimSpace(os.Getenv("DB_PATH"))
	if dbPath == "" {
		dbPath = defaultDBPath
	}
	return token, dbPath, nil
}

func main() {
	token, dbPath, err := loadConfig()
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

	hd.RegisterHandlers(bot, appRouter, store)
	log.Printf("База данных кэша: %s", dbPath)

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
		log.Print("Бот остановлен")
	case <-done:
		log.Print("Бот остановлен")
	}
}
