package bot_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/telegram/bot"
)

func TestDownload(t *testing.T) {
	t.Parallel()
	const limit = 8
	tests := []struct {
		name    string
		file    bot.File
		status  int
		body    string
		length  int64 // ContentLength; -1 unknown
		readErr error
		want    string
		is      error // permanent sentinel the error must match
		check   func(t *testing.T, err error)
		sent    bool
	}{
		{name: "ok", file: bot.File{FilePath: "documents/file_1.txt", FileSize: 5}, status: 200, body: "hello", length: 5, want: "hello", sent: true},
		{name: "exactly the limit", file: bot.File{FilePath: "a/b.bin"}, status: 200, body: "12345678", length: -1, want: "12345678", sent: true},
		{
			name: "no path", file: bot.File{FileID: "x"},
			is: bot.ErrInvalidRequest,
		},
		{
			name: "traversal", file: bot.File{FilePath: "../etc/passwd"},
			is: bot.ErrInvalidRequest,
		},
		{
			name: "absolute", file: bot.File{FilePath: "/var/lib/file"},
			is: bot.ErrInvalidRequest,
		},
		{
			name: "query", file: bot.File{FilePath: "a?b=c"},
			is: bot.ErrInvalidRequest,
		},
		{
			name: "known size too large", file: bot.File{FilePath: "a/b", FileSize: limit + 1},
			is: bot.ErrTooLarge,
		},
		{
			name: "content length too large", file: bot.File{FilePath: "a/b"}, status: 200, body: "123456789", length: 9, sent: true,
			is: bot.ErrTooLarge,
		},
		{
			name: "streamed too large", file: bot.File{FilePath: "a/b"}, status: 200, body: "123456789", length: -1, sent: true,
			want: "12345678",
			is:   bot.ErrTooLarge,
		},
		{
			name: "not found", file: bot.File{FilePath: "a/b"}, status: 404, body: "nope", length: 4, sent: true,
			check: func(t *testing.T, err error) {
				t.Helper()
				e, ok := errors.AsType[*bot.Error](err)
				if !ok || e.Code != 404 || e.Method != "download" || !bot.IsPermanent(err) {
					t.Fatalf("err = %v", err)
				}
			},
		},
		{
			name: "read error", file: bot.File{FilePath: "a/b"}, status: 200, body: "abc", length: -1,
			readErr: errors.New("connection reset reading /file/bot" + fakeToken() + "/a/b"), sent: true, want: "abc",
			check: func(t *testing.T, err error) {
				t.Helper()
				if _, ok := errors.AsType[*bot.TransportError](err); !ok {
					t.Fatalf("err = %T %v; want *TransportError", err, err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
				var body io.Reader = strings.NewReader(tt.body)
				if tt.readErr != nil {
					body = io.MultiReader(body, errReader{tt.readErr})
				}
				return &http.Response{StatusCode: tt.status, Header: http.Header{}, Body: io.NopCloser(body), ContentLength: tt.length}, nil
			}}
			c := newClient(t, rt, bot.WithMaxDownloadSize(limit))
			var buf bytes.Buffer
			n, err := c.Download(t.Context(), tt.file, &buf)
			if tt.is != nil {
				isErr(t, err, tt.is)
				assertNoSecret(t, err.Error())
			}
			if tt.check == nil && tt.is == nil && err != nil {
				t.Fatalf("Download: %v", err)
			}
			if tt.check != nil {
				tt.check(t, err)
				assertNoSecret(t, err.Error())
			}
			if buf.String() != tt.want || n != int64(len(tt.want)) {
				t.Fatalf("wrote %d %q, want %q", n, buf.String(), tt.want)
			}
			reqs := rt.requests()
			if sent := len(reqs) == 1; sent != tt.sent {
				t.Fatalf("sent = %v, want %v", sent, tt.sent)
			}
			if tt.sent && (reqs[0].Method != http.MethodGet || reqs[0].Path != "/file/bot"+fakeToken()+"/"+tt.file.FilePath) {
				t.Fatalf("request = %s %s", reqs[0].Method, reqs[0].Path)
			}
		})
	}
}

func isErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) || !bot.IsPermanent(err) {
		t.Fatalf("err = %v; want permanent %v", err, target)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestDownloadWriteError(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) { return respond(200, "data"), nil }}
	_, err := newClient(t, rt).Download(t.Context(), bot.File{FilePath: "a/b"}, failWriter{})
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v", err)
	}
	if _, ok := errors.AsType[*bot.TransportError](err); ok {
		t.Fatal("a write error is not a transport error")
	}
}

func TestDownloadDefaultLimitAndTransportError(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
		return nil, errors.New("refused")
	}}
	c := newClient(t, rt, bot.WithMaxDownloadSize(0))
	_, err := c.Download(t.Context(), bot.File{FilePath: "a/b", FileSize: bot.MaxDownloadSize + 1}, io.Discard)
	isErr(t, err, bot.ErrTooLarge)
	_, err = c.Download(t.Context(), bot.File{FilePath: "a/b", FileSize: bot.MaxDownloadSize}, io.Discard)
	if _, ok := errors.AsType[*bot.TransportError](err); !ok {
		t.Fatalf("err = %T %v", err, err)
	}
}

func TestCheckSecretToken(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		header []string
		secret string
		want   bool
	}{
		{"match", []string{"s3cret"}, "s3cret", true},
		{"mismatch", []string{"s3cret"}, "other", false},
		{"prefix", []string{"s3c"}, "s3cret", false},
		{"missing", nil, "s3cret", false},
		{"repeated", []string{"s3cret", "s3cret"}, "s3cret", false},
		{"empty secret", []string{""}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hook", http.NoBody)
			for _, v := range tt.header {
				r.Header.Add(bot.SecretTokenHeader, v)
			}
			if got := bot.CheckSecretToken(r, tt.secret); got != tt.want {
				t.Fatalf("CheckSecretToken = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestInlineKeyboardMarkupJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   bot.InlineKeyboardMarkup
		want string
	}{
		{"empty", bot.InlineKeyboardMarkup{}, `{"inline_keyboard":[]}`},
		{
			"buttons",
			bot.InlineKeyboardMarkup{InlineKeyboard: [][]bot.InlineKeyboardButton{{{Text: "A", CallbackData: "a"}}}},
			`{"inline_keyboard":[[{"text":"A","callback_data":"a"}]]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, err := json.Marshal(tt.in)
			if err != nil || string(b) != tt.want {
				t.Fatalf("Marshal = %s, %v; want %s", b, err, tt.want)
			}
			var back bot.InlineKeyboardMarkup
			must(t, json.Unmarshal(b, &back))
		})
	}
}
