package handlers

import (
	"errors"
	"testing"

	"download_bot/pkg/interfaces"
	"download_bot/pkg/router"

	tele "gopkg.in/telebot.v4"
)

type fakeContext struct {
	tele.Context
	chat   *tele.Chat
	msg    *tele.Message
	sent   []interface{}
	notify int
}

func (c *fakeContext) Chat() *tele.Chat             { return c.chat }
func (c *fakeContext) Message() *tele.Message       { return c.msg }
func (c *fakeContext) Notify(tele.ChatAction) error { c.notify++; return nil }
func (c *fakeContext) Send(what interface{}, _ ...interface{}) error {
	c.sent = append(c.sent, what)
	return nil
}

func newContext(chatID int64, text string) *fakeContext {
	return &fakeContext{
		chat: &tele.Chat{ID: chatID, Username: "tester"},
		msg:  &tele.Message{Text: text},
	}
}

type stubVideo struct {
	panicHTML     bool
	downloadErr   error
	videoPath     string
	thumbPath     string
	soundPath     string
	cleanupCalled bool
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
func (v *stubVideo) DownloadAll() error        { return v.downloadErr }
func (v *stubVideo) Cleanup() error            { v.cleanupCalled = true; return nil }

type stubService struct {
	video *stubVideo
}

func (s *stubService) GetName() string                        { return "stub" }
func (s *stubService) NewVideo(string) interfaces.VideoObject { return s.video }
func (s *stubService) Match(string) bool                      { return true }

func TestParseAllowedChats(t *testing.T) {
	allowed, err := ParseAllowedChats("8570385587, 964220729\n-100123;42")
	if err != nil {
		t.Fatalf("ParseAllowedChats() error = %v", err)
	}
	for _, id := range []int64{8570385587, 964220729, -100123, 42} {
		if !allowed.Contains(id) {
			t.Errorf("allowed does not contain %d", id)
		}
	}
	if allowed.Contains(0) {
		t.Error("allowed unexpectedly contains 0")
	}

	for _, value := range []string{"abc", "1, nope", "0", "1.5"} {
		if _, err := ParseAllowedChats(value); err == nil {
			t.Errorf("ParseAllowedChats(%q) error = nil, want error", value)
		}
	}

	empty, err := ParseAllowedChats(" \n\t ")
	if err != nil || len(empty) != 0 {
		t.Fatalf("ParseAllowedChats(empty) = %v, %v", empty, err)
	}
}

func TestStartHandlerAllowlist(t *testing.T) {
	allowed := ChatAllowlist{1: {}}
	blocked := newContext(2, "/start")
	if err := startHandler(allowed)(blocked); err != nil {
		t.Fatal(err)
	}
	if len(blocked.sent) != 0 {
		t.Fatalf("blocked chat received %d messages", len(blocked.sent))
	}

	ok := newContext(1, "/start")
	if err := startHandler(allowed)(ok); err != nil {
		t.Fatal(err)
	}
	if len(ok.sent) != 1 {
		t.Fatalf("allowed chat received %d messages, want 1", len(ok.sent))
	}
}

func TestTextHandlerUnknownChatIgnored(t *testing.T) {
	rt := router.NewRouter()
	c := newContext(2, "tiktok.com")
	c.chat.Username = ""
	handler := withRecover(ChatAllowlist{1: {}}, textHandler(rt, ChatAllowlist{1: {}}))
	if err := handler(c); err != nil {
		t.Fatal(err)
	}
	if len(c.sent) != 0 {
		t.Fatalf("blocked chat received %d messages", len(c.sent))
	}
}

func TestTextHandlerUnknownService(t *testing.T) {
	allowed := ChatAllowlist{1: {}}
	c := newContext(1, "привет")
	if err := textHandler(router.NewRouter(), allowed)(c); err != nil {
		t.Fatal(err)
	}
	if len(c.sent) != 1 {
		t.Fatalf("sent = %d, want 1 error message", len(c.sent))
	}
	if msg, ok := c.sent[0].(string); !ok || msg == "" {
		t.Fatalf("unexpected response: %#v", c.sent[0])
	}
}

func TestWithRecoverAllowsOnlyAllowedChats(t *testing.T) {
	allowed := ChatAllowlist{1: {}}
	handler := withRecover(allowed, func(tele.Context) error { panic("boom") })

	c := newContext(1, "")
	if err := handler(c); err == nil {
		t.Fatal("error = nil after panic")
	}
	if len(c.sent) != 1 {
		t.Fatalf("allowed chat received %d messages after panic, want 1", len(c.sent))
	}

	blocked := newContext(2, "")
	if err := handler(blocked); err == nil {
		t.Fatal("error = nil after panic")
	}
	if len(blocked.sent) != 0 {
		t.Fatalf("blocked chat received %d messages after panic", len(blocked.sent))
	}
}

func TestTextHandlerSuccessAndCleanup(t *testing.T) {
	allowed := ChatAllowlist{1: {}}
	video := &stubVideo{videoPath: "/tmp/video.mp4", thumbPath: ""}
	rt := router.NewRouter(&stubService{video: video})
	c := newContext(1, "https://www.tiktok.com/@user/video/1")

	if err := textHandler(rt, allowed)(c); err != nil {
		t.Fatal(err)
	}
	if !video.cleanupCalled {
		t.Fatal("Cleanup was not called")
	}
	if c.notify != 1 {
		t.Fatalf("Notify calls = %d, want 1", c.notify)
	}
	if len(c.sent) != 1 {
		t.Fatalf("sent = %d, want 1 video message", len(c.sent))
	}
	if _, ok := c.sent[0].(*tele.Video); !ok {
		t.Fatalf("sent item has type %T, want *tele.Video", c.sent[0])
	}
}

func TestTextHandlerSendsOptionalAudio(t *testing.T) {
	allowed := ChatAllowlist{1: {}}
	video := &stubVideo{videoPath: "/tmp/video.mp4", soundPath: "/tmp/sound.mp3"}
	rt := router.NewRouter(&stubService{video: video})
	c := newContext(1, "https://www.tiktok.com/@user/video/1")

	if err := textHandler(rt, allowed)(c); err != nil {
		t.Fatal(err)
	}
	if len(c.sent) != 2 {
		t.Fatalf("sent = %d, want video and audio", len(c.sent))
	}
	if _, ok := c.sent[0].(*tele.Video); !ok {
		t.Fatalf("first send has type %T, want *tele.Video", c.sent[0])
	}
	if _, ok := c.sent[1].(*tele.Audio); !ok {
		t.Fatalf("second send has type %T, want *tele.Audio", c.sent[1])
	}
}

func TestTextHandlerCleansUpAfterDownloadError(t *testing.T) {
	allowed := ChatAllowlist{1: {}}
	video := &stubVideo{videoPath: "/tmp/video.mp4", downloadErr: errors.New("download failed")}
	rt := router.NewRouter(&stubService{video: video})
	c := newContext(1, "https://www.tiktok.com/@user/video/1")

	if err := textHandler(rt, allowed)(c); err != nil {
		t.Fatal(err)
	}
	if !video.cleanupCalled {
		t.Fatal("Cleanup was not called after download error")
	}
	if len(c.sent) != 1 {
		t.Fatalf("sent = %d, want 1 error message", len(c.sent))
	}
}

func TestTextHandlerRecoversPanicAndCleansUp(t *testing.T) {
	allowed := ChatAllowlist{1: {}}
	video := &stubVideo{videoPath: "/tmp/video.mp4", panicHTML: true}
	rt := router.NewRouter(&stubService{video: video})
	c := newContext(1, "https://www.tiktok.com/@user/video/1")
	handler := withRecover(allowed, textHandler(rt, allowed))

	if err := handler(c); err == nil {
		t.Fatal("error = nil after panic")
	}
	if !video.cleanupCalled {
		t.Fatal("Cleanup was not called after panic")
	}
	if len(c.sent) != 1 {
		t.Fatalf("sent = %d, want 1 panic notice", len(c.sent))
	}
}
