package telegram_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram"
)

func TestNewToken(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		token string
		ok    bool
	}{
		{"valid", fakeToken(), true},
		{"empty", "", false},
		{"no colon", "123456", false},
		{"empty id", ":abc", false},
		{"empty secret", "123456:", false},
		{"zero id", "0:abc", false},
		{"id with letters", "12a:abc", false},
		{"id too long", strings.Repeat("9", 21) + ":abc", false},
		{"id overflows int64", strings.Repeat("9", 20) + ":abc", false},
		{"secret with slash", "123:ab/../c", false},
		{"secret with query", "123:abc?x=1", false},
		{"secret with fragment", "123:abc#x", false},
		{"secret with space", "123:ab c", false},
		{"secret with second colon", "123:ab:c", false},
		{"secret too long", "123:" + strings.Repeat("a", 129), false},
		{"longest secret", "123:" + strings.Repeat("a", 128), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, err := telegram.New(tt.token)
			if tt.ok {
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				return
			}
			if c != nil || !errors.Is(err, telegram.ErrInvalidToken) {
				t.Fatalf("New = %v, %v; want ErrInvalidToken", c, err)
			}
			if tt.token != "" && strings.Contains(err.Error(), tt.token) {
				t.Fatalf("error contains the token: %v", err)
			}
		})
	}
}

func TestNewBaseURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		url  string
		want string // request URL prefix; empty when New must fail
	}{
		{"default", "", ""},
		{"https", "https://bot.example.com", "https://bot.example.com/bot"},
		{"https with path and slash", "https://example.com/tg/", "https://example.com/tg/bot"},
		{"http loopback v4", "http://127.0.0.1:8081", "http://127.0.0.1:8081/bot"},
		{"http loopback v6", "http://[::1]:8081", "http://[::1]:8081/bot"},
		{"http localhost", "http://LocalHost:8081", "http://LocalHost:8081/bot"},
		{"http remote", "http://example.com", ""},
		{"http private", "http://10.0.0.1", ""},
		{"ftp", "ftp://example.com", ""},
		{"relative", "/bot", ""},
		{"no host", "https://", ""},
		{"credentials", "https://user:pw@example.com", ""},
		{"query", "https://example.com/?a=1", ""},
		{"empty query", "https://example.com/?", ""},
		{"fragment", "https://example.com/#x", ""},
		{"opaque", "https:example.com", ""},
		{"unparsable", "https://exa mple.com/%zz", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got string
			rt := &fakeRT{answer: func(r *http.Request, _ []byte) (*http.Response, error) {
				got = r.URL.String()
				return respond(http.StatusOK, `{"ok":true,"result":{"id":1}}`), nil
			}}
			opts := []telegram.Option{telegram.WithHTTPClient(&http.Client{Transport: rt})}
			if tt.url != "" {
				opts = append(opts, telegram.WithBaseURL(tt.url))
			}
			c, err := telegram.New(fakeToken(), opts...)
			if tt.url != "" && tt.want == "" {
				if !errors.Is(err, telegram.ErrInvalidBaseURL) {
					t.Fatalf("New = %v; want ErrInvalidBaseURL", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if _, err := c.GetMe(t.Context()); err != nil {
				t.Fatalf("GetMe: %v", err)
			}
			want := tt.want
			if want == "" {
				want = telegram.DefaultBaseURL + "/bot"
			}
			if want += fakeToken() + "/getMe"; got != want {
				t.Fatalf("request URL = %q, want %q", got, want)
			}
		})
	}
}

func TestNewIgnoresNilOption(t *testing.T) {
	t.Parallel()
	c, err := telegram.New(fakeToken(), nil)
	if err != nil || c.BotID() != 123456 {
		t.Fatalf("New = %v, %v", c, err)
	}
}

func TestMethods(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		method   string
		result   string
		wantBody string // empty: no body
		run      func(t *testing.T, c *telegram.Client)
	}{
		{
			name: "getMe", method: "getMe",
			result: `{"id":42,"is_bot":true,"first_name":"Bot","username":"example_bot"}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				u, err := c.GetMe(t.Context())
				if err != nil || u.ID != 42 || !u.IsBot || u.Username != "example_bot" {
					t.Fatalf("GetMe = %+v, %v", u, err)
				}
			},
		},
		{
			name: "sendMessage", method: "sendMessage",
			result: `{"message_id":7,"date":1700000000,"chat":{"id":-100,"type":"supergroup"},"text":"hi"}`,
			wantBody: `{"chat_id":-100,"message_thread_id":3,"text":"<b>hi</b>","parse_mode":"HTML",
				"link_preview_options":{"is_disabled":true},"disable_notification":true,
				"reply_parameters":{"message_id":5},
				"reply_markup":{"inline_keyboard":[[{"text":"Yes","callback_data":"y"},{"text":"Docs","url":"https://example.com"}]]}}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				m, err := c.SendMessage(t.Context(), &telegram.SendMessageParams{
					ChatID: -100, MessageThreadID: 3, Text: "<b>hi</b>", ParseMode: telegram.ParseModeHTML,
					LinkPreviewOptions:  &telegram.LinkPreviewOptions{IsDisabled: true},
					DisableNotification: true,
					ReplyParameters:     &telegram.ReplyParameters{MessageID: 5},
					ReplyMarkup: &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{{
						{Text: "Yes", CallbackData: "y"}, {Text: "Docs", URL: "https://example.com"},
					}}},
				})
				if err != nil || m.MessageID != 7 || m.Chat.ID != -100 || m.Time() != time.Unix(1700000000, 0).UTC() {
					t.Fatalf("SendMessage = %+v, %v", m, err)
				}
			},
		},
		{
			name: "editMessageText removes keyboard", method: "editMessageText",
			result:   `{"message_id":7,"date":1,"chat":{"id":1,"type":"private"},"text":"done"}`,
			wantBody: `{"chat_id":1,"message_id":7,"text":"done","reply_markup":{"inline_keyboard":[]}}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				m, err := c.EditMessageText(t.Context(), &telegram.EditMessageTextParams{
					ChatID: 1, MessageID: 7, Text: "done", ReplyMarkup: &telegram.InlineKeyboardMarkup{},
				})
				if err != nil || m.Text != "done" {
					t.Fatalf("EditMessageText = %+v, %v", m, err)
				}
			},
		},
		{
			name: "editMessageText inline", method: "editMessageText",
			result:   "true",
			wantBody: `{"inline_message_id":"abc","text":"done"}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				m, err := c.EditMessageText(t.Context(), &telegram.EditMessageTextParams{InlineMessageID: "abc", Text: "done"})
				if err != nil || m.MessageID != 0 {
					t.Fatalf("EditMessageText = %+v, %v", m, err)
				}
			},
		},
		{
			name: "editMessageText bad result", method: "editMessageText",
			result:   `"nope"`,
			wantBody: `{"chat_id":1,"message_id":2,"text":"x"}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				_, err := c.EditMessageText(t.Context(), &telegram.EditMessageTextParams{ChatID: 1, MessageID: 2, Text: "x"})
				if e, ok := errors.AsType[*telegram.Error](err); !ok || e.Code != http.StatusOK || telegram.IsPermanent(err) {
					t.Fatalf("err = %v", err)
				}
			},
		},
		{
			name: "answerCallbackQuery", method: "answerCallbackQuery",
			result:   "true",
			wantBody: `{"callback_query_id":"q1","text":"Saved","show_alert":true,"cache_time":5}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				must(t, c.AnswerCallbackQuery(t.Context(), &telegram.AnswerCallbackQueryParams{
					CallbackQueryID: "q1", Text: "Saved", ShowAlert: true, CacheTime: 5500 * time.Millisecond,
				}))
			},
		},
		{
			name: "getUpdates", method: "getUpdates",
			result: `[{"update_id":10,"message":{"message_id":1,"date":1,"chat":{"id":5,"type":"private"},"text":"/start"}},
				{"update_id":11,"callback_query":{"id":"q","from":{"id":5,"is_bot":false,"first_name":"A"},"chat_instance":"c","data":"y"}},
				{"update_id":12,"poll":{"id":"p"}}]`,
			wantBody: `{"offset":10,"limit":50,"timeout":30,"allowed_updates":["message","callback_query"]}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				u, err := c.GetUpdates(t.Context(), telegram.GetUpdatesParams{
					Offset: 10, Limit: 50, Timeout: 30 * time.Second,
					AllowedUpdates: []string{telegram.UpdateMessage, telegram.UpdateCallbackQuery},
				})
				if err != nil || len(u) != 3 || u[0].Message.Text != "/start" || u[1].CallbackQuery.Data != "y" ||
					u[2].Message != nil || u[2].CallbackQuery != nil {
					t.Fatalf("GetUpdates = %+v, %v", u, err)
				}
			},
		},
		{
			name: "getUpdates all kinds", method: "getUpdates",
			result:   "[]",
			wantBody: `{"allowed_updates":[]}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				_, err := c.GetUpdates(t.Context(), telegram.GetUpdatesParams{AllowedUpdates: []string{}})
				must(t, err)
			},
		},
		{
			name: "getUpdates defaults", method: "getUpdates",
			result:   "[]",
			wantBody: `{}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				_, err := c.GetUpdates(t.Context(), telegram.GetUpdatesParams{})
				must(t, err)
			},
		},
		{
			name: "setWebhook", method: "setWebhook",
			result:   "true",
			wantBody: `{"url":"https://example.com/hook","secret_token":"s3cr3t_-","allowed_updates":["message"],"max_connections":10,"drop_pending_updates":true}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				must(t, c.SetWebhook(t.Context(), &telegram.SetWebhookParams{
					URL: "https://example.com/hook", SecretToken: "s3cr3t_-", AllowedUpdates: []string{"message"},
					MaxConnections: 10, DropPendingUpdates: true,
				}))
			},
		},
		{
			name: "deleteWebhook", method: "deleteWebhook",
			result:   "true",
			wantBody: `{"drop_pending_updates":true}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				must(t, c.DeleteWebhook(t.Context(), true))
			},
		},
		{
			name: "getFile", method: "getFile",
			result:   `{"file_id":"f1","file_unique_id":"u1","file_size":3,"file_path":"documents/file_1.txt"}`,
			wantBody: `{"file_id":"f1"}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				f, err := c.GetFile(t.Context(), "f1")
				if err != nil || f.FilePath != "documents/file_1.txt" || f.FileSize != 3 {
					t.Fatalf("GetFile = %+v, %v", f, err)
				}
			},
		},
		{
			name: "call", method: "getChat",
			result:   `{"id":-5,"type":"group","title":"Team"}`,
			wantBody: `{"chat_id":-5}`,
			run: func(t *testing.T, c *telegram.Client) {
				t.Helper()
				var chat telegram.Chat
				must(t, c.Call(t.Context(), "getChat", map[string]int64{"chat_id": -5}, &chat))
				if chat.Title != "Team" {
					t.Fatalf("chat = %+v", chat)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{result: tt.result}
			tt.run(t, newClient(t, rt))
			reqs := rt.requests()
			if len(reqs) != 1 {
				t.Fatalf("%d requests, want 1", len(reqs))
			}
			r := reqs[0]
			if r.Method != http.MethodPost || r.Path != "/bot"+fakeToken()+"/"+tt.method {
				t.Fatalf("request = %s %s", r.Method, r.Path)
			}
			if tt.wantBody == "" {
				if len(r.Body) != 0 || r.Header.Get("Content-Type") != "" {
					t.Fatalf("unexpected body %q (%s)", r.Body, r.Header.Get("Content-Type"))
				}
				return
			}
			if r.Header.Get("Content-Type") != "application/json" {
				t.Fatalf("Content-Type = %q", r.Header.Get("Content-Type"))
			}
			if !jsonEqual(t, r.Body, tt.wantBody) {
				t.Fatalf("body = %s\nwant %s", r.Body, tt.wantBody)
			}
		})
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestRefusedBeforeSending(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		call func(c *telegram.Client) error
	}{
		{"call with path", func(c *telegram.Client) error { return c.Call(t.Context(), "getMe/../x", nil, nil) }},
		{"call empty", func(c *telegram.Client) error { return c.Call(t.Context(), "", nil, nil) }},
		{"call too long", func(c *telegram.Client) error { return c.Call(t.Context(), strings.Repeat("a", 65), nil, nil) }},
		{"sendMessage nil", func(c *telegram.Client) error { _, err := c.SendMessage(t.Context(), nil); return err }},
		{"editMessageText nil", func(c *telegram.Client) error { _, err := c.EditMessageText(t.Context(), nil); return err }},
		{"answerCallbackQuery nil", func(c *telegram.Client) error { return c.AnswerCallbackQuery(t.Context(), nil) }},
		{"setWebhook nil", func(c *telegram.Client) error { return c.SetWebhook(t.Context(), nil) }},
		{"setWebhook http", func(c *telegram.Client) error {
			return c.SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "http://example.com/hook"})
		}},
		{"setWebhook relative", func(c *telegram.Client) error {
			return c.SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "/hook"})
		}},
		{"setWebhook credentials", func(c *telegram.Client) error {
			return c.SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "https://user@example.com/hook"})
		}},
		{"setWebhook bad secret", func(c *telegram.Client) error {
			return c.SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "https://example.com/hook", SecretToken: "has space"})
		}},
		{"setWebhook long secret", func(c *telegram.Client) error {
			return c.SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "https://example.com/hook", SecretToken: strings.Repeat("a", 257)})
		}},
		{"getUpdates negative timeout", func(c *telegram.Client) error {
			_, err := c.GetUpdates(t.Context(), telegram.GetUpdatesParams{Timeout: -time.Second})
			return err
		}},
		{"getUpdates negative limit", func(c *telegram.Client) error {
			_, err := c.GetUpdates(t.Context(), telegram.GetUpdatesParams{Limit: -1})
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{result: "true"}
			err := tt.call(newClient(t, rt))
			if !errors.Is(err, telegram.ErrInvalidRequest) || !telegram.IsPermanent(err) {
				t.Fatalf("err = %v; want permanent ErrInvalidRequest", err)
			}
			if n := len(rt.requests()); n != 0 {
				t.Fatalf("%d requests sent", n)
			}
		})
	}
}

func TestEncodeError(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{result: "true"}
	err := newClient(t, rt).Call(t.Context(), "sendMessage", map[string]any{"bad": make(chan int)}, nil)
	if err == nil || len(rt.requests()) != 0 {
		t.Fatalf("err = %v, requests = %d", err, len(rt.requests()))
	}
}

func TestLogger(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rt := &fakeRT{result: "true"}
	c := newClient(t, rt, telegram.WithLogger(logger))
	must(t, c.DeleteWebhook(t.Context(), false))
	out := buf.String()
	if !strings.Contains(out, "method=deleteWebhook") || !strings.Contains(out, "status=200") {
		t.Fatalf("log = %q", out)
	}
	assertNoSecret(t, out)
}

// TestGetUpdatesTimeoutWholeSeconds checks that a fractional long-poll
// timeout is rounded up, so it never reaches Telegram as zero (which would
// return at once and make the poll loop spin).
func TestGetUpdatesTimeoutWholeSeconds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		timeout time.Duration
		want    string
	}{
		{name: "whole seconds", timeout: 30 * time.Second, want: `{"timeout":30}`},
		{name: "half second rounds up", timeout: 500 * time.Millisecond, want: `{"timeout":1}`},
		{name: "fraction rounds up", timeout: 1500 * time.Millisecond, want: `{"timeout":2}`},
		{name: "one nanosecond rounds up", timeout: time.Nanosecond, want: `{"timeout":1}`},
		{name: "zero is omitted", timeout: 0, want: `{}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{result: "[]"}
			_, err := newClient(t, rt).GetUpdates(t.Context(), telegram.GetUpdatesParams{Timeout: tt.timeout})
			must(t, err)
			reqs := rt.requests()
			if len(reqs) != 1 || !jsonEqual(t, reqs[0].Body, tt.want) {
				t.Fatalf("requests = %+v; want one body %s", reqs, tt.want)
			}
		})
	}
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{result: `{"message_id":1,"date":1,"chat":{"id":1,"type":"private"}}`}
	c := newClient(t, rt)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			_, err := c.SendMessage(t.Context(), &telegram.SendMessageParams{ChatID: int64(i + 1), Text: "x"})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(rt.requests()); n != 16 {
		t.Fatalf("%d requests, want 16", n)
	}
}

func TestMessageTime(t *testing.T) {
	t.Parallel()
	var m telegram.Message
	if !m.Time().IsZero() {
		t.Fatal("zero Date must give the zero time")
	}
	m.Date = 1700000000
	if got := m.Time(); got.Location() != time.UTC || got.Unix() != 1700000000 {
		t.Fatalf("Time = %v", got)
	}
}
