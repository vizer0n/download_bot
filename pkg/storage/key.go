package storage

import (
	"net/url"
	"strings"
)

// CacheKey reduces cosmetic URL differences to one key. TikTok video links with
// /video/<id> are keyed by the video id, so tracking parameters, http/https,
// www and mobile hosts all hit the same cache entry.
func CacheKey(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}

	host := strings.ToLower(u.Hostname())
	if host != "tiktok.com" && !strings.HasSuffix(host, ".tiktok.com") {
		return raw
	}
	if id := tiktokVideoID(u.Path); id != "" {
		return VideoCacheKey(id)
	}

	u.Scheme = "https"
	u.Host = strings.TrimPrefix(strings.ToLower(u.Host), "www.")
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.Fragment = ""
	if host == "vt.tiktok.com" || host == "vm.tiktok.com" {
		u.RawQuery = ""
		u.ForceQuery = false
	}
	return u.String()
}

// VideoCacheKey returns the canonical cache key for a TikTok video id.
func VideoCacheKey(videoID string) string {
	return "tiktok:video:" + videoID
}

func tiktokVideoID(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, part := range parts {
		if part == "video" && i+1 < len(parts) && isDigits(parts[i+1]) {
			return parts[i+1]
		}
	}
	return ""
}

func isDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
