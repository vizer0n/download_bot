package handlers

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"download_bot/pkg/interfaces"
	"download_bot/pkg/metrics"
	"download_bot/pkg/router"
	"download_bot/pkg/storage"
	tt "download_bot/pkg/tiktok"

	tele "gopkg.in/telebot.v4"
)

type fakeAPI struct {
	tele.API
	sent              []interface{}
	videoFileID       string
	audioFileID       string
	failVideoFileIDs  map[string]bool
	failAudioFileIDs  map[string]bool
	failAudioUpload   bool
	internalSendError error
}

func (a *fakeAPI) Send(_ tele.Recipient, what interface{}, _ ...interface{}) (*tele.Message, error) {
	a.sent = append(a.sent, what)
	switch media := what.(type) {
	case *tele.Video:
		if a.internalSendError != nil {
			return nil, a.internalSendError
		}
		if a.failVideoFileIDs[media.FileID] {
			return nil, tele.ErrWrongFileID
		}
		fileID := a.videoFileID
		if fileID == "" {
			fileID = "video-file-id"
		}
		return &tele.Message{Video: &tele.Video{File: tele.File{FileID: fileID}}}, nil
	case *tele.Audio:
		if a.internalSendError != nil {
			return nil, a.internalSendError
		}
		if a.failAudioUpload && media.FileID == "" {
			return nil, errors.New("audio upload failed")
		}
		if a.failAudioFileIDs[media.FileID] {
			return nil, tele.ErrWrongFileIDLength
		}
		fileID := a.audioFileID
		if fileID == "" {
			fileID = "audio-file-id"
		}
		return &tele.Message{Audio: &tele.Audio{File: tele.File{FileID: fileID}}}, nil
	default:
		return &tele.Message{}, nil
	}
}

type fakeContext struct {
	tele.Context
	chat   *tele.Chat
	msg    *tele.Message
	api    *fakeAPI
	notify int
}

func (c *fakeContext) Chat() *tele.Chat          { return c.chat }
func (c *fakeContext) Message() *tele.Message    { return c.msg }
func (c *fakeContext) Bot() tele.API             { return c.api }
func (c *fakeContext) Recipient() tele.Recipient { return c.chat }
func (c *fakeContext) ThreadID() int             { return 0 }
func (c *fakeContext) Notify(tele.ChatAction) error {
	c.notify++
	return nil
}
func (c *fakeContext) Send(what interface{}, opts ...interface{}) error {
	_, err := c.api.Send(c.chat, what, opts...)
	return err
}

func newContext(chatID int64, text string) *fakeContext {
	return &fakeContext{
		chat: &tele.Chat{ID: chatID, Username: "tester"},
		msg:  &tele.Message{Text: text},
		api:  &fakeAPI{},
	}
}

func (p *processor) handleText(c tele.Context, text string) error {
	service, link, err := normalizeInput(p.router, text)
	if err != nil {
		return c.Send(err.Error())
	}
	return p.handleVideo(c, service, link)
}

func syncTextHandler(rt *router.Router, cache storage.Cache) tele.HandlerFunc {
	proc := newProcessor(rt, cache)
	return func(c tele.Context) error {
		return proc.handleText(c, strings.TrimSpace(c.Message().Text))
	}
}

type stubVideo struct {
	panicHTML       bool
	downloadErr     error
	videoPath       string
	thumbPath       string
	soundPath       string
	videoID         string
	cleanupCalled   bool
	downloadStarted chan struct{}
	downloadRelease chan struct{}
}

func (v *stubVideo) GetServiceName() string { return "stub" }
func (v *stubVideo) GetHTML() error {
	if v.panicHTML {
		panic("boom")
	}
	return nil
}
func (v *stubVideo) GetVideoInfo() error       { return nil }
func (v *stubVideo) GetVideoPath() string      { return v.videoPath }
func (v *stubVideo) GetThumbnailPath() string  { return v.thumbPath }
func (v *stubVideo) GetSoundPath() string      { return v.soundPath }
func (v *stubVideo) GetSoundPerformer() string { return "performer" }
func (v *stubVideo) GetSoundTitle() string     { return "title" }
func (v *stubVideo) GetSoundName() string      { return "sound.mp3" }
func (v *stubVideo) GetDuration() float64      { return 1 }
func (v *stubVideo) GetSoundDuration() float64 { return 1 }
func (v *stubVideo) GetWidth() float64         { return 10 }
func (v *stubVideo) GetHeight() float64        { return 20 }
func (v *stubVideo) GetVideoName() string      { return "video.mp4" }
func (v *stubVideo) GetVideoLink() string      { return "link" }
func (v *stubVideo) GetVideoID() string        { return v.videoID }
func (v *stubVideo) DownloadAll() error {
	if v.downloadStarted != nil {
		close(v.downloadStarted)
		<-v.downloadRelease
	}
	return v.downloadErr
}
func (v *stubVideo) Cleanup() error { v.cleanupCalled = true; return nil }

type stubService struct {
	video         *stubVideo
	newVideoCalls int
}

func (s *stubService) GetName() string                        { return "stub" }
func (s *stubService) NewVideo(string) interfaces.VideoObject { s.newVideoCalls++; return s.video }
func (s *stubService) Match(string) bool                      { return true }

type stubStore struct {
	entry        storage.Entry
	found        bool
	getErr       error
	saveErr      error
	deleteErr    error
	getKeys      []string
	savedKey     string
	savedEntry   storage.Entry
	savedKeys    []string
	savedAliases []aliasRecord
	deletedKeys  []string
}

type aliasRecord struct {
	alias  string
	target string
}

func (s *stubStore) Get(_ context.Context, link string) (storage.Entry, bool, error) {
	s.getKeys = append(s.getKeys, link)
	return s.entry, s.found, s.getErr
}

func (s *stubStore) Save(_ context.Context, link string, entry storage.Entry) error {
	s.savedKey = link
	s.savedEntry = entry
	s.savedKeys = append(s.savedKeys, link)
	s.entry = entry
	s.found = true
	return s.saveErr
}

func (s *stubStore) SaveAlias(_ context.Context, alias, target string) error {
	s.savedAliases = append(s.savedAliases, aliasRecord{alias: alias, target: target})
	return nil
}

func (s *stubStore) Delete(_ context.Context, link string) error {
	s.deletedKeys = append(s.deletedKeys, link)
	s.found = false
	return s.deleteErr
}

func (s *stubStore) Close() error { return nil }

const testVideoLink = "https://www.tiktok.com/@account._.deleted_5/video/7678326515695717639?is_from_webapp=1"
const testCacheKey = "tiktok:video:7678326515695717639"

func TestStartHandlerPublic(t *testing.T) {
	c := newContext(123456, "/start")
	if err := startHandler()(c); err != nil {
		t.Fatal(err)
	}
	if len(c.api.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(c.api.sent))
	}
	if _, ok := c.api.sent[0].(string); !ok {
		t.Fatalf("response type = %T, want string", c.api.sent[0])
	}
}

func TestTextHandlerUnknownService(t *testing.T) {
	c := newContext(999, "привет")
	if err := syncTextHandler(router.NewRouter(), &stubStore{})(c); err != nil {
		t.Fatal(err)
	}
	if len(c.api.sent) != 1 {
		t.Fatalf("sent %d messages, want 1 error message", len(c.api.sent))
	}
	if msg, ok := c.api.sent[0].(string); !ok || msg == "" {
		t.Fatalf("unexpected response: %#v", c.api.sent[0])
	}
}

func TestWithRecover(t *testing.T) {
	handler := withRecover(func(tele.Context) error { panic("boom") })
	c := newContext(1, "")
	if err := handler(c); err == nil {
		t.Fatal("error = nil after panic")
	}
	if len(c.api.sent) != 1 {
		t.Fatalf("sent %d messages after panic, want 1", len(c.api.sent))
	}
}

func TestTextHandlerSuccessCachesFileIDs(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4", soundPath: "/tmp/sound.mp3"}
	svc := &stubService{video: video}
	store := &stubStore{}
	c := newContext(42, testVideoLink)
	c.api.videoFileID = "new-video-id"
	c.api.audioFileID = "new-audio-id"

	if err := withRecover(syncTextHandler(router.NewRouter(svc), store))(c); err != nil {
		t.Fatal(err)
	}
	if svc.newVideoCalls != 1 {
		t.Fatalf("NewVideo calls = %d, want 1", svc.newVideoCalls)
	}
	if !video.cleanupCalled {
		t.Fatal("Cleanup was not called")
	}
	if c.notify != 1 {
		t.Fatalf("Notify calls = %d, want 1", c.notify)
	}
	if len(c.api.sent) != 2 {
		t.Fatalf("sent %d items, want video and audio", len(c.api.sent))
	}
	if _, ok := c.api.sent[0].(*tele.Video); !ok {
		t.Fatalf("first send type = %T, want *tele.Video", c.api.sent[0])
	}
	if _, ok := c.api.sent[1].(*tele.Audio); !ok {
		t.Fatalf("second send type = %T, want *tele.Audio", c.api.sent[1])
	}
	if store.savedKey != testCacheKey {
		t.Fatalf("saved key = %q, want %q", store.savedKey, testCacheKey)
	}
	if store.savedEntry != (storage.Entry{VideoFileID: "new-video-id", AudioFileID: "new-audio-id"}) {
		t.Fatalf("saved entry = %+v", store.savedEntry)
	}
}

func TestTextHandlerCachesWithoutAudio(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4"}
	svc := &stubService{video: video}
	store := &stubStore{}
	c := newContext(42, testVideoLink)
	c.api.videoFileID = "only-video-id"

	if err := syncTextHandler(router.NewRouter(svc), store)(c); err != nil {
		t.Fatal(err)
	}
	if len(c.api.sent) != 1 {
		t.Fatalf("sent %d items, want only video", len(c.api.sent))
	}
	if store.savedEntry != (storage.Entry{VideoFileID: "only-video-id"}) {
		t.Fatalf("saved entry = %+v", store.savedEntry)
	}
}

func TestTextHandlerCacheHitSkipsDownload(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4"}
	svc := &stubService{video: video}
	store := &stubStore{
		found: true,
		entry: storage.Entry{VideoFileID: "cached-video", AudioFileID: "cached-audio"},
	}
	c := newContext(77, testVideoLink)

	if err := syncTextHandler(router.NewRouter(svc), store)(c); err != nil {
		t.Fatal(err)
	}
	if svc.newVideoCalls != 0 {
		t.Fatalf("NewVideo calls = %d, want 0 on cache hit", svc.newVideoCalls)
	}
	if video.cleanupCalled {
		t.Fatal("Cleanup should not be called on cache hit")
	}
	if len(c.api.sent) != 2 {
		t.Fatalf("sent %d items, want cached video and audio", len(c.api.sent))
	}
	sentVideo, ok := c.api.sent[0].(*tele.Video)
	if !ok || sentVideo.FileID != "cached-video" {
		t.Fatalf("first send = %#v, want cached video", c.api.sent[0])
	}
	sentAudio, ok := c.api.sent[1].(*tele.Audio)
	if !ok || sentAudio.FileID != "cached-audio" {
		t.Fatalf("second send = %#v, want cached audio", c.api.sent[1])
	}
	if store.savedKey != "" {
		t.Fatalf("cache was unexpectedly saved on hit: %+v", store.savedEntry)
	}
	if len(store.getKeys) != 1 || store.getKeys[0] != testCacheKey {
		t.Fatalf("cache lookup keys = %v", store.getKeys)
	}
}

func TestTextHandlerStaleVideoFallsBackToDownload(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4", soundPath: "/tmp/sound.mp3"}
	svc := &stubService{video: video}
	store := &stubStore{
		found: true,
		entry: storage.Entry{VideoFileID: "stale-video", AudioFileID: "stale-audio"},
	}
	c := newContext(5, testVideoLink)
	c.api.failVideoFileIDs = map[string]bool{"stale-video": true}
	c.api.videoFileID = "fresh-video"
	c.api.audioFileID = "fresh-audio"

	if err := syncTextHandler(router.NewRouter(svc), store)(c); err != nil {
		t.Fatal(err)
	}
	if svc.newVideoCalls != 1 {
		t.Fatalf("NewVideo calls = %d, want fallback download", svc.newVideoCalls)
	}
	if len(store.deletedKeys) != 1 || store.deletedKeys[0] != testCacheKey {
		t.Fatalf("deleted keys = %v", store.deletedKeys)
	}
	if store.savedEntry != (storage.Entry{VideoFileID: "fresh-video", AudioFileID: "fresh-audio"}) {
		t.Fatalf("saved entry after fallback = %+v", store.savedEntry)
	}
	if len(c.api.sent) != 3 {
		t.Fatalf("sent %d items, want stale attempt + fresh video + fresh audio", len(c.api.sent))
	}
}

func TestTextHandlerStaleAudioDoesNotResendVideo(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4"}
	svc := &stubService{video: video}
	store := &stubStore{
		found: true,
		entry: storage.Entry{VideoFileID: "cached-video", AudioFileID: "stale-audio"},
	}
	c := newContext(5, testVideoLink)
	c.api.failAudioFileIDs = map[string]bool{"stale-audio": true}

	if err := syncTextHandler(router.NewRouter(svc), store)(c); err != nil {
		t.Fatal(err)
	}
	if svc.newVideoCalls != 0 {
		t.Fatalf("NewVideo calls = %d, want 0 (video was already sent)", svc.newVideoCalls)
	}
	if len(store.deletedKeys) != 1 {
		t.Fatalf("deleted keys = %v, want stale entry removed", store.deletedKeys)
	}
	if len(c.api.sent) != 3 {
		t.Fatalf("sent %d items, want cached video, failed audio attempt and notice", len(c.api.sent))
	}
	if _, ok := c.api.sent[0].(*tele.Video); !ok {
		t.Fatalf("first send type = %T, want *tele.Video", c.api.sent[0])
	}
	if _, ok := c.api.sent[2].(string); !ok {
		t.Fatalf("notice type = %T, want string", c.api.sent[2])
	}
}

func TestTextHandlerCleansUpAfterDownloadError(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4", downloadErr: errors.New("download failed")}
	svc := &stubService{video: video}
	store := &stubStore{}
	c := newContext(1, testVideoLink)

	if err := syncTextHandler(router.NewRouter(svc), store)(c); err != nil {
		t.Fatal(err)
	}
	if !video.cleanupCalled {
		t.Fatal("Cleanup was not called after download error")
	}
	if len(c.api.sent) != 1 {
		t.Fatalf("sent %d items, want 1 error message", len(c.api.sent))
	}
	if store.savedKey != "" {
		t.Fatalf("failed download must not be cached: %+v", store.savedEntry)
	}
}

func TestTextHandlerRecoversPanicAndCleansUp(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4", panicHTML: true}
	svc := &stubService{video: video}
	c := newContext(1, testVideoLink)
	handler := withRecover(syncTextHandler(router.NewRouter(svc), &stubStore{}))

	if err := handler(c); err == nil {
		t.Fatal("error = nil after panic")
	}
	if !video.cleanupCalled {
		t.Fatal("Cleanup was not called after panic")
	}
	if len(c.api.sent) != 1 {
		t.Fatalf("sent %d items, want 1 panic notice", len(c.api.sent))
	}
}

func TestTextHandlerSavesOnlyAfterSuccessfulVideo(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4"}
	svc := &stubService{video: video}
	store := &stubStore{}
	c := newContext(1, testVideoLink)
	c.api.internalSendError = errors.New("telegram unavailable")

	if err := syncTextHandler(router.NewRouter(svc), store)(c); err != nil {
		t.Fatal(err)
	}
	if store.savedKey != "" {
		t.Fatalf("unsent video must not be cached: %+v", store.savedEntry)
	}
	if !video.cleanupCalled {
		t.Fatal("Cleanup was not called after send error")
	}
}

func TestTextHandlerAudioFailureDoesNotCache(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4", soundPath: "/tmp/sound.mp3"}
	svc := &stubService{video: video}
	store := &stubStore{}
	c := newContext(1, testVideoLink)
	c.api.failAudioUpload = true

	if err := syncTextHandler(router.NewRouter(svc), store)(c); err != nil {
		t.Fatal(err)
	}
	if !video.cleanupCalled {
		t.Fatal("Cleanup was not called after audio error")
	}
	if store.savedKey != "" {
		t.Fatalf("entry must not be cached when audio failed: %+v", store.savedEntry)
	}
	if len(c.api.sent) != 3 {
		t.Fatalf("sent %d items, want video, failed audio attempt and notice", len(c.api.sent))
	}
	if _, ok := c.api.sent[2].(string); !ok {
		t.Fatalf("notice type = %T, want string", c.api.sent[2])
	}
}

func TestTextHandlerCachesShortLinkUnderCanonicalAlias(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4", videoID: "7678326515695717639"}
	svc := &stubService{video: video}
	store := &stubStore{}
	c := newContext(1, "https://vt.tiktok.com/ZSmptJVqf/")
	c.api.videoFileID = "short-video-id"

	if err := syncTextHandler(router.NewRouter(svc), store)(c); err != nil {
		t.Fatal(err)
	}
	if len(store.savedKeys) != 1 || store.savedKeys[0] != "tiktok:video:7678326515695717639" {
		t.Fatalf("saved cache keys = %v, want only the canonical key", store.savedKeys)
	}
	if len(store.savedAliases) != 1 {
		t.Fatalf("saved aliases = %v, want one alias", store.savedAliases)
	}
	if store.savedAliases[0] != (aliasRecord{alias: "https://vt.tiktok.com/ZSmptJVqf", target: "tiktok:video:7678326515695717639"}) {
		t.Fatalf("saved alias = %+v", store.savedAliases[0])
	}
}

func TestNormalizeInputDuplicateLinks(t *testing.T) {
	svc := tt.NewTiktokClient()
	rt := router.NewRouter(svc)
	wantKey := storage.CacheKey(testVideoLink)

	for _, text := range []string{
		testVideoLink + " " + testVideoLink,
		testVideoLink + "\n" + testVideoLink,
		testVideoLink + testVideoLink,
	} {
		gotSvc, normalized, err := normalizeInput(rt, text)
		if err != nil {
			t.Fatalf("normalizeInput(%q) error = %v", text, err)
		}
		if gotSvc.GetName() != "tiktok" {
			t.Fatalf("normalizeInput(%q) service = %q", text, gotSvc.GetName())
		}
		if storage.CacheKey(normalized) != wantKey {
			t.Fatalf("normalizeInput(%q) = %q, key %q, want key %q", text, normalized, storage.CacheKey(normalized), wantKey)
		}
	}

	const shortLink = "https://vt.tiktok.com/ZStFqam62"
	_, normalized, err := normalizeInput(rt, shortLink+shortLink)
	if err != nil {
		t.Fatalf("duplicate short link error = %v", err)
	}
	if storage.CacheKey(normalized) != storage.CacheKey(shortLink) {
		t.Fatalf("duplicate short link normalized to %q", normalized)
	}

	other := "https://www.tiktok.com/@account._.deleted_5/video/7000000000000000000"
	if _, _, err := normalizeInput(rt, testVideoLink+" "+other); !errors.Is(err, errMultipleLinks) {
		t.Fatalf("different links error = %v, want errMultipleLinks", err)
	}
	if _, _, err := normalizeInput(rt, "привет"); err == nil {
		t.Fatal("normalizeInput() for non-link error = nil")
	}
}

func TestTextHandlerDuplicateLinkUsesCache(t *testing.T) {
	cache, err := storage.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()

	video := &stubVideo{videoPath: "/tmp/video.mp4", videoID: "7678326515695717639"}
	svc := &stubService{video: video}
	proc := newProcessor(router.NewRouter(svc), cache)

	const shortLink = "https://vt.tiktok.com/ZStFqam62"
	first := newContext(1, shortLink)
	first.api.videoFileID = "dup-video-id"
	if err := proc.handleText(first, shortLink); err != nil {
		t.Fatal(err)
	}
	if svc.newVideoCalls != 1 {
		t.Fatalf("NewVideo calls after first request = %d, want 1", svc.newVideoCalls)
	}

	duplicated := shortLink + "?source=one" + shortLink + "?source=two"
	second := newContext(2, duplicated)
	if err := proc.handleText(second, duplicated); err != nil {
		t.Fatal(err)
	}
	if svc.newVideoCalls != 1 {
		t.Fatalf("duplicated link triggered a new download, NewVideo calls = %d", svc.newVideoCalls)
	}
	if len(second.api.sent) != 1 {
		t.Fatalf("second request sent %d items, want one cached video", len(second.api.sent))
	}
	sent, ok := second.api.sent[0].(*tele.Video)
	if !ok || sent.FileID != "dup-video-id" {
		t.Fatalf("second send = %#v, want cached video", second.api.sent[0])
	}
}

func TestProcessorSingleflightCoalescesConcurrentRequests(t *testing.T) {
	cache, err := storage.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()

	started := make(chan struct{})
	release := make(chan struct{})
	video := &stubVideo{
		videoPath:       "/tmp/video.mp4",
		downloadStarted: started,
		downloadRelease: release,
	}
	svc := &stubService{video: video}
	proc := newProcessor(router.NewRouter(svc), cache)

	c1 := newContext(1, testVideoLink)
	c1.api.videoFileID = "shared-video-id"
	c2 := newContext(2, testVideoLink)

	var wg sync.WaitGroup
	var err1, err2 error
	wg.Add(1)
	go func() {
		defer wg.Done()
		err1 = proc.handleText(c1, testVideoLink)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not start downloading")
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		err2 = proc.handleText(c2, testVideoLink)
	}()
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()

	if err1 != nil || err2 != nil {
		t.Fatalf("errors = %v, %v", err1, err2)
	}
	if svc.newVideoCalls != 1 {
		t.Fatalf("NewVideo calls = %d, want 1 shared download", svc.newVideoCalls)
	}
	if !video.cleanupCalled {
		t.Fatal("leader did not clean up temporary files")
	}

	if len(c1.api.sent) != 1 {
		t.Fatalf("leader sent %d items, want 1 uploaded video", len(c1.api.sent))
	}
	leaderVideo, ok := c1.api.sent[0].(*tele.Video)
	if !ok || leaderVideo.FileID != "" {
		t.Fatalf("leader send = %#v, want uploaded video from disk", c1.api.sent[0])
	}

	if len(c2.api.sent) != 1 {
		t.Fatalf("waiter sent %d items, want 1 cached video", len(c2.api.sent))
	}
	waiterVideo, ok := c2.api.sent[0].(*tele.Video)
	if !ok || waiterVideo.FileID != "shared-video-id" {
		t.Fatalf("waiter send = %#v, want cached video with shared file_id", c2.api.sent[0])
	}
}

func TestProcessorMetricsForMissAndHit(t *testing.T) {
	video := &stubVideo{videoPath: "/tmp/video.mp4"}
	svc := &stubService{video: video}
	store := &stubStore{}
	proc := newProcessor(router.NewRouter(svc), store)
	proc.metrics = metrics.New()

	first := newContext(1, testVideoLink)
	first.api.videoFileID = "metric-video-id"
	if err := proc.handleText(first, testVideoLink); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	proc.metrics.WritePrometheus(&output)
	for _, want := range []string{
		"bot_cache_misses_total 1",
		"bot_cache_hits_total 0",
		"bot_fresh_downloads_total 1",
		"bot_requests_processed_total 1",
	} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("metrics after miss do not contain %q:\n%s", want, output.String())
		}
	}

	second := newContext(2, testVideoLink)
	if err := proc.handleText(second, testVideoLink); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	proc.metrics.WritePrometheus(&output)
	for _, want := range []string{
		"bot_cache_misses_total 1",
		"bot_cache_hits_total 1",
		"bot_fresh_downloads_total 1",
		"bot_requests_processed_total 2",
	} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("metrics after hit do not contain %q:\n%s", want, output.String())
		}
	}
	if len(second.api.sent) != 1 {
		t.Fatalf("second request sent %d items, want cached video", len(second.api.sent))
	}
	if sent, ok := second.api.sent[0].(*tele.Video); !ok || sent.FileID != "metric-video-id" {
		t.Fatalf("second send = %#v, want cached file_id", second.api.sent[0])
	}
}

func TestTransientTelegramFailurePreservesCache(t *testing.T) {
	for _, failure := range []error{errors.New("timeout"), &tele.Error{Code: 403, Description: "blocked"}, &tele.Error{Code: 429, Description: "retry later"}} {
		svc := &stubService{}
		cache := &stubStore{found: true, entry: storage.Entry{VideoFileID: "good"}}
		c := newContext(1, testVideoLink)
		c.api.internalSendError = failure
		err := syncTextHandler(router.NewRouter(svc), cache)(c)
		if !errors.Is(err, failure) || !cache.found || svc.newVideoCalls != 0 {
			t.Errorf("failure=%v err=%v cache=%v downloads=%d", failure, err, cache.found, svc.newVideoCalls)
		}
	}
}
