package main

import (
	"testing"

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
