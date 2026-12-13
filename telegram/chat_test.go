package telegram_test

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/telegram"
)

func TestTypedMethods(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		result   string
		call     func(c *telegram.Client) error
		wantPath string
		wantBody string
	}{
		{
			"EditMessageReplyMarkup", `{"message_id":5,"date":1,"chat":{"id":1,"type":"private"}}`,
			func(c *telegram.Client) error {
				m, err := c.EditMessageReplyMarkup(t.Context(), &telegram.EditMessageReplyMarkupParams{
					ChatID: 1, MessageID: 5,
					ReplyMarkup: &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{{{Text: "x", CallbackData: "y"}}}},
				})
				if err == nil && m.MessageID != 5 {
					return errors.New("message not decoded")
				}
				return err
			}, "editMessageReplyMarkup", `{"chat_id":1,"message_id":5,"reply_markup":{"inline_keyboard":[[{"text":"x","callback_data":"y"}]]}}`,
		},
		{
			"EditMessageReplyMarkup removes buttons", "true",
			func(c *telegram.Client) error {
				_, err := c.EditMessageReplyMarkup(t.Context(), &telegram.EditMessageReplyMarkupParams{InlineMessageID: "i1"})
				return err
			}, "editMessageReplyMarkup", `{"inline_message_id":"i1","reply_markup":{"inline_keyboard":[]}}`,
		},
		{
			"DeleteMessage", "true",
			func(c *telegram.Client) error { return c.DeleteMessage(t.Context(), -100, 9) },
			"deleteMessage", `{"chat_id":-100,"message_id":9}`,
		},
		{
			"DeleteMessages", "true",
			func(c *telegram.Client) error { return c.DeleteMessages(t.Context(), -100, []int64{1, 2, 3}) },
			"deleteMessages", `{"chat_id":-100,"message_ids":[1,2,3]}`,
		},
		{
			"GetChat", `{"id":-100,"type":"supergroup","is_forum":true,"description":"d"}`,
			func(c *telegram.Client) error {
				ch, err := c.GetChat(t.Context(), -100)
				if err == nil && (!ch.IsForum || ch.Description != "d") {
					return errors.New("chat not decoded")
				}
				return err
			}, "getChat", `{"chat_id":-100}`,
		},
		{
			"LeaveChat", "true",
			func(c *telegram.Client) error { return c.LeaveChat(t.Context(), -100) },
			"leaveChat", `{"chat_id":-100}`,
		},
		{
			"PinChatMessage", "true",
			func(c *telegram.Client) error {
				return c.PinChatMessage(t.Context(), &telegram.PinChatMessageParams{ChatID: 1, MessageID: 2, DisableNotification: true})
			}, "pinChatMessage", `{"chat_id":1,"message_id":2,"disable_notification":true}`,
		},
		{
			"UnpinChatMessage", "true",
			func(c *telegram.Client) error {
				return c.UnpinChatMessage(t.Context(), &telegram.UnpinChatMessageParams{ChatID: 1})
			}, "unpinChatMessage", `{"chat_id":1}`,
		},
		{
			"GetWebhookInfo", `{"url":"https://example.com/hook","pending_update_count":3,"last_error_message":"boom"}`,
			func(c *telegram.Client) error {
				w, err := c.GetWebhookInfo(t.Context())
				if err == nil && (w.URL != "https://example.com/hook" || w.PendingUpdateCount != 3) {
					return errors.New("webhook info not decoded")
				}
				return err
			}, "getWebhookInfo", "",
		},
		{
			"SetMyCommands", "true",
			func(c *telegram.Client) error {
				return c.SetMyCommands(t.Context(), &telegram.SetMyCommandsParams{
					Commands: []telegram.BotCommand{{Command: "start", Description: "Start"}},
					Scope:    &telegram.BotCommandScope{Type: telegram.CommandScopeChat, ChatID: 5}, LanguageCode: "en",
				})
			}, "setMyCommands", `{"commands":[{"command":"start","description":"Start"}],"scope":{"type":"chat","chat_id":5},"language_code":"en"}`,
		},
		{
			"SetMyCommands empty list", "true",
			func(c *telegram.Client) error { return c.SetMyCommands(t.Context(), &telegram.SetMyCommandsParams{}) },
			"setMyCommands", `{"commands":[]}`,
		},
		{
			"SetChatMenuButton", "true",
			func(c *telegram.Client) error {
				return c.SetChatMenuButton(t.Context(), &telegram.SetChatMenuButtonParams{
					ChatID:     4,
					MenuButton: &telegram.MenuButton{Type: telegram.MenuButtonWebApp, Text: "Open", WebApp: &telegram.WebAppInfo{URL: "https://example.com/app"}},
				})
			}, "setChatMenuButton", `{"chat_id":4,"menu_button":{"type":"web_app","text":"Open","web_app":{"url":"https://example.com/app"}}}`,
		},
		{
			"CreateForumTopic", `{"message_thread_id":77,"name":"Build","icon_color":7322096}`,
			func(c *telegram.Client) error {
				tp, err := c.CreateForumTopic(t.Context(), &telegram.CreateForumTopicParams{ChatID: -100, Name: "Build", IconColor: 7322096})
				if err == nil && tp.MessageThreadID != 77 {
					return errors.New("topic not decoded")
				}
				return err
			}, "createForumTopic", `{"chat_id":-100,"name":"Build","icon_color":7322096}`,
		},
		{
			"EditForumTopic removes icon", "true",
			func(c *telegram.Client) error {
				empty := ""
				return c.EditForumTopic(t.Context(), &telegram.EditForumTopicParams{ChatID: -100, MessageThreadID: 77, Name: "New", IconCustomEmojiID: &empty})
			}, "editForumTopic", `{"chat_id":-100,"message_thread_id":77,"name":"New","icon_custom_emoji_id":""}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{result: tt.result}
			if err := tt.call(newClient(t, rt)); err != nil {
				t.Fatalf("call: %v", err)
			}
			reqs := rt.requests()
			if len(reqs) != 1 || reqs[0].Method != http.MethodPost || !strings.HasSuffix(reqs[0].Path, "/"+tt.wantPath) {
				t.Fatalf("requests = %+v, want one POST to %s", reqs, tt.wantPath)
			}
			if tt.wantBody == "" {
				if len(reqs[0].Body) != 0 {
					t.Fatalf("body = %s, want none", reqs[0].Body)
				}
				return
			}
			if !jsonEqual(t, reqs[0].Body, tt.wantBody) {
				t.Fatalf("body = %s, want %s", reqs[0].Body, tt.wantBody)
			}
		})
	}
}

func TestInvalidParams(t *testing.T) {
	t.Parallel()
	tooMany := make([]int64, 101)
	tests := []struct {
		name string
		call func(c *telegram.Client) error
	}{
		{"EditMessageReplyMarkup nil", func(c *telegram.Client) error { _, err := c.EditMessageReplyMarkup(t.Context(), nil); return err }},
		{"DeleteMessages none", func(c *telegram.Client) error { return c.DeleteMessages(t.Context(), 1, nil) }},
		{"DeleteMessages too many", func(c *telegram.Client) error { return c.DeleteMessages(t.Context(), 1, tooMany) }},
		{"PinChatMessage nil", func(c *telegram.Client) error { return c.PinChatMessage(t.Context(), nil) }},
		{"UnpinChatMessage nil", func(c *telegram.Client) error { return c.UnpinChatMessage(t.Context(), nil) }},
		{"SetMyCommands nil", func(c *telegram.Client) error { return c.SetMyCommands(t.Context(), nil) }},
		{"SetMyCommands too many", func(c *telegram.Client) error {
			return c.SetMyCommands(t.Context(), &telegram.SetMyCommandsParams{Commands: make([]telegram.BotCommand, 101)})
		}},
		{"SetChatMenuButton nil", func(c *telegram.Client) error { return c.SetChatMenuButton(t.Context(), nil) }},
		{"CreateForumTopic nil", func(c *telegram.Client) error { _, err := c.CreateForumTopic(t.Context(), nil); return err }},
		{"CreateForumTopic empty name", func(c *telegram.Client) error {
			_, err := c.CreateForumTopic(t.Context(), &telegram.CreateForumTopicParams{ChatID: 1})
			return err
		}},
		{"EditForumTopic nil", func(c *telegram.Client) error { return c.EditForumTopic(t.Context(), nil) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{result: "true"}
			err := tt.call(newClient(t, rt))
			if !errors.Is(err, telegram.ErrInvalidRequest) {
				t.Fatalf("err = %v, want ErrInvalidRequest", err)
			}
			if n := len(rt.requests()); n != 0 {
				t.Fatalf("%d requests sent, want none", n)
			}
		})
	}
}

func TestIsTopicGone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		code int
		desc string
		want bool
	}{
		{"thread not found", 400, "Bad Request: message thread not found", true},
		{"topic deleted", 400, "Bad Request: TOPIC_DELETED", true},
		{"topic id invalid", 400, "Bad Request: TOPIC_ID_INVALID", true},
		{"topic closed is not gone", 400, "Bad Request: TOPIC_CLOSED", false},
		{"other 400", 400, "Bad Request: chat not found", false},
		{"wrong code", 403, "message thread not found", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := &telegram.Error{Method: "sendMessage", Code: tt.code, Description: tt.desc}
			if got := telegram.IsTopicGone(e); got != tt.want {
				t.Fatalf("IsTopicGone = %t, want %t", got, tt.want)
			}
			if got := errors.Is(e, telegram.ErrTopicGone); got != tt.want {
				t.Fatalf("errors.Is = %t, want %t", got, tt.want)
			}
		})
	}
	if telegram.IsTopicGone(nil) || telegram.IsTopicGone(errors.New("x")) {
		t.Fatal("IsTopicGone true for a non-Telegram error")
	}
}

func TestWebhookInfoHidesURL(t *testing.T) {
	t.Parallel()
	w := telegram.WebhookInfo{URL: "https://example.com/secret-path?k=v", PendingUpdateCount: 2}
	if s := fmt.Sprintf("%v %+v", w, w); strings.Contains(s, "secret-path") || !strings.Contains(s, "example.com") {
		t.Fatalf("Format = %q", s)
	}
	var sb strings.Builder
	slog.New(slog.NewTextHandler(&sb, nil)).Info("x", "w", w)
	if strings.Contains(sb.String(), "secret-path") {
		t.Fatalf("slog output = %q", sb.String())
	}
}
