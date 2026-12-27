package storage

import "testing"

func TestCacheKey(t *testing.T) {
	const canonical = "tiktok:video:7678326515695717639"
	tests := map[string]string{
		"https://www.tiktok.com/@account._.deleted_5/video/7678326515695717639?is_from_webapp=1&sender_device=pc": canonical,
		"http://m.tiktok.com/@account._.deleted_5/video/7678326515695717639#fragment":                             canonical,
		"  https://tiktok.com/@someone/video/7678326515695717639/  ":                                              canonical,
		"https://vt.tiktok.com/ZSmptJVqf/?utm_source=x":                                                           "https://vt.tiktok.com/ZSmptJVqf?utm_source=x",
		"  https://example.com/video/1?x=1  ":                                                                     "https://example.com/video/1?x=1",
		"not a url":                                                                                               "not a url",
	}
	for raw, want := range tests {
		if got := CacheKey(raw); got != want {
			t.Errorf("CacheKey(%q) = %q, want %q", raw, got, want)
		}
	}
}
