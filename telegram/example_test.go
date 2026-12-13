package telegram_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/telegram"
)

// fromBotFather is a made-up token in the shape BotFather hands out. Real
// programs read the token from a file or a secret store.
const fromBotFather = "123456:example-not-a-real-token"

// fakeBotAPI starts a loopback server that answers a few Bot API methods
// the way Telegram does, so the examples run without the network.
func fakeBotAPI() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		answer := func(status int, v string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, v)
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/file/"):
			_, _ = io.WriteString(w, "report contents")
		case method == "sendMessage":
			var p struct {
				ChatID int64  `json:"chat_id"`
				Text   string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&p)
			switch p.ChatID {
			case 403:
				answer(403, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`)
			case 429:
				answer(429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 3","parameters":{"retry_after":3}}`)
			default:
				answer(200, fmt.Sprintf(`{"ok":true,"result":{"message_id":42,"date":1700000000,"chat":{"id":%d,"type":"private"},"text":%q}}`, p.ChatID, p.Text))
			}
		case method == "editMessageText":
			answer(400, `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified"}`)
		case method == "getUpdates":
			var p struct {
				Offset int64 `json:"offset"`
			}
			_ = json.NewDecoder(r.Body).Decode(&p)
			if p.Offset > 101 {
				answer(200, `{"ok":true,"result":[]}`)
				return
			}
			answer(200, `{"ok":true,"result":[`+
				`{"update_id":100,"message":{"message_id":1,"date":1700000000,"chat":{"id":7,"type":"private"},"text":"/start"}},`+
				`{"update_id":101,"callback_query":{"id":"q1","from":{"id":7,"is_bot":false,"first_name":"Ada"},"chat_instance":"c","data":"approve"}}]}`)
		case method == "answerCallbackQuery":
			answer(200, `{"ok":true,"result":true}`)
		case method == "getFile":
			answer(200, `{"ok":true,"result":{"file_id":"f1","file_unique_id":"u1","file_size":15,"file_path":"documents/file_3.txt"}}`)
		default:
			answer(404, `{"ok":false,"error_code":404,"description":"Not Found"}`)
		}
	}))
}

// Example sends an HTML message with an inline keyboard. WithBaseURL
// points the client at a local fake of the Bot API; without it the client
// talks to api.telegram.org.
func Example() {
	srv := fakeBotAPI()
	defer srv.Close()

	bot, err := telegram.New(fromBotFather, telegram.WithBaseURL(srv.URL))
	if err != nil {
		fmt.Println(err)
		return
	}
	msg, err := bot.SendMessage(context.Background(), &telegram.SendMessageParams{
		ChatID:    7,
		Text:      "<b>Deploy</b> to production?",
		ParseMode: telegram.ParseModeHTML,
		ReplyMarkup: &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{{
			{Text: "Approve", CallbackData: "approve"},
			{Text: "Deny", CallbackData: "deny"},
		}}},
	})
	if err != nil {
		fmt.Println("send failed:", err)
		return
	}
	fmt.Println(bot.BotID(), msg.MessageID, msg.Time().Format(time.RFC3339))
	// Output: 123456 42 2023-11-14T22:13:20Z
}

// ExampleClient_GetUpdates long-polls for updates. Each call asks for the
// updates after the last one handled, which confirms the earlier ones.
// Real loops use a Timeout of 30-50 seconds and stop when ctx ends.
func ExampleClient_GetUpdates() {
	srv := fakeBotAPI()
	defer srv.Close()
	bot, err := telegram.New(fromBotFather, telegram.WithBaseURL(srv.URL))
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()

	var offset int64
	for range 2 {
		updates, err := bot.GetUpdates(ctx, telegram.GetUpdatesParams{
			Offset:         offset,
			Timeout:        time.Second,
			AllowedUpdates: []string{telegram.UpdateMessage, telegram.UpdateCallbackQuery},
		})
		if err != nil {
			fmt.Println("poll failed:", err)
			return
		}
		for _, u := range updates {
			offset = u.UpdateID + 1
			switch {
			case u.Message != nil:
				fmt.Println("message:", u.Message.Text)
			case u.CallbackQuery != nil:
				fmt.Println("button:", u.CallbackQuery.Data)
				_ = bot.AnswerCallbackQuery(ctx, &telegram.AnswerCallbackQueryParams{
					CallbackQueryID: u.CallbackQuery.ID, Text: "Approved",
				})
			}
		}
	}
	fmt.Println("next offset:", offset)
	// Output:
	// message: /start
	// button: approve
	// next offset: 102
}

// ExampleIsPermanent sorts failures: drop permanent ones, wait as long as
// Telegram asks after a rate limit, and retry the rest with a backoff.
func ExampleIsPermanent() {
	srv := fakeBotAPI()
	defer srv.Close()
	bot, err := telegram.New(fromBotFather, telegram.WithBaseURL(srv.URL))
	if err != nil {
		fmt.Println(err)
		return
	}

	for _, chat := range []int64{403, 429} {
		_, err := bot.SendMessage(context.Background(), &telegram.SendMessageParams{ChatID: chat, Text: "hi"})
		if wait, limited := telegram.RetryAfter(err); limited {
			fmt.Println("rate limited, retry in", wait)
			continue
		}
		fmt.Println("permanent:", telegram.IsPermanent(err), "blocked:", errors.Is(err, telegram.ErrForbidden))
	}
	// Output:
	// permanent: true blocked: true
	// rate limited, retry in 3s
}

// ExampleClient_EditMessageText repeats an edit, as a redelivered update
// would. Telegram refuses an edit that changes nothing; treat that as
// success.
func ExampleClient_EditMessageText() {
	srv := fakeBotAPI()
	defer srv.Close()
	bot, err := telegram.New(fromBotFather, telegram.WithBaseURL(srv.URL))
	if err != nil {
		fmt.Println(err)
		return
	}

	_, err = bot.EditMessageText(context.Background(), &telegram.EditMessageTextParams{
		ChatID:      7,
		MessageID:   42,
		Text:        "Deploy approved",
		ReplyMarkup: &telegram.InlineKeyboardMarkup{}, // remove the buttons
	})
	if errors.Is(err, telegram.ErrNotModified) {
		err = nil
	}
	fmt.Println("error:", err)
	// Output: error: <nil>
}

// ExampleClient_Download fetches a file a user sent: GetFile first, then
// Download, which never reveals the token-bearing file URL.
func ExampleClient_Download() {
	srv := fakeBotAPI()
	defer srv.Close()
	bot, err := telegram.New(fromBotFather, telegram.WithBaseURL(srv.URL), telegram.WithMaxDownloadSize(1<<20))
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()

	f, err := bot.GetFile(ctx, "f1") // Document.FileID from a message
	if err != nil {
		fmt.Println("getFile failed:", err)
		return
	}
	var buf bytes.Buffer
	n, err := bot.Download(ctx, f, &buf)
	if err != nil {
		fmt.Println("download failed:", err)
		return
	}
	fmt.Println(n, buf.String())
	// Output: 15 report contents
}

// ExampleCheckSecretToken guards a webhook handler: refuse requests
// without the secret token given to SetWebhook, bound the body, then
// decode the update.
func ExampleCheckSecretToken() {
	const hookSecret = "w3bh00k-s3cr3t" // crypto/rand.Text() in real code
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !telegram.CheckSecretToken(r, hookSecret) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var u telegram.Update
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&u); err != nil {
			http.Error(w, "bad update", http.StatusBadRequest)
			return
		}
		fmt.Println("update", u.UpdateID, "text", u.Message.Text)
	})

	body := `{"update_id":5,"message":{"message_id":1,"date":1,"chat":{"id":7,"type":"private"},"text":"hello"}}`
	for _, secret := range []string{"wrong", hookSecret} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/telegram", strings.NewReader(body))
		req.Header.Set(telegram.SecretTokenHeader, secret)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		fmt.Println("status", rec.Code)
	}
	// Output:
	// status 403
	// update 5 text hello
	// status 200
}
