package bottest_test

import (
	"bytes"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram/bot"
	"github.com/aurimasniekis/go-x/telegram/bot/bottest"
)

// fakeClock is a settable clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0).UTC()} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// setup starts a fake with a fake clock and a client for it.
func setup(t *testing.T, opts ...bottest.Option) (*bottest.Server, *bot.Client, *fakeClock) {
	t.Helper()
	clk := newClock()
	opts = append([]bottest.Option{bottest.WithClock(clk.Now)}, opts...)
	srv := bottest.New(t, opts...)
	c, err := bot.New(srv.Token(), bot.WithBaseURL(srv.URL()))
	if err != nil {
		t.Fatalf("bot.New: %v", err)
	}
	return srv, c, clk
}

func send(t *testing.T, c *bot.Client, chat int64, text string) (bot.Message, error) {
	t.Helper()
	return c.SendMessage(t.Context(), &bot.SendMessageParams{ChatID: chat, Text: text})
}

func kb(b ...bot.InlineKeyboardButton) *bot.InlineKeyboardMarkup {
	return &bot.InlineKeyboardMarkup{InlineKeyboard: [][]bot.InlineKeyboardButton{b}}
}

// get sends a GET request and returns the response, which the caller closes.
func get(t *testing.T, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// post sends a POST request and returns the response, which the caller closes.
func post(t *testing.T, url, contentType string, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}
