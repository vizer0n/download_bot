package handlers

import (
	"errors"
	"regexp"
	"strings"
	"unicode"

	"download_bot/pkg/interfaces"
	"download_bot/pkg/router"
	"download_bot/pkg/storage"
)

var urlStartPattern = regexp.MustCompile(`(?i)https?://`)

var errMultipleLinks = errors.New("Отправьте одну ссылку на видео за раз.")

// extractURLs finds http(s) URLs in a message. It also splits URLs that were
// pasted twice without a separator, e.g. "https://vt.tiktok.com/Xhttps://vt.tiktok.com/X".
func extractURLs(text string) []string {
	starts := urlStartPattern.FindAllStringIndex(text, -1)
	urls := make([]string, 0, len(starts))
	for i, loc := range starts {
		end := len(text)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		candidate := text[loc[0]:end]
		if idx := strings.IndexFunc(candidate, unicode.IsSpace); idx >= 0 {
			candidate = candidate[:idx]
		}
		candidate = strings.TrimRight(candidate, ".,;:!?)>\"']}")
		if candidate != "" {
			urls = append(urls, candidate)
		}
	}
	return urls
}

// normalizeInput extracts and deduplicates valid links. If all links point to
// the same cached video, the first one is used for lookup and downloading.
func normalizeInput(rt *router.Router, text string) (interfaces.VideoService, string, error) {
	candidates := extractURLs(text)
	var chosenService interfaces.VideoService
	var chosen, chosenKey string
	for _, candidate := range candidates {
		service, err := rt.Resolve(candidate)
		if err != nil {
			continue
		}
		key := storage.CacheKey(candidate)
		if chosenService == nil {
			chosenService, chosen, chosenKey = service, candidate, key
			continue
		}
		if service.GetName() != chosenService.GetName() || key != chosenKey {
			return nil, "", errMultipleLinks
		}
	}
	if chosenService != nil {
		return chosenService, chosen, nil
	}

	// Keep the router's original "Неизвестный сервис" error for non-URL messages.
	_, err := rt.Resolve(strings.TrimSpace(text))
	return nil, "", err
}
