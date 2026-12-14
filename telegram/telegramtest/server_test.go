package telegramtest_test

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
	"github.com/aurimasniekis/go-x/telegram/telegramtest"
)

func TestFailNext(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	srv.FailNext("sendMessage", 429, "Too Many Requests: retry after 7", 7)
	srv.FailNext("sendMessage", 500, "boom", 0)
	_, err := send(t, c, 1, "a")
	if d, ok := telegram.RetryAfter(err); !ok || d != 7*time.Second {
		t.Fatalf("first failure = %v, want a 429 with retry_after 7", err)
	}
	_, err = send(t, c, 1, "a")
	var e *telegram.Error
	if !errors.As(err, &e) || e.Code != 500 || e.Description != "boom" {
		t.Fatalf("second failure = %v, want 500 boom", err)
	}
	if _, err := send(t, c, 1, "a"); err != nil {
		t.Fatalf("third send: %v", err)
	}
	if got := srv.Calls("sendMessage"); len(got) != 3 || got[0].Status != 429 || got[2].Status != 200 {
		t.Errorf("Calls = %+v, want three with statuses 429, 500, 200", got)
	}
}

func TestBlock(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	srv.Block(1)
	if _, err := send(t, c, 1, "a"); !errors.Is(err, telegram.ErrForbidden) {
		t.Fatalf("send to a blocked chat: %v, want ErrForbidden", err)
	}
	if _, err := send(t, c, 2, "a"); err != nil {
		t.Fatalf("send to another chat: %v", err)
	}
	srv.Unblock(1)
	if _, err := send(t, c, 1, "a"); err != nil {
		t.Fatalf("send after Unblock: %v", err)
	}
}

func TestWrongToken(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	c, err := telegram.New("1:wrong", telegram.WithBaseURL(srv.URL()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetMe(t.Context()); !errors.Is(err, telegram.ErrUnauthorized) {
		t.Fatalf("GetMe with a wrong token: %v, want ErrUnauthorized", err)
	}
	if got := srv.Calls("getMe"); len(got) != 1 || got[0].Status != http.StatusUnauthorized {
		t.Errorf("Calls = %+v, want the refused call recorded", got)
	}
}

func TestMessageLifecycle(t *testing.T) {
	t.Parallel()
	srv, c, clk := setup(t, telegramtest.WithLimits(telegramtest.Limits{Disabled: true}))
	ctx := t.Context()
	m, err := c.SendMessage(ctx, &telegram.SendMessageParams{ChatID: 1, Text: "hi", ReplyMarkup: kb(telegram.InlineKeyboardButton{Text: "b", CallbackData: "d"})})
	if err != nil {
		t.Fatal(err)
	}
	if m.Date != clk.Now().Unix() || m.From == nil || !m.From.IsBot {
		t.Errorf("message = %+v, want the fake clock's date and the bot as sender", m)
	}
	if k := srv.Keyboard(1, m.MessageID); k == nil || k.InlineKeyboard[0][0].CallbackData != "d" {
		t.Errorf("Keyboard = %+v", k)
	}
	edit := func(text string, markup *telegram.InlineKeyboardMarkup) error {
		_, err := c.EditMessageText(ctx, &telegram.EditMessageTextParams{ChatID: 1, MessageID: m.MessageID, Text: text, ReplyMarkup: markup})
		return err
	}
	same := kb(telegram.InlineKeyboardButton{Text: "b", CallbackData: "d"})
	if err := edit("hi", same); !errors.Is(err, telegram.ErrNotModified) {
		t.Errorf("an edit that changes nothing: %v, want ErrNotModified", err)
	}
	clk.Advance(time.Minute)
	if err := edit("changed", same); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if got := srv.Messages(1); len(got) != 1 || got[0].Text != "changed" || got[0].EditDate != clk.Now().Unix() {
		t.Errorf("Messages = %+v, want the edited message", got)
	}
	if err := edit("x", kb(telegram.InlineKeyboardButton{Text: "b", WebApp: &telegram.WebAppInfo{URL: "https://example.com"}}, telegram.InlineKeyboardButton{Text: "c"})); err == nil {
		t.Error("an edit with a bad button succeeded")
	}
	if _, err := c.EditMessageReplyMarkup(ctx, &telegram.EditMessageReplyMarkupParams{ChatID: 1, MessageID: m.MessageID, ReplyMarkup: same}); !errors.Is(err, telegram.ErrNotModified) {
		t.Errorf("EditMessageReplyMarkup with the same keyboard: %v, want ErrNotModified", err)
	}
	if _, err := c.EditMessageReplyMarkup(ctx, &telegram.EditMessageReplyMarkupParams{ChatID: 1, MessageID: m.MessageID, ReplyMarkup: &telegram.InlineKeyboardMarkup{}}); err != nil {
		t.Errorf("removing the keyboard: %v", err)
	}
	if k := srv.Keyboard(1, m.MessageID); k != nil {
		t.Errorf("Keyboard = %+v, want none after removal", k)
	}
	if srv.Keyboard(1, 999) != nil {
		t.Error("Keyboard of a missing message should be nil")
	}
	if _, err := c.EditMessageText(ctx, &telegram.EditMessageTextParams{ChatID: 1, MessageID: 999, Text: "x"}); err == nil {
		t.Error("editing a missing message succeeded")
	}

	// Deleting: a message older than 48 hours cannot be deleted.
	old, _ := send(t, c, 1, "old")
	clk.Advance(49 * time.Hour)
	fresh, _ := send(t, c, 1, "fresh")
	if err := c.DeleteMessage(ctx, 1, old.MessageID); err == nil {
		t.Error("deleting a message older than 48 hours succeeded")
	}
	if err := c.DeleteMessages(ctx, 1, []int64{old.MessageID, fresh.MessageID, 12345}); err != nil {
		t.Fatalf("DeleteMessages: %v", err)
	}
	for _, mm := range srv.Messages(1) {
		if mm.MessageID == fresh.MessageID {
			t.Errorf("message %d should be deleted", mm.MessageID)
		}
	}
	if err := c.DeleteMessage(ctx, 1, fresh.MessageID); err == nil {
		t.Error("deleting a deleted message succeeded")
	}
	if err := c.DeleteMessages(ctx, 1, nil); err == nil {
		t.Error("DeleteMessages with no ids succeeded")
	}
}

func TestReplyAndPin(t *testing.T) {
	t.Parallel()
	srv, c, clk := setup(t, telegramtest.WithLimits(telegramtest.Limits{Disabled: true}))
	ctx := t.Context()
	srv.Know(telegram.Message{MessageID: 500, Chat: telegram.Chat{ID: 1}, Text: "from the user"})
	m, err := c.SendMessage(ctx, &telegram.SendMessageParams{ChatID: 1, Text: "re", ReplyParameters: &telegram.ReplyParameters{MessageID: 500}})
	if err != nil || m.ReplyToMessage == nil || m.ReplyToMessage.Text != "from the user" {
		t.Fatalf("reply = %+v, %v", m, err)
	}
	if _, err := c.SendMessage(ctx, &telegram.SendMessageParams{ChatID: 1, Text: "re", ReplyParameters: &telegram.ReplyParameters{MessageID: 501}}); err == nil {
		t.Error("a reply to an unknown message succeeded")
	}

	a, _ := send(t, c, 1, "a")
	clk.Advance(time.Second)
	b, _ := send(t, c, 1, "b")
	for _, id := range []int64{b.MessageID, a.MessageID, 500} {
		if err := c.PinChatMessage(ctx, &telegram.PinChatMessageParams{ChatID: 1, MessageID: id}); err != nil {
			t.Fatalf("pin %d: %v", id, err)
		}
	}
	if err := c.PinChatMessage(ctx, &telegram.PinChatMessageParams{ChatID: 1, MessageID: 777}); err == nil {
		t.Error("pinning an unknown message succeeded")
	}
	if got := srv.Pinned(1); len(got) != 3 || got[0] != b.MessageID {
		t.Fatalf("Pinned = %v, want pin order", got)
	}
	// Without a message ID the latest sent message is unpinned, not the last pinned.
	if err := c.UnpinChatMessage(ctx, &telegram.UnpinChatMessageParams{ChatID: 1}); err != nil {
		t.Fatal(err)
	}
	if got := srv.Pinned(1); len(got) != 2 {
		t.Fatalf("Pinned = %v, want two left", got)
	}
	for _, id := range srv.Pinned(1) {
		if id == b.MessageID {
			t.Fatalf("Pinned = %v, the latest sent message should be unpinned", srv.Pinned(1))
		}
	}
	if err := c.UnpinChatMessage(ctx, &telegram.UnpinChatMessageParams{ChatID: 1, MessageID: a.MessageID}); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteMessage(ctx, 1, b.MessageID); err != nil {
		t.Fatal(err)
	}
	if got := srv.Pinned(1); len(got) != 1 || got[0] != 500 {
		t.Fatalf("Pinned = %v, want only the user's message", got)
	}
	for range 2 {
		if err := c.UnpinChatMessage(ctx, &telegram.UnpinChatMessageParams{ChatID: 1}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestChatsCommandsAndMenu(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t, telegramtest.WithBot(telegram.User{ID: 42, Username: "mybot"}))
	ctx := t.Context()
	if me, _ := c.GetMe(ctx); me.ID != 42 || me.Username != "mybot" || srv.Bot().ID != 42 {
		t.Errorf("GetMe = %+v, want the configured bot", me)
	}
	if _, err := c.GetChat(ctx, 5); err == nil {
		t.Error("GetChat of an unregistered chat succeeded")
	}
	srv.SetChat(telegram.Chat{ID: 5, Type: "private", FirstName: "Ann"})
	if ch, err := c.GetChat(ctx, 5); err != nil || ch.FirstName != "Ann" {
		t.Errorf("GetChat = %+v, %v", ch, err)
	}
	if err := c.LeaveChat(ctx, 5); err == nil {
		t.Error("leaving a private chat succeeded")
	}
	if err := c.LeaveChat(ctx, -5); err != nil {
		t.Errorf("leaving a group: %v", err)
	}
	cmds := []telegram.BotCommand{{Command: "start", Description: "Start"}}
	if err := c.SetMyCommands(ctx, &telegram.SetMyCommandsParams{Commands: cmds}); err != nil {
		t.Fatal(err)
	}
	if got := srv.Commands(); len(got) != 1 || got[0].Command != "start" {
		t.Errorf("Commands = %+v", got)
	}
	if srv.MenuButton() != nil {
		t.Error("MenuButton before any call should be nil")
	}
	if err := c.SetChatMenuButton(ctx, &telegram.SetChatMenuButtonParams{MenuButton: &telegram.MenuButton{Type: telegram.MenuButtonWebApp, Text: "App", WebApp: &telegram.WebAppInfo{URL: "http://insecure.example.com"}}}); err == nil {
		t.Error("a menu button with an http web app succeeded")
	}
	if err := c.SetChatMenuButton(ctx, &telegram.SetChatMenuButtonParams{MenuButton: &telegram.MenuButton{Type: telegram.MenuButtonWebApp, Text: "App", WebApp: &telegram.WebAppInfo{URL: "https://example.com"}}}); err != nil {
		t.Fatal(err)
	}
	if mb := srv.MenuButton(); mb == nil || mb.Text != "App" {
		t.Errorf("MenuButton = %+v", mb)
	}
}

func TestFiles(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	ctx := t.Context()
	id := srv.AddFile("report.pdf", []byte("contents"), 0)
	f, err := c.GetFile(ctx, id)
	if err != nil || f.FileSize != 8 || !strings.HasSuffix(f.FilePath, ".pdf") {
		t.Fatalf("GetFile = %+v, %v", f, err)
	}
	var buf bytes.Buffer
	if _, err := c.Download(ctx, f, &buf); err != nil || buf.String() != "contents" {
		t.Fatalf("Download = %q, %v", buf.String(), err)
	}
	big := srv.AddFile("big.bin", nil, telegramtest.MaxGetFileBytes+1)
	if _, err := c.GetFile(ctx, big); err == nil {
		t.Error("GetFile of a file over 20 MB succeeded")
	}
	f2, err := c.GetFile(ctx, srv.AddFile("weird.na/me!", []byte("x"), 0))
	if err != nil || strings.Contains(f2.FilePath, "!") {
		t.Errorf("GetFile = %+v, %v, want a plain path", f2, err)
	}
	f3, _ := c.GetFile(ctx, srv.AddFile("a.waytoolongextension", []byte("x"), 0))
	if strings.Contains(f3.FilePath, "waytoolong") {
		t.Errorf("path %q keeps a long extension", f3.FilePath)
	}
	if _, err := c.GetFile(ctx, "unknown"); err == nil {
		t.Error("GetFile of an unknown id succeeded")
	}
	nocontent := srv.AddFile("n.txt", nil, 5)
	nf, _ := c.GetFile(ctx, nocontent)
	if _, err := c.Download(ctx, nf, io.Discard); err == nil {
		t.Error("Download of a file without content succeeded")
	}
	// A file sent by id is found again.
	m, err := c.SendDocument(ctx, &telegram.SendDocumentParams{ChatID: 1, Document: telegram.FileRef(id)})
	if err != nil || m.Document == nil || m.Document.FileID != id {
		t.Errorf("SendDocument by id = %+v, %v", m, err)
	}
	// The token guards downloads.
	resp := get(t, srv.URL()+"/file/bot1:wrong/"+f.FilePath)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("download with a wrong token: %d, want 401", resp.StatusCode)
	}
}

// rawPost sends a request and returns the status and body.
func rawPost(t *testing.T, srv *telegramtest.Server, path, contentType string, body []byte) (int, string) {
	t.Helper()
	resp := post(t, srv.URL()+"/bot"+srv.Token()+"/"+path, contentType, body)
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestRequestFormats(t *testing.T) {
	t.Parallel()
	var mp bytes.Buffer
	w := multipart.NewWriter(&mp)
	_ = w.WriteField("chat_id", "1")
	_ = w.WriteField("text", "from multipart")
	_ = w.Close()
	form := url.Values{"chat_id": {"1"}, "text": {"from a form"}}.Encode()
	tests := []struct {
		name, path, ct string
		body           []byte
		status         int
		contains       string
	}{
		{name: "json", path: "sendMessage", ct: "application/json", body: []byte(`{"chat_id":1,"text":"from json"}`), status: 200, contains: "from json"},
		{name: "no content type", path: "sendMessage", ct: "", body: []byte(`{"chat_id":1,"text":"bare"}`), status: 200, contains: "bare"},
		{name: "empty body", path: "sendMessage", ct: "application/json", status: 400, contains: "chat not found"},
		{name: "form", path: "sendMessage", ct: "application/x-www-form-urlencoded", body: []byte(form), status: 200, contains: "from a form"},
		{name: "multipart", path: "sendMessage", ct: w.FormDataContentType(), body: mp.Bytes(), status: 200, contains: "from multipart"},
		{name: "multipart without boundary", path: "sendMessage", ct: "multipart/form-data", body: mp.Bytes(), status: 400, contains: "boundary"},
		{name: "broken multipart", path: "sendMessage", ct: "multipart/form-data; boundary=x", body: []byte("junk"), status: 413},
		{name: "broken json", path: "sendMessage", ct: "application/json", body: []byte("{"), status: 400, contains: "can't parse"},
		{name: "unsupported type", path: "sendMessage", ct: "text/plain", body: []byte("x"), status: 400, contains: "unsupported content type"},
		{name: "unknown method", path: "noSuchMethod", ct: "application/json", body: []byte("{}"), status: 404},
		{name: "bad entities", path: "sendMessage", ct: "application/json", body: []byte(`{"chat_id":1,"text":"x","entities":"nope"}`), status: 400},
		{name: "bad reply markup", path: "sendMessage", ct: "application/json", body: []byte(`{"chat_id":1,"text":"x","reply_markup":{"keyboard":[]}}`), status: 400, contains: "unsupported reply markup"},
		{name: "bad reply parameters", path: "sendMessage", ct: "application/json", body: []byte(`{"chat_id":1,"text":"x","reply_parameters":"nope"}`), status: 400},
		{name: "unparsable markup", path: "sendMessage", ct: "application/json", body: []byte(`{"chat_id":1,"text":"x","reply_markup":"nope"}`), status: 400},
		{name: "bad commands", path: "setMyCommands", ct: "application/json", body: []byte(`{"commands":"x"}`), status: 400},
		{name: "too many commands", path: "setMyCommands", ct: "application/json", body: []byte(`{"commands":[` + strings.Repeat(`{"command":"a","description":"b"},`, 100) + `{"command":"a","description":"b"}]}`), status: 400},
		{name: "bad menu button", path: "setChatMenuButton", ct: "application/json", body: []byte(`{"menu_button":"x"}`), status: 400},
		{name: "bad secret", path: "setWebhook", ct: "application/json", body: []byte(`{"url":"https://a.example.com","secret_token":"no spaces"}`), status: 400, contains: "secret token"},
		{name: "bad max connections", path: "setWebhook", ct: "application/json", body: []byte(`{"url":"https://a.example.com","max_connections":101}`), status: 400},
		{name: "bad allowed updates", path: "setWebhook", ct: "application/json", body: []byte(`{"url":"https://a.example.com","allowed_updates":"x"}`), status: 400},
		{name: "bad message ids", path: "deleteMessages", ct: "application/json", body: []byte(`{"chat_id":1,"message_ids":"x"}`), status: 400},
		{name: "bad media", path: "sendMediaGroup", ct: "application/json", body: []byte(`{"chat_id":1,"media":"x"}`), status: 400},
		{name: "one media item", path: "sendMediaGroup", ct: "application/json", body: []byte(`{"chat_id":1,"media":[{"type":"photo","media":"https://example.com/a.png"}]}`), status: 400},
		{name: "unknown media type", path: "sendMediaGroup", ct: "application/json", body: []byte(`{"chat_id":1,"media":[{"type":"x","media":"a"},{"type":"x","media":"a"}]}`), status: 400, contains: "unsupported media type"},
		{name: "missing attachment", path: "sendMediaGroup", ct: "application/json", body: []byte(`{"chat_id":1,"media":[{"type":"photo","media":"attach://nope"},{"type":"photo","media":"attach://nope"}]}`), status: 400, contains: "attached file"},
		{name: "no document", path: "sendDocument", ct: "application/json", body: []byte(`{"chat_id":1}`), status: 400, contains: "no document"},
		{name: "leave without chat", path: "leaveChat", ct: "application/json", body: []byte(`{}`), status: 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := telegramtest.New(t, telegramtest.WithLimits(telegramtest.Limits{Disabled: true}))
			status, body := rawPost(t, srv, tt.path, tt.ct, tt.body)
			if status != tt.status || !strings.Contains(body, tt.contains) {
				t.Fatalf("status = %d body = %s, want %d containing %q", status, body, tt.status, tt.contains)
			}
		})
	}
}

func TestOtherPaths(t *testing.T) {
	t.Parallel()
	srv := telegramtest.New(t)
	resp := get(t, srv.URL()+"/elsewhere")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
	resp = get(t, srv.URL()+"/file/bot"+srv.Token()+"/documents/none")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing file status = %d, want 404", resp.StatusCode)
	}
	srv.Close()
	srv.Close() // closing twice is fine
}

func TestAlbumAttachments(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	ms, err := c.SendMediaGroup(t.Context(), &telegram.SendMediaGroupParams{ChatID: 1, Media: []telegram.InputMedia{
		{Type: telegram.InputMediaVideo, Media: telegram.UploadFile("v.mp4", strings.NewReader("v"))},
		{Type: telegram.InputMediaAudio, Media: telegram.UploadFile("a.mp3", strings.NewReader("a"))},
	}, ReplyParameters: &telegram.ReplyParameters{MessageID: 1}})
	if err == nil {
		t.Fatalf("a reply to an unknown message succeeded: %+v", ms)
	}
	ms, err = c.SendMediaGroup(t.Context(), &telegram.SendMediaGroupParams{ChatID: 1, Media: []telegram.InputMedia{
		{Type: telegram.InputMediaVideo, Media: telegram.UploadFile("v.mp4", strings.NewReader("v"))},
		{Type: telegram.InputMediaAudio, Media: telegram.UploadFile("a.mp3", strings.NewReader("a"))},
	}})
	if err != nil || ms[0].Video == nil || ms[1].Audio == nil {
		t.Fatalf("SendMediaGroup = %+v, %v", ms, err)
	}
	if got := srv.Messages(1); len(got) != 2 {
		t.Errorf("Messages = %d, want 2", len(got))
	}
}

func TestSendToClosedTopicInAlbum(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	srv.GoneTopics(1)
	_, err := c.SendMediaGroup(t.Context(), &telegram.SendMediaGroupParams{ChatID: 1, MessageThreadID: 3, Media: []telegram.InputMedia{
		{Type: telegram.InputMediaPhoto, Media: telegram.FileRef("https://example.com/a.png")},
		{Type: telegram.InputMediaPhoto, Media: telegram.FileRef("https://example.com/b.png")},
	}})
	if !telegram.IsTopicGone(err) {
		t.Fatalf("album into a gone topic: %v, want ErrTopicGone", err)
	}
	_, err = c.SendPhoto(t.Context(), &telegram.SendPhotoParams{ChatID: 1, MessageThreadID: 3, Photo: telegram.FileRef("https://example.com/a.png")})
	if !telegram.IsTopicGone(err) {
		t.Fatalf("photo into a gone topic: %v, want ErrTopicGone", err)
	}
}

func TestNilClockAndConcurrency(t *testing.T) {
	t.Parallel()
	srv := telegramtest.New(t, telegramtest.WithClock(nil))
	c, err := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 8)
	for i := range 8 {
		go func() {
			_, err := send(t, c, int64(i+1), "x")
			done <- err
		}()
	}
	for range 8 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if n := len(srv.Calls()); n != 8 {
		t.Errorf("Calls = %d, want 8", n)
	}
}
