package telegramtest_test

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
	"github.com/aurimasniekis/go-x/telegram/telegramtest"
)

func TestSendMessageLimits(t *testing.T) {
	t.Parallel()
	group := int64(-100)
	tests := []struct {
		name    string
		chat    int64
		text    string
		markup  telegram.ReplyMarkup
		ents    []telegram.MessageEntity
		wantErr string // substring of the description; empty means success
	}{
		{name: "max length", chat: 1, text: strings.Repeat("a", telegramtest.MaxTextLen)},
		{name: "too long", chat: 1, text: strings.Repeat("a", telegramtest.MaxTextLen+1), wantErr: "message is too long"},
		{name: "emoji count as two units", chat: 1, text: strings.Repeat("😀", telegramtest.MaxTextLen/2)},
		{name: "emoji over the limit", chat: 1, text: strings.Repeat("😀", telegramtest.MaxTextLen/2+1), wantErr: "message is too long"},
		{name: "blank", chat: 1, text: "  \n", wantErr: "message text is empty"},
		{name: "callback data at limit", chat: 1, text: "x", markup: kb(telegram.InlineKeyboardButton{Text: "b", CallbackData: strings.Repeat("d", telegramtest.MaxCallbackData)})},
		{name: "callback data too long", chat: 1, text: "x", markup: kb(telegram.InlineKeyboardButton{Text: "b", CallbackData: strings.Repeat("d", telegramtest.MaxCallbackData+1)}), wantErr: "BUTTON_DATA_INVALID"},
		{name: "callback data counts bytes", chat: 1, text: "x", markup: kb(telegram.InlineKeyboardButton{Text: "b", CallbackData: strings.Repeat("é", 33)}), wantErr: "BUTTON_DATA_INVALID"},
		{name: "web app in private", chat: 1, text: "x", markup: kb(telegram.InlineKeyboardButton{Text: "b", WebApp: &telegram.WebAppInfo{URL: "https://example.com"}})},
		{name: "web app in group", chat: group, text: "x", markup: kb(telegram.InlineKeyboardButton{Text: "b", WebApp: &telegram.WebAppInfo{URL: "https://example.com"}}), wantErr: "BUTTON_TYPE_INVALID"},
		{name: "two actions", chat: 1, text: "x", markup: kb(telegram.InlineKeyboardButton{Text: "b", CallbackData: "d", URL: "https://example.com"}), wantErr: "exactly one action"},
		{name: "no action", chat: 1, text: "x", markup: kb(telegram.InlineKeyboardButton{Text: "b"}), wantErr: "exactly one action"},
		{name: "empty button text", chat: 1, text: "x", markup: kb(telegram.InlineKeyboardButton{CallbackData: "d"}), wantErr: "text must be non-empty"},
		{name: "force reply", chat: 1, text: "x", markup: &telegram.ForceReply{}},
		{name: "empty keyboard", chat: 1, text: "x", markup: &telegram.InlineKeyboardMarkup{}},
		{name: "entity inside", chat: 1, text: "hello", ents: []telegram.MessageEntity{{Type: "bold", Offset: 0, Length: 5}}},
		{name: "entity outside", chat: 1, text: "hello", ents: []telegram.MessageEntity{{Type: "bold", Offset: 3, Length: 5}}, wantErr: "outside the text"},
		{name: "entity offsets in utf16", chat: 1, text: "😀a", ents: []telegram.MessageEntity{{Type: "bold", Offset: 2, Length: 1}}},
		{name: "entity in utf16 outside", chat: 1, text: "😀a", ents: []telegram.MessageEntity{{Type: "bold", Offset: 2, Length: 2}}, wantErr: "outside the text"},
		{name: "overlap", chat: 1, text: "hello", ents: []telegram.MessageEntity{{Type: "bold", Offset: 0, Length: 3}, {Type: "italic", Offset: 2, Length: 3}}, wantErr: "overlap"},
		{name: "nested", chat: 1, text: "hello", ents: []telegram.MessageEntity{{Type: "bold", Offset: 0, Length: 5}, {Type: "italic", Offset: 1, Length: 2}}},
		{name: "inside code", chat: 1, text: "hello", ents: []telegram.MessageEntity{{Type: "code", Offset: 0, Length: 5}, {Type: "bold", Offset: 1, Length: 2}}, wantErr: "can't contain"},
		{name: "nested quotes", chat: 1, text: "hello", ents: []telegram.MessageEntity{{Type: "blockquote", Offset: 0, Length: 5}, {Type: "expandable_blockquote", Offset: 1, Length: 2}}, wantErr: "blockquotes"},
		{name: "text link without url", chat: 1, text: "hello", ents: []telegram.MessageEntity{{Type: "text_link", Offset: 0, Length: 5}}, wantErr: "text_link"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv, c, _ := setup(t, telegramtest.WithLimits(telegramtest.Limits{Disabled: true}))
			srv.SetChat(telegram.Chat{ID: group, Type: "supergroup"})
			_, err := c.SendMessage(t.Context(), &telegram.SendMessageParams{ChatID: tt.chat, Text: tt.text, ReplyMarkup: tt.markup, Entities: tt.ents})
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("SendMessage: %v", err)
				}
				return
			}
			var e *telegram.Error
			if !errors.As(err, &e) || e.Code != http.StatusBadRequest || !strings.Contains(e.Description, tt.wantErr) {
				t.Fatalf("SendMessage error = %v, want 400 containing %q", err, tt.wantErr)
			}
			if !telegram.IsPermanent(err) {
				t.Error("a refused send should be permanent")
			}
		})
	}
}

func TestCaptionAndAlbumLimits(t *testing.T) {
	t.Parallel()
	doc := func() telegram.InputFile { return telegram.UploadFile("a.txt", strings.NewReader("data")) }
	photo := func() telegram.InputFile { return telegram.UploadFile("a.png", strings.NewReader("png")) }
	tests := []struct {
		name    string
		run     func(t *testing.T, c *telegram.Client) error
		wantErr string
	}{
		{name: "caption at limit", run: func(t *testing.T, c *telegram.Client) error {
			t.Helper()
			_, err := c.SendDocument(t.Context(), &telegram.SendDocumentParams{ChatID: 1, Document: doc(), Caption: strings.Repeat("c", telegramtest.MaxCaptionLen)})
			return err
		}},
		{name: "caption too long", run: func(t *testing.T, c *telegram.Client) error {
			t.Helper()
			_, err := c.SendDocument(t.Context(), &telegram.SendDocumentParams{ChatID: 1, Document: doc(), Caption: strings.Repeat("c", telegramtest.MaxCaptionLen+1)})
			return err
		}, wantErr: "caption is too long"},
		{name: "photo", run: func(t *testing.T, c *telegram.Client) error {
			t.Helper()
			m, err := c.SendPhoto(t.Context(), &telegram.SendPhotoParams{ChatID: 1, Photo: photo()})
			if err == nil && len(m.Photo) != 1 {
				t.Errorf("Photo = %v, want one size", m.Photo)
			}
			return err
		}},
		{name: "album of two photos", run: func(t *testing.T, c *telegram.Client) error {
			t.Helper()
			ms, err := c.SendMediaGroup(t.Context(), &telegram.SendMediaGroupParams{ChatID: 1, Media: []telegram.InputMedia{
				{Type: telegram.InputMediaPhoto, Media: photo(), Caption: "first"},
				{Type: telegram.InputMediaPhoto, Media: photo()},
			}})
			if err == nil && (len(ms) != 2 || ms[0].MediaGroupID == "" || ms[0].MediaGroupID != ms[1].MediaGroupID) {
				t.Errorf("album messages = %+v, want two with one media_group_id", ms)
			}
			return err
		}},
		{name: "album mixes documents and photos", run: func(t *testing.T, c *telegram.Client) error {
			t.Helper()
			_, err := c.SendMediaGroup(t.Context(), &telegram.SendMediaGroupParams{ChatID: 1, Media: []telegram.InputMedia{
				{Type: telegram.InputMediaDocument, Media: doc()},
				{Type: telegram.InputMediaPhoto, Media: photo()},
			}})
			return err
		}, wantErr: "documents can be grouped only with documents"},
		{name: "album of documents", run: func(t *testing.T, c *telegram.Client) error {
			t.Helper()
			_, err := c.SendMediaGroup(t.Context(), &telegram.SendMediaGroupParams{ChatID: 1, Media: []telegram.InputMedia{
				{Type: telegram.InputMediaDocument, Media: doc()},
				{Type: telegram.InputMediaDocument, Media: doc()},
			}})
			return err
		}},
		{name: "album caption too long", run: func(t *testing.T, c *telegram.Client) error {
			t.Helper()
			_, err := c.SendMediaGroup(t.Context(), &telegram.SendMediaGroupParams{ChatID: 1, Media: []telegram.InputMedia{
				{Type: telegram.InputMediaPhoto, Media: photo(), Caption: strings.Repeat("c", telegramtest.MaxCaptionLen+1)},
				{Type: telegram.InputMediaPhoto, Media: photo()},
			}})
			return err
		}, wantErr: "caption is too long"},
		{name: "photo over 10 MB", run: func(t *testing.T, c *telegram.Client) error {
			t.Helper()
			_, err := c.SendPhoto(t.Context(), &telegram.SendPhotoParams{ChatID: 1, Photo: telegram.UploadFile("big.png", bytes.NewReader(make([]byte, telegramtest.MaxPhotoUpload+1)))})
			return err
		}, wantErr: "Request Entity Too Large"},
		{name: "unknown file id", run: func(t *testing.T, c *telegram.Client) error {
			t.Helper()
			_, err := c.SendDocument(t.Context(), &telegram.SendDocumentParams{ChatID: 1, Document: telegram.FileRef("nope")})
			return err
		}, wantErr: "wrong file identifier"},
		{name: "url reference", run: func(t *testing.T, c *telegram.Client) error {
			t.Helper()
			_, err := c.SendDocument(t.Context(), &telegram.SendDocumentParams{ChatID: 1, Document: telegram.FileRef("https://example.com/a.pdf")})
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, c, _ := setup(t, telegramtest.WithLimits(telegramtest.Limits{Disabled: true}))
			err := tt.run(t, c)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var e *telegram.Error
			if !errors.As(err, &e) || !strings.Contains(e.Description, tt.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestUploadedFileIsStored(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	m, err := c.SendDocument(t.Context(), &telegram.SendDocumentParams{ChatID: 1, Document: telegram.UploadFile("a.txt", strings.NewReader("hello")), Caption: "cap"})
	if err != nil {
		t.Fatalf("SendDocument: %v", err)
	}
	got, ok := srv.FileContent(m.Document.FileID)
	if !ok || string(got) != "hello" {
		t.Fatalf("FileContent = %q, %v, want hello", got, ok)
	}
	if _, ok := srv.FileContent("missing"); ok {
		t.Error("FileContent found a missing file")
	}
	if msgs := srv.Messages(1); len(msgs) != 1 || msgs[0].Caption != "cap" {
		t.Errorf("Messages = %+v, want one with caption", msgs)
	}
	calls := srv.Calls("sendDocument")
	if len(calls) != 1 || string(calls[0].Files["document"]) != "hello" || calls[0].Params["chat_id"] != "1" {
		t.Errorf("Calls = %+v, want the upload recorded", calls)
	}
}

func TestRateLimit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		chat   int64
		limits telegramtest.Limits
		burst  int           // sends accepted before the first 429
		retry  time.Duration // retry_after of that 429
		after  time.Duration // advance that makes one more send pass
	}{
		{name: "private chat default", chat: 1, burst: 3, retry: time.Second, after: time.Second},
		{name: "private chat slow refill", chat: 1, limits: telegramtest.Limits{ChatPerSecond: 0.25, ChatBurst: 1}, burst: 1, retry: 4 * time.Second, after: 4 * time.Second},
		{name: "group default", chat: -5, burst: 20, retry: 3 * time.Second, after: 3 * time.Second},
		{name: "global", chat: 1, limits: telegramtest.Limits{GlobalPerSecond: 2, ChatBurst: 50, ChatPerSecond: 50}, burst: 2, retry: time.Second, after: 500 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, c, clk := setup(t, telegramtest.WithLimits(tt.limits))
			for i := range tt.burst {
				if _, err := send(t, c, tt.chat, "m"); err != nil {
					t.Fatalf("send %d: %v", i, err)
				}
			}
			_, err := send(t, c, tt.chat, "m")
			if !errors.Is(err, telegram.ErrRateLimited) {
				t.Fatalf("send over the limit: %v, want ErrRateLimited", err)
			}
			if d, ok := telegram.RetryAfter(err); !ok || d != tt.retry {
				t.Fatalf("RetryAfter = %v, %v, want %v", d, ok, tt.retry)
			}
			if telegram.IsPermanent(err) {
				t.Error("a 429 should not be permanent")
			}
			clk.Advance(tt.after - time.Millisecond)
			if _, err := send(t, c, tt.chat, "m"); !errors.Is(err, telegram.ErrRateLimited) {
				t.Fatalf("send just before the refill: %v, want ErrRateLimited", err)
			}
			clk.Advance(time.Millisecond)
			if _, err := send(t, c, tt.chat, "m"); err != nil {
				t.Fatalf("send after the wait: %v", err)
			}
		})
	}
}

func TestRateLimitDisabled(t *testing.T) {
	t.Parallel()
	_, c, _ := setup(t, telegramtest.WithLimits(telegramtest.Limits{Disabled: true}))
	for i := range 100 {
		if _, err := send(t, c, 1, "m"); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
}

func TestRateLimitIsPerChat(t *testing.T) {
	t.Parallel()
	_, c, _ := setup(t)
	for range 3 {
		if _, err := send(t, c, 1, "m"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := send(t, c, 2, "m"); err != nil {
		t.Fatalf("another chat should not be limited: %v", err)
	}
}
