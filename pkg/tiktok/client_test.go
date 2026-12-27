package tiktok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/html"
)

func newTestService(t *testing.T, srv *httptest.Server) *TiktokService {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	s := &TiktokService{Name: "tiktok", extraHosts: []string{u.Hostname()}}
	client := srv.Client()
	client.CheckRedirect = s.checkRedirect
	s.Client = client
	return s
}

func TestMatch(t *testing.T) {
	s := &TiktokService{}
	valid := []string{
		"https://www.tiktok.com/@account._.deleted_5/video/7678326515695717639",
		"https://www.tiktok.com/@irena.ri/video/7610029321402486024?is_from_webapp=1&sender_device=pc",
		"https://vt.tiktok.com/ZSmptJVqf/",
		"https://vm.tiktok.com/ZSmptJVqf/",
		"https://m.tiktok.com/v/123.html",
		"http://tiktok.com/@user/video/1",
		"  https://www.tiktok.com/@user/video/1  ",
	}
	for _, raw := range valid {
		if !s.Match(raw) {
			t.Errorf("Match(%q) = false, want true", raw)
		}
	}

	invalid := []string{
		"",
		"tiktok.com",
		"https://evil.com/tiktok.com",
		"https://evil.com/?next=https://www.tiktok.com/@user/video/1",
		"https://www.tiktok.com.evil.com/@user/video/1",
		"https://www.tiktok.com@evil.com/@user/video/1",
		"http://127.0.0.1/tiktok.com",
		"ftp://www.tiktok.com/@user/video/1",
		"https://www.tiktok.com:8443/@user/video/1",
		"посмотри https://www.tiktok.com/@user/video/1",
		"javascript:alert('tiktok.com')",
	}
	for _, raw := range invalid {
		if s.Match(raw) {
			t.Errorf("Match(%q) = true, want false", raw)
		}
	}
}

func TestFetchPageRetriesTransientErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			http.Error(w, "temporary", http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, "<html>ok</html>")
	}))
	defer srv.Close()
	s := newTestService(t, srv)

	body, err := s.FetchPage(context.Background(), srv.URL+"/page")
	if err != nil {
		t.Fatalf("FetchPage() error = %v", err)
	}
	if string(body) != "<html>ok</html>" {
		t.Fatalf("FetchPage() body = %q", body)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("calls = %d, want 3", got)
	}
}

func TestFetchPageBlocksRedirectOutsideAllowlist(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/", http.StatusFound)
	}))
	defer srv.Close()
	s := newTestService(t, srv)

	_, err := s.FetchPage(context.Background(), srv.URL+"/page")
	if err == nil {
		t.Fatal("FetchPage() error = nil, want redirect error")
	}
	if !errors.Is(err, ErrNotAllowedURL) {
		t.Fatalf("FetchPage() error = %v, want ErrNotAllowedURL in chain", err)
	}
}

func TestDownloadRejectsNon2xxAndDoesNotLeaveFile(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	s := newTestService(t, srv)

	dst := filepath.Join(t.TempDir(), "video.mp4")
	err := s.Download(context.Background(), srv.URL+"/missing.mp4", dst, MediaVideo)
	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusNotFound {
		t.Fatalf("Download() error = %v, want HTTP 404 error", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("404 must not be retried, calls = %d", calls.Load())
	}
	if _, statErr := os.Stat(dst); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("partial file exists after failed download: %v", statErr)
	}
}

func TestDownloadRejectsHTMLContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html>not a video</html>")
	}))
	defer srv.Close()
	s := newTestService(t, srv)

	dst := filepath.Join(t.TempDir(), "video.mp4")
	err := s.Download(context.Background(), srv.URL+"/video.mp4", dst, MediaVideo)
	if !errors.Is(err, ErrInvalidContent) {
		t.Fatalf("Download() error = %v, want ErrInvalidContent", err)
	}
	if _, statErr := os.Stat(dst); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("invalid file was saved: %v", statErr)
	}
}

func TestDownloadRejectsOversizedContentLength(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", strconv.FormatInt(maxVideoSize+1, 10))
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "small body")
	}))
	defer srv.Close()
	s := newTestService(t, srv)

	dst := filepath.Join(t.TempDir(), "video.mp4")
	err := s.Download(context.Background(), srv.URL+"/video.mp4", dst, MediaVideo)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Download() error = %v, want ErrTooLarge", err)
	}
	if _, statErr := os.Stat(dst); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("oversized file was saved: %v", statErr)
	}
}

func TestDownloadRetriesServerError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 2 {
			http.Error(w, "temporary", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = io.WriteString(w, "video bytes")
	}))
	defer srv.Close()
	s := newTestService(t, srv)

	dst := filepath.Join(t.TempDir(), "video.mp4")
	if err := s.Download(context.Background(), srv.URL+"/video.mp4", dst, MediaVideo); err != nil {
		t.Fatalf("Download() error = %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "video bytes" {
		t.Fatalf("downloaded data = %q", data)
	}
}

func TestSanitizeFilePart(t *testing.T) {
	tests := map[string]string{
		"palemik":       "palemik",
		"../../evil":    "evil",
		"a/b\\c..d":     "a_b_c__d",
		"":              "unknown",
		"..":            "unknown",
		"user-name_123": "user-name_123",
		"имя":           "unknown",
	}
	for input, want := range tests {
		if got := sanitizeFilePart(input); got != want {
			t.Errorf("sanitizeFilePart(%q) = %q, want %q", input, got, want)
		}
	}
}

func buildTestPage(t *testing.T, root any) *html.Node {
	t.Helper()
	payload, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	page := "<html><body><script id=\"__UNIVERSAL_DATA_FOR_REHYDRATION__\">" + string(payload) + "</script></body></html>"
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func wrapItem(item any) map[string]any {
	return map[string]any{
		"__DEFAULT_SCOPE__": map[string]any{
			"webapp.video-detail": map[string]any{
				"itemInfo": map[string]any{
					"itemStruct": item,
				},
			},
		},
	}
}

func validItem() map[string]any {
	return map[string]any{
		"id": "7678326515695717639",
		"author": map[string]any{
			"uniqueId": "account._.deleted_5",
		},
		"video": map[string]any{
			"width":       576,
			"height":      1024,
			"duration":    61.2,
			"originCover": "https://p16-common-sign.tiktokcdn-eu.com/cover.jpg",
			"playAddr":    "https://v16m.tiktokcdn-eu.com/video.mp4",
		},
		"music": map[string]any{
			"playUrl":    "https://v45.tiktokcdn-eu.com/music.mp3",
			"authorName": "Исполнитель",
			"title":      "Название",
			"duration":   61,
		},
	}
}

func TestGetVideoInfoFullPayload(t *testing.T) {
	tv := &TiktokVideo{service: &TiktokService{Name: "tiktok"}, html: buildTestPage(t, wrapItem(validItem()))}
	if err := tv.GetVideoInfo(); err != nil {
		t.Fatalf("GetVideoInfo() error = %v", err)
	}
	if tv.videoName != "account___deleted_5__7678326515695717639.mp4" {
		t.Errorf("videoName = %q", tv.videoName)
	}
	if tv.GetVideoID() != "7678326515695717639" {
		t.Errorf("videoID = %q", tv.GetVideoID())
	}
	if tv.GetVideoLink() != "https://v16m.tiktokcdn-eu.com/video.mp4" {
		t.Errorf("videoLink = %q", tv.videoLink)
	}
	if tv.soundName != "account___deleted_5__7678326515695717639.mp3" || tv.GetSoundPerformer() != "Исполнитель" {
		t.Errorf("sound metadata = %q, %q", tv.soundName, tv.GetSoundPerformer())
	}
	if tv.GetDuration() != 61.2 || tv.GetWidth() != 576 || tv.GetHeight() != 1024 {
		t.Errorf("video metadata = duration %v, %vx%v", tv.GetDuration(), tv.GetWidth(), tv.GetHeight())
	}
	if tv.GetSoundDuration() != 61 {
		t.Errorf("sound duration = %v", tv.GetSoundDuration())
	}
}

func TestGetVideoInfoOptionalFieldsMissing(t *testing.T) {
	item := validItem()
	delete(item, "music")
	video := item["video"].(map[string]any)
	delete(video, "originCover")
	tv := &TiktokVideo{service: &TiktokService{Name: "tiktok"}, html: buildTestPage(t, wrapItem(item))}
	if err := tv.GetVideoInfo(); err != nil {
		t.Fatalf("GetVideoInfo() error = %v", err)
	}
	if tv.thumbLink != "" || tv.soundLink != "" {
		t.Errorf("optional links should be empty: thumb=%q sound=%q", tv.thumbLink, tv.soundLink)
	}
}

func TestGetVideoInfoMalformedJSONDoesNotPanic(t *testing.T) {
	item := validItem()
	item["video"] = "unexpected string instead of object"
	tv := &TiktokVideo{service: &TiktokService{Name: "tiktok"}, html: buildTestPage(t, wrapItem(item))}
	if err := tv.GetVideoInfo(); err == nil {
		t.Fatal("GetVideoInfo() error = nil, want decode error")
	}

	item = validItem()
	item["video"].(map[string]any)["playAddr"] = ""
	tv = &TiktokVideo{service: &TiktokService{Name: "tiktok"}, html: buildTestPage(t, wrapItem(item))}
	if err := tv.GetVideoInfo(); !errors.Is(err, ErrVideoNotFound) {
		t.Fatalf("GetVideoInfo() error = %v, want ErrVideoNotFound", err)
	}

	tv = &TiktokVideo{service: &TiktokService{Name: "tiktok"}, html: func() *html.Node {
		doc, _ := html.Parse(strings.NewReader("<html><body>no data</body></html>"))
		return doc
	}()}
	if err := tv.GetVideoInfo(); !errors.Is(err, ErrVideoNotFound) {
		t.Fatalf("GetVideoInfo() without script error = %v, want ErrVideoNotFound", err)
	}
}

func TestGetVideoInfoRejectsForeignMediaURL(t *testing.T) {
	item := validItem()
	item["video"].(map[string]any)["playAddr"] = "http://127.0.0.1/secret"
	tv := &TiktokVideo{service: &TiktokService{Name: "tiktok"}, html: buildTestPage(t, wrapItem(item))}
	if err := tv.GetVideoInfo(); !errors.Is(err, ErrVideoNotFound) {
		t.Fatalf("GetVideoInfo() error = %v, want ErrVideoNotFound", err)
	}
}

func TestGetVideoInfoSanitizesFileNames(t *testing.T) {
	item := validItem()
	item["author"].(map[string]any)["uniqueId"] = "../../evil"
	item["id"] = "../id"
	tv := &TiktokVideo{service: &TiktokService{Name: "tiktok"}, html: buildTestPage(t, wrapItem(item))}
	if err := tv.GetVideoInfo(); err != nil {
		t.Fatalf("GetVideoInfo() error = %v", err)
	}
	if strings.ContainsAny(tv.videoName, `/\`) || strings.Contains(tv.videoName, "..") {
		t.Fatalf("unsafe file name: %q", tv.videoName)
	}
	if filepath.Base(tv.videoName) != tv.videoName {
		t.Fatalf("file name contains path: %q", tv.videoName)
	}
}

func TestTiktokVideoEndToEndWithLocalServer(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			item := validItem()
			item["video"].(map[string]any)["playAddr"] = srv.URL + "/video.mp4"
			item["video"].(map[string]any)["originCover"] = srv.URL + "/cover.jpg"
			delete(item, "music")
			payload, _ := json.Marshal(wrapItem(item))
			_, _ = fmt.Fprintf(w, `<html><body><script id="__UNIVERSAL_DATA_FOR_REHYDRATION__">%s</script></body></html>`, payload)
		case "/video.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = io.WriteString(w, "video bytes")
		case "/cover.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = io.WriteString(w, "jpeg bytes")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := newTestService(t, srv)

	video := NewTiktokVideo(s, srv.URL+"/page")
	if err := video.GetHTML(); err != nil {
		t.Fatalf("GetHTML() error = %v", err)
	}
	if err := video.GetVideoInfo(); err != nil {
		t.Fatalf("GetVideoInfo() error = %v", err)
	}
	if err := video.DownloadAll(); err != nil {
		t.Fatalf("DownloadAll() error = %v", err)
	}
	dir := video.(*TiktokVideo).downloadDir
	if dir == "" {
		t.Fatal("downloadDir is empty")
	}
	if data, err := os.ReadFile(video.GetVideoPath()); err != nil || string(data) != "video bytes" {
		t.Fatalf("video file = %q, err=%v", data, err)
	}
	if video.GetThumbnailPath() == "" {
		t.Fatal("thumbnail path is empty")
	}
	if video.GetSoundPath() != "" {
		t.Fatal("sound path should be empty when music is missing")
	}
	if err := video.Cleanup(); err != nil {
		t.Fatalf("Cleanup() error = %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary directory still exists after Cleanup: %v", err)
	}
}

func TestDownloadAllKeepsVideoWhenOptionalAssetsFail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/video.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = io.WriteString(w, "video bytes")
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	s := newTestService(t, srv)

	tv := &TiktokVideo{
		service:   s,
		videoLink: srv.URL + "/video.mp4",
		videoName: "user__1.mp4",
		thumbLink: srv.URL + "/cover.jpg",
		thumbName: "user__1.jpg",
		soundLink: srv.URL + "/music.mp3",
		soundName: "user__1.mp3",
	}
	if err := tv.DownloadAll(); err != nil {
		t.Fatalf("DownloadAll() error = %v", err)
	}
	if tv.GetVideoPath() == "" {
		t.Fatal("video was not saved")
	}
	if tv.GetThumbnailPath() != "" || tv.GetSoundPath() != "" {
		t.Fatalf("optional assets should be skipped: thumb=%q sound=%q", tv.GetThumbnailPath(), tv.GetSoundPath())
	}
	dir := tv.downloadDir
	if err := tv.Cleanup(); err != nil {
		t.Fatalf("Cleanup() error = %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary directory still exists after Cleanup: %v", err)
	}
}

func TestDownloadAllDownloadsAssetsConcurrently(t *testing.T) {
	arrived := make(chan string, 2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/video.mp4":
			arrived <- "video"
			<-release
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = io.WriteString(w, "video bytes")
		case "/music.mp3":
			arrived <- "audio"
			<-release
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = io.WriteString(w, "audio bytes")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := newTestService(t, srv)

	tv := &TiktokVideo{
		service:   s,
		videoLink: srv.URL + "/video.mp4",
		videoName: "user__1.mp4",
		soundLink: srv.URL + "/music.mp3",
		soundName: "user__1.mp3",
	}
	errCh := make(chan error, 1)
	go func() { errCh <- tv.DownloadAll() }()

	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case name := <-arrived:
			seen[name] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("assets were not requested concurrently, got %v", seen)
		}
	}
	close(release)
	if err := <-errCh; err != nil {
		t.Fatalf("DownloadAll() error = %v", err)
	}
	if err := tv.Cleanup(); err != nil {
		t.Fatalf("Cleanup() error = %v", err)
	}
}
