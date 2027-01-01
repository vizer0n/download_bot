package main

import (
	"os"
	"strings"
	"testing"

	"github.com/joho/godotenv"
	tele "gopkg.in/telebot.v4"
)

func TestNewPollerLongPolling(t *testing.T) {
	poller := newPoller(config{})
	if _, ok := poller.(*tele.LongPoller); !ok {
		t.Fatalf("poller type = %T, want *tele.LongPoller", poller)
	}
}

func TestNewPollerWebhook(t *testing.T) {
	poller := newPoller(config{
		WebhookURL:    "https://bot.example.com/webhook",
		WebhookListen: "127.0.0.1:8080",
		WebhookSecret: "secret",
	})
	webhook, ok := poller.(*tele.Webhook)
	if !ok {
		t.Fatalf("poller type = %T, want *tele.Webhook", poller)
	}
	if webhook.Listen != "127.0.0.1:8080" || webhook.SecretToken != "secret" {
		t.Fatalf("unexpected webhook config: %+v", webhook)
	}
	if webhook.Endpoint == nil || webhook.Endpoint.PublicURL != "https://bot.example.com/webhook" {
		t.Fatalf("unexpected webhook endpoint: %+v", webhook.Endpoint)
	}
}

func TestValidateWebhook(t *testing.T) {
	url := "https://bot.example.com/webhook"
	secret := strings.Repeat("aB-_", 8)
	if err := validateWebhook(url, secret); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][2]string{
		{url, ""}, {url, "too-short"}, {url, secret + "!"}, {url, strings.Repeat("x", 257)},
		{"http://bot.example.com/", secret}, {"https:///hook", secret},
		{"https://login:password@example.com", secret}, {url + "#fragment", secret},
	} {
		if err := validateWebhook(tc[0], tc[1]); err == nil {
			t.Errorf("accepted %q", tc)
		}
	}
}

func TestExampleConfig(t *testing.T) {
	env, err := godotenv.Read("../../.env.example")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	for name, value := range env {
		t.Setenv(name, value)
	}
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "TOKEN") {
		t.Fatal("example must require a token")
	}
	t.Setenv("TOKEN", "offline-test")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DBDriver != "sqlite" || cfg.DBPath != defaultDBPath || cfg.MetricsAddr != defaultMetricsAddr ||
		cfg.WebhookURL != "" || len(cfg.AdminIDs) != 0 || cfg.AlertChatID != 0 {
		t.Fatal("unexpected example settings")
	}
	t.Setenv("ADMIN_IDS", "42,17")
	cfg, err = loadConfig()
	if err != nil || cfg.AlertChatID != 42 {
		t.Fatal("first admin should receive alerts")
	}
	t.Setenv("WEBHOOK_URL", "https://example.com/webhook")
	if _, err := loadConfig(); err == nil {
		t.Fatal("accepted webhook without secret")
	}
	t.Setenv("WEBHOOK_SECRET", strings.Repeat("x", 32))
	t.Setenv("DB_DRIVER", "postgres")
	if _, err := loadConfig(); err == nil {
		t.Fatal("accepted missing PostgreSQL URL")
	}
	t.Setenv("DATABASE_URL", "postgres://localhost/bot_test")
	t.Setenv("ALERT_CHAT_ID", "0")
	cfg, err = loadConfig()
	if err != nil || cfg.AlertChatID != 0 || cfg.DBDriver != "postgres" {
		t.Fatal("invalid postgres/webhook settings")
	}
}

func TestMalformedEnvDoesNotLeakInput(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile(".env", []byte("TOKEN='private-value"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(); err == nil || strings.Contains(err.Error(), "private-value") {
		t.Fatal("expected sanitized config error")
	}
}
