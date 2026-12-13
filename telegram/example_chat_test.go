package telegram_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/aurimasniekis/go-x/telegram"
)

// fakeChatAPI answers the upload, forum and chat methods the examples use.
func fakeChatAPI() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "sendDocument":
			f, h, err := r.FormFile("document")
			if err != nil {
				_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"no document"}`)
				return
			}
			defer func() { _ = f.Close() }()
			n, _ := io.Copy(io.Discard, f)
			out, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{
				"message_id": 9, "date": 1700000000, "chat": map[string]any{"id": 7, "type": "private"},
				"document": map[string]any{"file_id": "d1", "file_unique_id": "u", "file_name": h.Filename, "file_size": n},
			}})
			_, _ = w.Write(out)
		case "createForumTopic":
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_thread_id":77,"name":"Deploys","icon_color":7322096}}`)
		case "sendMessage":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: message thread not found"}`)
		default:
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
}

// ExampleClient_SendDocument uploads a file from memory. UploadFile streams
// the reader as a multipart part; FileRef would send a file_id or URL
// instead.
func ExampleClient_SendDocument() {
	srv := fakeChatAPI()
	defer srv.Close()
	bot, err := telegram.New(fromBotFather, telegram.WithBaseURL(srv.URL))
	if err != nil {
		fmt.Println(err)
		return
	}
	msg, err := bot.SendDocument(context.Background(), &telegram.SendDocumentParams{
		ChatID:   7,
		Document: telegram.UploadFile("report.txt", strings.NewReader("report contents")),
		Caption:  "Weekly report",
	})
	if err != nil {
		fmt.Println("upload failed:", err)
		return
	}
	fmt.Println(msg.Document.FileName, msg.Document.FileSize)
	// Output: report.txt 15
}

// ExampleClient_CreateForumTopic creates a topic and posts into it. When
// the topic is deleted later, IsTopicGone tells the failure apart from
// other errors.
func ExampleClient_CreateForumTopic() {
	srv := fakeChatAPI()
	defer srv.Close()
	bot, err := telegram.New(fromBotFather, telegram.WithBaseURL(srv.URL))
	if err != nil {
		fmt.Println(err)
		return
	}
	ctx := context.Background()
	topic, err := bot.CreateForumTopic(ctx, &telegram.CreateForumTopicParams{ChatID: -1001, Name: "Deploys"})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("topic", topic.MessageThreadID, topic.Name)

	// The fake server says the topic is gone, as Telegram does after a
	// deletion.
	_, err = bot.SendMessage(ctx, &telegram.SendMessageParams{ChatID: -1001, MessageThreadID: topic.MessageThreadID, Text: "hi"})
	fmt.Println("gone:", telegram.IsTopicGone(err))
	// Output:
	// topic 77 Deploys
	// gone: true
}

// ExampleForceReply asks the user for a reply: the client opens the reply
// interface for the message. A ForceReply and an inline keyboard are both
// a ReplyMarkup.
func ExampleForceReply() {
	srv := fakeChatAPI()
	defer srv.Close()
	bot, err := telegram.New(fromBotFather, telegram.WithBaseURL(srv.URL))
	if err != nil {
		fmt.Println(err)
		return
	}
	var markup telegram.ReplyMarkup = &telegram.ForceReply{InputFieldPlaceholder: "Reason"}
	_, err = bot.SendMessage(context.Background(), &telegram.SendMessageParams{ChatID: 7, Text: "Why deny?", ReplyMarkup: markup})
	fmt.Println(telegram.IsTopicGone(err)) // the fake answers every sendMessage with a topic error
	// Output: true
}

// ExampleClient_DeleteMessage deletes a message the bot sent.
func ExampleClient_DeleteMessage() {
	srv := fakeChatAPI()
	defer srv.Close()
	bot, err := telegram.New(fromBotFather, telegram.WithBaseURL(srv.URL))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(bot.DeleteMessage(context.Background(), 7, 42))
	// Output: <nil>
}
