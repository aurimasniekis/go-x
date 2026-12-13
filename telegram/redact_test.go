package telegram_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/telegram"
)

func TestClientFormattingHidesToken(t *testing.T) {
	t.Parallel()
	token := fakeToken()
	_, secret, _ := strings.Cut(token, ":")
	c := newClient(t, &fakeRT{})
	var nilClient *telegram.Client

	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x"} {
		for _, v := range []any{c, *c0(c), nilClient} {
			out := fmt.Sprintf(verb, v)
			assertNoSecret(t, out, token, secret)
		}
	}
	if out := fmt.Sprint(c); !strings.Contains(out, "123456") || !strings.Contains(out, "api.telegram.org") {
		t.Fatalf("Format output lacks the base URL and bot ID: %q", out)
	}

	for name, newHandler := range map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	} {
		var buf bytes.Buffer
		slog.New(newHandler(&buf)).Info("x", "client", c, "nil", nilClient)
		assertNoSecret(t, buf.String(), token, secret)
		if !strings.Contains(buf.String(), "123456") {
			t.Fatalf("%s log lacks the bot ID: %s", name, buf.String())
		}
	}
}

// c0 dereferences c so a Client value is formatted too.
func c0(c *telegram.Client) *telegram.Client { return c }

func TestSetWebhookParamsFormattingHidesSecrets(t *testing.T) {
	t.Parallel()
	secret := strings.Repeat("Zz9", 12)
	p := telegram.SetWebhookParams{URL: "https://example.com/path-secret-xyz?k=querysecret", SecretToken: secret}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		assertNoSecret(t, fmt.Sprintf(verb, p), secret, "path-secret-xyz", "querysecret")
		assertNoSecret(t, fmt.Sprintf(verb, &p), secret, "path-secret-xyz", "querysecret")
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "p", p)
	assertNoSecret(t, buf.String(), secret, "path-secret-xyz", "querysecret")
}

func TestSetWebhookRedactsURL(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
		return respond(400, `{"ok":false,"error_code":400,"description":"bad url https://example.com/path-secret-xyz?k=querysecret; path /path-secret-xyz"}`), nil
	}}
	err := newClient(t, rt).SetWebhook(t.Context(), &telegram.SetWebhookParams{URL: "https://example.com/path-secret-xyz?k=querysecret"})
	if err == nil {
		t.Fatal("want an error")
	}
	assertNoSecret(t, err.Error(), "path-secret-xyz", "querysecret")
}

func TestCheckSecretTokenNil(t *testing.T) {
	t.Parallel()
	if telegram.CheckSecretToken(nil, "abc") {
		t.Fatal("nil request must not match")
	}
	if telegram.CheckSecretToken(&http.Request{}, "abc") {
		t.Fatal("nil header must not match")
	}
}

func TestShortSecretNotOverRedacted(t *testing.T) {
	t.Parallel()
	rt := &fakeRT{answer: func(*http.Request, []byte) (*http.Response, error) {
		return respond(400, `{"ok":false,"error_code":400,"description":"chat not found: a"}`), nil
	}}
	c, err := telegram.New("42:a", telegram.WithHTTPClient(&http.Client{Transport: rt}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.GetMe(t.Context())
	if err == nil || !strings.Contains(err.Error(), "chat not found: a") {
		t.Fatalf("short secret over-redacted: %v", err)
	}
}
