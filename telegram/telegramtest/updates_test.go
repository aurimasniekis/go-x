package telegramtest_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
	"github.com/aurimasniekis/go-x/telegram/telegramtest"
)

func textUpdate(text string) telegram.Update {
	return telegram.Update{Message: &telegram.Message{Text: text, Chat: telegram.Chat{ID: 1, Type: "private"}}}
}

func TestGetUpdates(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	ids := []int64{srv.PushUpdate(textUpdate("a")), srv.PushUpdate(textUpdate("b")), srv.PushUpdate(textUpdate("c"))}
	if ids[0] != 1 || ids[1] != 2 || ids[2] != 3 {
		t.Fatalf("update ids = %v, want 1 2 3", ids)
	}
	tests := []struct {
		name   string
		params telegram.GetUpdatesParams
		want   []string
	}{
		{name: "all", params: telegram.GetUpdatesParams{}, want: []string{"a", "b", "c"}},
		{name: "limit", params: telegram.GetUpdatesParams{Limit: 2}, want: []string{"a", "b"}},
		{name: "offset confirms", params: telegram.GetUpdatesParams{Offset: 2}, want: []string{"b", "c"}},
		{name: "offset past the end", params: telegram.GetUpdatesParams{Offset: 4}, want: nil},
	}
	// The cases run in order: each offset confirms updates for the next.
	for _, tt := range tests {
		got, err := c.GetUpdates(t.Context(), tt.params)
		if err != nil {
			t.Fatalf("%s: GetUpdates: %v", tt.name, err)
		}
		var texts []string
		for _, u := range got {
			texts = append(texts, u.Message.Text)
		}
		if strings.Join(texts, ",") != strings.Join(tt.want, ",") {
			t.Errorf("%s: got %v, want %v", tt.name, texts, tt.want)
		}
	}
	if p := srv.Pending(); len(p) != 0 {
		t.Errorf("Pending = %v, want none after confirming", p)
	}
}

func TestGetUpdatesNegativeOffsetAndExplicitID(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	srv.PushUpdate(telegram.Update{UpdateID: 40, Message: &telegram.Message{Text: "x"}})
	if id := srv.PushUpdate(textUpdate("y")); id != 41 {
		t.Fatalf("next id after an explicit one = %d, want 41", id)
	}
	srv.PushUpdate(textUpdate("z"))
	resp := get(t, srv.URL()+"/bot"+srv.Token()+"/getUpdates?offset=-1")
	_ = resp.Body.Close()
	if p := srv.Pending(); len(p) != 1 || p[0].Message.Text != "z" {
		t.Errorf("Pending = %+v, want only the last update", p)
	}
}

func TestGetUpdatesLongPollWakes(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	type result struct {
		updates []telegram.Update
		err     error
	}
	done := make(chan result, 1)
	go func() {
		u, err := c.GetUpdates(t.Context(), telegram.GetUpdatesParams{Timeout: 20 * time.Second})
		done <- result{u, err}
	}()
	// Pushing before the poll starts is fine too: the poll returns at once.
	srv.PushUpdate(textUpdate("late"))
	r := <-done
	if r.err != nil || len(r.updates) != 1 || r.updates[0].Message.Text != "late" {
		t.Fatalf("poll = %+v, want the pushed update", r)
	}
}

func TestGetUpdatesCancelledPoll(t *testing.T) {
	t.Parallel()
	_, c, _ := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.GetUpdates(ctx, telegram.GetUpdatesParams{Timeout: 20 * time.Second}); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetUpdates with a canceled context: %v", err)
	}
}

func TestGetUpdatesBadLimit(t *testing.T) {
	t.Parallel()
	srv, _, _ := setup(t)
	resp := get(t, srv.URL()+"/bot"+srv.Token()+"/getUpdates?limit=101")
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

// webhookReceiver records the requests it gets and answers with status.
type webhookReceiver struct {
	mu     sync.Mutex
	status int
	got    []*http.Request
	bodies []string
}

func (w *webhookReceiver) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	w.mu.Lock()
	w.got = append(w.got, r)
	w.bodies = append(w.bodies, string(b))
	status := w.status
	w.mu.Unlock()
	rw.WriteHeader(status)
}

func TestWebhookDelivery(t *testing.T) {
	t.Parallel()
	rcv := &webhookReceiver{status: http.StatusOK}
	target := httptest.NewServer(rcv)
	t.Cleanup(target.Close)
	srv, c, clk := setup(t, telegramtest.WithWebhookTarget(target.URL))
	const secret = "s3cret_token-1"
	if err := c.SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "https://bot.example.com/hook", SecretToken: secret, MaxConnections: 7}); err != nil {
		t.Fatalf("SetWebhook: %v", err)
	}
	if got := srv.WebhookSecret(); got != secret {
		t.Fatalf("WebhookSecret = %q", got)
	}
	status, err := srv.Deliver(t.Context(), textUpdate("hi"))
	if err != nil || status != http.StatusOK {
		t.Fatalf("Deliver = %d, %v", status, err)
	}
	if len(rcv.got) != 1 {
		t.Fatalf("receiver got %d requests, want 1", len(rcv.got))
	}
	r := rcv.got[0]
	if !telegram.CheckSecretToken(r, secret) {
		t.Error("the delivery lacks the registered secret token")
	}
	if !strings.Contains(rcv.bodies[0], `"update_id":1`) || !strings.Contains(rcv.bodies[0], `"text":"hi"`) {
		t.Errorf("body = %s", rcv.bodies[0])
	}
	info, err := c.GetWebhookInfo(t.Context())
	if err != nil || info.MaxConnections != 7 || info.URL != "https://bot.example.com/hook" || info.LastErrorMessage != "" {
		t.Fatalf("GetWebhookInfo = %+v, %v", info, err)
	}

	// A failing handler is recorded as the webhook's last error.
	rcv.mu.Lock()
	rcv.status = http.StatusInternalServerError
	rcv.mu.Unlock()
	clk.Advance(time.Minute)
	if status, err := srv.Deliver(t.Context(), textUpdate("again")); err != nil || status != http.StatusInternalServerError {
		t.Fatalf("Deliver = %d, %v", status, err)
	}
	info, _ = c.GetWebhookInfo(t.Context())
	if !strings.Contains(info.LastErrorMessage, "500") || info.LastErrorDate != clk.Now().Unix() {
		t.Errorf("last error = %q at %d, want a 500 at the fake time", info.LastErrorMessage, info.LastErrorDate)
	}

	// DeliverRaw lets a test send a wrong secret or a broken body.
	if _, err := srv.DeliverRaw(t.Context(), "", []byte("{")); err != nil {
		t.Fatalf("DeliverRaw: %v", err)
	}
	if telegram.CheckSecretToken(rcv.got[len(rcv.got)-1], secret) {
		t.Error("a delivery without a secret passed the check")
	}
}

func TestWebhookConflictsWithGetUpdates(t *testing.T) {
	t.Parallel()
	_, c, _ := setup(t)
	if err := c.SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "https://bot.example.com/hook"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetUpdates(t.Context(), telegram.GetUpdatesParams{}); !errors.Is(err, telegram.ErrConflict) {
		t.Fatalf("GetUpdates with a webhook: %v, want ErrConflict", err)
	}
	if err := c.DeleteWebhook(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetUpdates(t.Context(), telegram.GetUpdatesParams{}); err != nil {
		t.Fatalf("GetUpdates after deleting the webhook: %v", err)
	}
}

func TestDeliverErrors(t *testing.T) {
	t.Parallel()
	t.Run("no webhook", func(t *testing.T) {
		t.Parallel()
		srv, _, _ := setup(t)
		if _, err := srv.Deliver(t.Context(), textUpdate("x")); !errors.Is(err, telegramtest.ErrNoWebhook) {
			t.Fatalf("Deliver = %v, want ErrNoWebhook", err)
		}
	})
	t.Run("unreachable target", func(t *testing.T) {
		t.Parallel()
		dead := httptest.NewServer(http.NotFoundHandler())
		url := dead.URL
		dead.Close()
		srv, c, _ := setup(t, telegramtest.WithWebhookTarget(url))
		if err := c.SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "https://bot.example.com/h"}); err != nil {
			t.Fatal(err)
		}
		if status, err := srv.Deliver(t.Context(), textUpdate("x")); err == nil || status != 0 {
			t.Fatalf("Deliver = %d, %v, want a transport error", status, err)
		}
		if info, _ := c.GetWebhookInfo(t.Context()); info.LastErrorMessage == "" {
			t.Error("the failed delivery was not recorded")
		}
	})
	t.Run("bad target", func(t *testing.T) {
		t.Parallel()
		srv, _, _ := setup(t, telegramtest.WithWebhookTarget("http://[::1"))
		if _, err := srv.Deliver(t.Context(), textUpdate("x")); err == nil {
			t.Fatal("Deliver to a malformed URL succeeded")
		}
	})
}

func TestSetWebhookValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		url  string
		want string
	}{
		{name: "port", url: "https://bot.example.com:9000/h", want: "ports 80, 88, 443 or 8443"},
		{name: "plain http", url: "http://bot.example.com/h", want: "HTTPS"},
		{name: "ports ok", url: "https://bot.example.com:8443/h"},
		{name: "empty url clears", url: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv, _, _ := setup(t)
			// The client refuses a non-https URL itself, so go to the wire.
			resp := post(t, srv.URL()+"/bot"+srv.Token()+"/setWebhook", "application/json", []byte(`{"url":"`+tt.url+`"}`))
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if tt.want == "" {
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status = %d: %s", resp.StatusCode, b)
				}
				return
			}
			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(b), tt.want) {
				t.Fatalf("status = %d: %s, want 400 with %q", resp.StatusCode, b, tt.want)
			}
		})
	}
}

func TestDeletePendingUpdates(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	srv.PushUpdate(textUpdate("a"))
	if err := c.SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "https://bot.example.com/h", DropPendingUpdates: true}); err != nil {
		t.Fatal(err)
	}
	if p := srv.Pending(); len(p) != 0 {
		t.Fatalf("Pending = %v, want none after drop_pending_updates", p)
	}
	srv.PushUpdate(textUpdate("b"))
	info, _ := c.GetWebhookInfo(t.Context())
	if info.PendingUpdateCount != 1 {
		t.Errorf("PendingUpdateCount = %d, want 1", info.PendingUpdateCount)
	}
	if err := c.DeleteWebhook(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if p := srv.Pending(); len(p) != 0 {
		t.Fatalf("Pending = %v, want none after deleteWebhook with drop", p)
	}
}

func TestCallbackQueryAnswer(t *testing.T) {
	t.Parallel()
	srv, c, _ := setup(t)
	srv.PushUpdate(telegram.Update{CallbackQuery: &telegram.CallbackQuery{ID: "cb1", Data: "x"}})
	tests := []struct {
		name    string
		id      string
		text    string
		wantErr bool
	}{
		{name: "unknown", id: "nope", wantErr: true},
		{name: "text too long", id: "cb1", text: strings.Repeat("t", telegramtest.MaxCallbackAnswer+1), wantErr: true},
		{name: "answer", id: "cb1", text: "done"},
		{name: "answered twice", id: "cb1", wantErr: true},
	}
	for _, tt := range tests {
		err := c.AnswerCallbackQuery(t.Context(), &telegram.AnswerCallbackQueryParams{CallbackQueryID: tt.id, Text: tt.text})
		if (err != nil) != tt.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", tt.name, err, tt.wantErr)
		}
	}
	if a := srv.CallbackAnswers(); len(a) != 1 || a[0].Text != "done" {
		t.Errorf("CallbackAnswers = %+v, want the accepted answer", a)
	}
}
