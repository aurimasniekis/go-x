package telegram_test

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/telegram"
)

// FuzzAnswer feeds arbitrary answers to the client: it must not panic,
// must return nil or an *Error, and must never put the token in an error.
// "@T" and "@S" in the body stand for the token and its secret part.
func FuzzAnswer(f *testing.F) {
	f.Add(200, `{"ok":true,"result":{"id":1}}`)
	f.Add(400, `{"ok":false,"error_code":400,"description":"bad @T and @S"}`)
	f.Add(429, `{"ok":false,"error_code":429,"parameters":{"retry_after":5}}`)
	f.Add(200, `{"ok":true,"result":"@T"}`)
	f.Add(502, "<html>@T</html>")
	f.Add(400, "{\"ok\":false,\"description\":\"@S@T\x00\xff\"}")
	f.Fuzz(func(t *testing.T, status int, body string) {
		if status < 100 || status > 999 {
			return
		}
		body = strings.ReplaceAll(strings.ReplaceAll(body, "@T", fakeToken()), "@S", fakeSecret())
		rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) { return respond(status, body), nil }}
		c := newClient(t, rt)
		_, err := c.GetMe(t.Context())
		if err == nil {
			return
		}
		if _, ok := errors.AsType[*telegram.Error](err); !ok {
			t.Fatalf("err = %T %v; want *Error", err, err)
		}
		assertNoSecret(t, err.Error())
	})
}

// FuzzNew checks that every token and base URL New accepts yields request
// URLs whose path the token cannot change.
func FuzzNew(f *testing.F) {
	f.Add(fakeToken(), "")
	f.Add("1:a/b", "https://example.com")
	f.Add("1:a", "http://127.0.0.1:1/x/")
	f.Add("1:a", "https://example.com/%2e%2e/")
	f.Add("99999999999999999999:a", "http://[::1]")
	f.Fuzz(func(t *testing.T, token, base string) {
		var got *url.URL
		rt := &fakeRT{answer: func(r *http.Request, _ []byte) (*http.Response, error) {
			got = r.URL
			return respond(200, `{"ok":true,"result":{}}`), nil
		}}
		opts := []telegram.Option{telegram.WithHTTPClient(&http.Client{Transport: rt})}
		if base != "" {
			opts = append(opts, telegram.WithBaseURL(base))
		}
		c, err := telegram.New(token, opts...)
		if err != nil {
			if len(token) > 3 && strings.Contains(err.Error(), token) {
				t.Fatalf("error contains the token: %v", err)
			}
			return
		}
		if strings.Count(token, ":") != 1 || strings.ContainsAny(token, "/?#%. ") || c.BotID() <= 0 {
			t.Fatalf("accepted token %q", token)
		}
		if _, err := c.GetMe(t.Context()); err != nil {
			t.Fatalf("GetMe: %v", err)
		}
		if got.User != nil || got.RawQuery != "" || got.Fragment != "" {
			t.Fatalf("request URL %v", got)
		}
		if got.Scheme != "https" && got.Scheme != "http" {
			t.Fatalf("request URL %v", got)
		}
		if !strings.HasSuffix(got.Path, "/bot"+token+"/getMe") {
			t.Fatalf("request path %q", got.Path)
		}
	})
}

// FuzzDownloadPath checks that Download fetches only clean relative paths
// under /file/bot<token>/.
func FuzzDownloadPath(f *testing.F) {
	f.Add("documents/file_1.pdf")
	f.Add("../x")
	f.Add("a//b")
	f.Add("a/./b")
	f.Add("a%2f..")
	f.Add("photos/file_0.jpg?x")
	f.Fuzz(func(t *testing.T, p string) {
		var got string
		rt := &fakeRT{answer: func(r *http.Request, _ []byte) (*http.Response, error) {
			got = r.URL.EscapedPath()
			return respond(200, "x"), nil
		}}
		_, err := newClient(t, rt).Download(t.Context(), telegram.File{FilePath: p}, io.Discard)
		if errors.Is(err, telegram.ErrInvalidRequest) {
			if got != "" {
				t.Fatal("refused path was requested")
			}
			return
		}
		if err != nil {
			t.Fatalf("Download: %v", err)
		}
		want := "/file/bot" + fakeToken() + "/" + p
		if got != want || path.Clean(want) != want {
			t.Fatalf("requested %q for %q", got, p)
		}
	})
}

func BenchmarkSendMessage(b *testing.B) {
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
		return respond(200, `{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":1,"type":"private"},"text":"hi"}}`), nil
	}}
	c := newClient(b, rt)
	p := &telegram.SendMessageParams{ChatID: 1, Text: "hi"}
	for b.Loop() {
		if _, err := c.SendMessage(b.Context(), p); err != nil {
			b.Fatal(err)
		}
		rt.reset()
	}
}

func BenchmarkErrorAnswer(b *testing.B) {
	body := `{"ok":false,"error_code":400,"description":"Bad Request: ` + strings.Repeat("x", 200) + fakeToken() + `"}`
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) { return respond(400, body), nil }}
	c := newClient(b, rt)
	for b.Loop() {
		if _, err := c.GetMe(b.Context()); err == nil {
			b.Fatal("want an error")
		}
		rt.reset()
	}
}
