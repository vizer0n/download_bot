package main

import (
	"errors"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	hd "download_bot/pkg/handlers"
	rt "download_bot/pkg/router"
	tt "download_bot/pkg/tiktok"

	"github.com/joho/godotenv"
	tele "gopkg.in/telebot.v4"
)

func loadConfig() (string, hd.ChatAllowlist, error) {
	// Variables already present in the environment take precedence over .env.
	_ = godotenv.Load()

	token := os.Getenv("TOKEN")
	if token == "" {
		return "", nil, errors.New("TOKEN is not set")
	}

	allowed, err := hd.ParseAllowedChats(os.Getenv("ALLOWED_CHAT_IDS"))
	if err != nil {
		return "", nil, err
	}
	if len(allowed) == 0 {
		return "", nil, errors.New("ALLOWED_CHAT_IDS is empty")
	}
	return token, allowed, nil
}

func main() {
	token, allowed, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}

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

	hd.RegisterHandlers(bot, appRouter, allowed)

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
