package admin

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"download_bot/pkg/storage"

	tele "gopkg.in/telebot.v4"
)

type copyCall struct {
	recipient string
	text      string
	hasMarkup bool
}

type fakeAPI struct {
	tele.API
	mu         sync.Mutex
	copies     []copyCall
	sent       []copyCall
	failByUser map[int64]error
}

func (a *fakeAPI) Copy(to tele.Recipient, msg tele.Editable, opts ...interface{}) (*tele.Message, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	call := copyCall{recipient: to.Recipient()}
	if message, ok := msg.(*tele.Message); ok {
		call.text = message.Text
	}
	if len(opts) > 0 {
		_, call.hasMarkup = opts[0].(*tele.ReplyMarkup)
	}
	a.copies = append(a.copies, call)

	id, _ := strconv.ParseInt(to.Recipient(), 10, 64)
	if err := a.failByUser[id]; err != nil {
		return nil, err
	}
	return &tele.Message{}, nil
}

func (a *fakeAPI) Send(to tele.Recipient, what interface{}, opts ...interface{}) (*tele.Message, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	call := copyCall{recipient: to.Recipient()}
	if text, ok := what.(string); ok {
		call.text = text
	}
	a.sent = append(a.sent, call)
	return &tele.Message{}, nil
}

func newAdminService(t *testing.T) (*Service, *storage.Store, *fakeAPI) {
	t.Helper()
	store, err := storage.Open(t.TempDir() + "/cache.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	api := &fakeAPI{}
	svc := New(api, store, Config{
		AdminIDs:          map[int64]struct{}{100: {}},
		BroadcastInterval: time.Millisecond,
	})
	t.Cleanup(svc.Close)
	return svc, store, api
}

func TestParseAdminIDs(t *testing.T) {
	ids, first, err := ParseAdminIDs("100, 200\n300; 400")
	if first != 100 {
		t.Fatal("wrong first admin")
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{100, 200, 300, 400} {
		if !svcContains(ids, id) {
			t.Fatalf("ParseAdminIDs() missed %d", id)
		}
	}
	for _, raw := range []string{"abc", "1, nope", "0", "-100"} {
		if _, _, err := ParseAdminIDs(raw); err == nil {
			t.Fatalf("ParseAdminIDs(%q) error = nil", raw)
		}
	}
}

func svcContains(ids map[int64]struct{}, id int64) bool {
	_, ok := ids[id]
	return ok
}

func TestRunBroadcastReportAndBlockedUsers(t *testing.T) {
	svc, store, api := newAdminService(t)
	ctx := context.Background()
	for id := int64(1); id <= 4; id++ {
		if err := store.TouchUser(ctx, id, "user"+strconv.FormatInt(id, 10), false); err != nil {
			t.Fatal(err)
		}
	}
	api.failByUser = map[int64]error{
		2: &tele.Error{Code: 403, Description: "Forbidden: bot was blocked by the user"},
		3: errors.New("temporary network error"),
	}
	broadcastID, err := store.CreateBroadcast(ctx, 100, "hello broadcast", 100, 42)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateBroadcastStatus(ctx, broadcastID, "running"); err != nil {
		t.Fatal(err)
	}
	broadcast, err := store.GetBroadcast(ctx, broadcastID)
	if err != nil {
		t.Fatal(err)
	}

	svc.runBroadcast(ctx, broadcast)

	api.mu.Lock()
	copies := append([]copyCall(nil), api.copies...)
	sent := append([]copyCall(nil), api.sent...)
	api.mu.Unlock()

	if len(copies) != 4 {
		t.Fatalf("Copy calls = %d, want 4", len(copies))
	}
	if len(sent) != 1 || sent[0].recipient != "100" {
		t.Fatalf("reports sent = %+v, want one report to admin 100", sent)
	}
	if !strings.Contains(sent[0].text, "Доставлено: 2") ||
		!strings.Contains(sent[0].text, "Заблокировали бота: 1") ||
		!strings.Contains(sent[0].text, "Прочие ошибки: 1") {
		t.Fatalf("unexpected report text: %q", sent[0].text)
	}
	updated, err := store.GetBroadcast(ctx, broadcastID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != "done" || updated.SentCount != 2 || updated.FailedCount != 2 {
		t.Fatalf("updated broadcast = %+v", updated)
	}
	active, err := store.ListActiveUsersAfter(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 3 {
		t.Fatalf("active users after broadcast = %+v, want users 1,3,4", active)
	}
	for _, user := range active {
		if user.ID == 2 {
			t.Fatal("blocked user 2 is still listed as active")
		}
	}
}

type fakeContext struct {
	tele.Context
	callback *tele.Callback
	sender   *tele.User
	message  *tele.Message
	chat     *tele.Chat
	sends    []interface{}
}

func (c *fakeContext) Callback() *tele.Callback  { return c.callback }
func (c *fakeContext) Sender() *tele.User        { return c.sender }
func (c *fakeContext) Message() *tele.Message    { return c.message }
func (c *fakeContext) Chat() *tele.Chat          { return c.chat }
func (c *fakeContext) Recipient() tele.Recipient { return c.chat }
func (c *fakeContext) Send(what interface{}, _ ...interface{}) error {
	c.sends = append(c.sends, what)
	return nil
}

func TestMiddlewareTracksAndCapturesBroadcastContent(t *testing.T) {
	svc, store, api := newAdminService(t)
	ctx := context.Background()
	svc.setState(100, stateAwaitingBroadcast)

	handler := svc.Middleware()(func(c tele.Context) error {
		t.Fatal("broadcast content should be consumed before the normal handler")
		return nil
	})
	message := &tele.Message{ID: 7, Text: "hello everyone", Chat: &tele.Chat{ID: 100, Type: tele.ChatPrivate}}
	c := &fakeContext{
		sender:  &tele.User{ID: 100, Username: "admin"},
		message: message,
		chat:    &tele.Chat{ID: 100, Type: tele.ChatPrivate},
	}
	if err := handler(c); err != nil {
		t.Fatal(err)
	}
	if svc.getState(100) != "" {
		t.Fatalf("FSM state was not cleared: %q", svc.getState(100))
	}
	if len(api.copies) != 1 || api.copies[0].recipient != "100" || !api.copies[0].hasMarkup {
		t.Fatalf("preview copy = %+v, want admin preview with buttons", api.copies)
	}
	users, err := store.ListActiveUsersAfter(ctx, 0, 10)
	if err != nil || len(users) != 1 || users[0].ID != 100 || users[0].Role != "admin" {
		t.Fatalf("tracked users = %+v, err=%v", users, err)
	}

}

func TestFormattingHelpers(t *testing.T) {
	stats := storage.UserStats{Total: 4, Active24h: 2, Active7d: 3, Active: 3, NewToday: 1, NewYesterday: 2}
	text := formatUserStats(stats)
	for _, want := range []string{"Всего пользователей: 4", "Активных за 24 часа: 2", "75.0% (3 из 4)", "Новых вчера: 2"} {
		if !strings.Contains(text, want) {
			t.Errorf("formatUserStats() does not contain %q:\n%s", want, text)
		}
	}

	logs := []storage.BotLog{{ID: 5, Level: "ERROR", Event: "bad <event>", Details: `{"x":"<tag>"}`, CreatedAt: time.Now().Unix()}}
	rendered := renderErrors(logs)
	if !strings.Contains(rendered, "&lt;event&gt;") || !strings.Contains(rendered, "&lt;tag&gt;") {
		t.Fatalf("renderErrors() did not escape HTML: %s", rendered)
	}
	if !strings.Contains(renderErrors(nil), "Ошибок пока нет") {
		t.Fatal("renderErrors(nil) should report no errors")
	}

	csvData, err := formatErrorsCSV(logs)
	if err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(bytes.NewReader(csvData)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0][0] != "id" || records[1][2] != "ERROR" || records[1][3] != "bad <event>" {
		t.Fatalf("CSV = %#v", records)
	}

	if id, ok := parseBroadcastID("adm:bc:start:15", "adm:bc:start:"); !ok || id != 15 {
		t.Fatalf("parseBroadcastID() = %d, %v", id, ok)
	}
	if _, ok := parseBroadcastID("adm:bc:start:bad", "adm:bc:start:"); ok {
		t.Fatal("parseBroadcastID() accepted invalid id")
	}
}

func TestIsUserBlockedError(t *testing.T) {
	if !isUserBlockedError(&tele.Error{Code: 403, Description: "Forbidden: bot was blocked by the user"}) {
		t.Fatal("403 blocked-by-user error not recognized")
	}
	if isUserBlockedError(errors.New("network error")) {
		t.Fatal("generic error recognized as blocked")
	}
	if isUserBlockedError(&tele.Error{Code: 400, Description: "bad request"}) {
		t.Fatal("400 error recognized as blocked")
	}
}

func TestAdminCannotExposeMenuOrDraftInGroup(t *testing.T) {
	svc, store, api := newAdminService(t)
	c := &fakeContext{sender: &tele.User{ID: 100}, chat: &tele.Chat{Type: tele.ChatGroup, ID: -1}, message: &tele.Message{Text: "group post"}}
	svc.setState(100, stateAwaitingBroadcast)
	if err := svc.Middleware()(svc.handleAdminCommand)(c); err != nil {
		t.Fatal(err)
	}
	if len(c.sends) != 1 || !strings.Contains(c.sends[0].(string), "запрещён") {
		t.Fatal("group admin menu exposed")
	}
	if len(api.copies) != 0 || svc.getState(100) != stateAwaitingBroadcast {
		t.Fatal("consumed group text")
	}
	users, err := store.ListActiveUsersAfter(context.Background(), 0, 10)
	if err != nil || len(users) != 0 {
		t.Fatal("group member added to broadcast audience")
	}
}

func TestBroadcastCallbackIsNotContent(t *testing.T) {
	svc, _, api := newAdminService(t)
	svc.setState(100, stateAwaitingBroadcast)
	c := &fakeContext{sender: &tele.User{ID: 100}, chat: &tele.Chat{Type: tele.ChatPrivate, ID: 100},
		message: &tele.Message{Text: "menu"}, callback: &tele.Callback{Data: "adm:bc:newcancel"}}
	called := false
	if err := svc.Middleware()(func(tele.Context) error { called = true; return nil })(c); err != nil {
		t.Fatal(err)
	}
	if !called || len(api.copies) != 0 {
		t.Fatal("callback intercepted as a broadcast")
	}
}

func TestTelebotMediaReachesBroadcastMiddleware(t *testing.T) {
	svc, _, api := newAdminService(t)
	bot, err := tele.NewBot(tele.Settings{Offline: true, Synchronous: true})
	if err != nil {
		t.Fatal(err)
	}
	bot.Use(svc.Middleware())
	svc.Register(bot)
	svc.setState(100, stateAwaitingBroadcast)
	bot.ProcessUpdate(tele.Update{Message: &tele.Message{ID: 7, Sender: &tele.User{ID: 100},
		Chat: &tele.Chat{ID: 100, Type: tele.ChatPrivate}, Photo: &tele.Photo{}, Caption: "photo post"}})
	if len(api.copies) != 1 || !api.copies[0].hasMarkup {
		t.Fatal("missing preview")
	}
}
