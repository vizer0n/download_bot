package router

import (
	"strings"
	"testing"

	"download_bot/pkg/interfaces"
)

type stubService struct {
	name  string
	match string
}

func (s stubService) GetName() string { return s.name }
func (s stubService) NewVideo(string) interfaces.VideoObject {
	return nil
}
func (s stubService) Match(rawURL string) bool { return strings.Contains(rawURL, s.match) }

func TestResolve(t *testing.T) {
	r := NewRouter(
		stubService{name: "tiktok", match: "tiktok.com"},
		stubService{name: "youtube", match: "youtube.com"},
	)

	service, err := r.Resolve("https://www.tiktok.com/@user/video/1")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if service.GetName() != "tiktok" {
		t.Fatalf("Resolve() service = %q, want tiktok", service.GetName())
	}

	if _, err := r.Resolve("https://example.com/video"); err == nil {
		t.Fatal("Resolve() error = nil for unknown service")
	}
}

func TestResolveFirstMatchWins(t *testing.T) {
	r := NewRouter(
		stubService{name: "first", match: "example.com"},
		stubService{name: "second", match: "example.com"},
	)
	service, err := r.Resolve("https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	if service.GetName() != "first" {
		t.Fatalf("Resolve() service = %q, want first", service.GetName())
	}
}
