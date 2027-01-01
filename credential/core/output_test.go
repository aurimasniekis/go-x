package credential_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	credential "github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/credential/core/credentialtest"
	"github.com/aurimasniekis/go-x/redact"
)

// render writes v every way a program might print it.
func render(w io.Writer, v any) {
	renderVerbs(w, v, "%v", "%+v", "%#v", "%s", "%q", "%x", "%d")
}

func renderVerbs(w io.Writer, v any, verbs ...string) {
	for _, verb := range verbs {
		_, _ = fmt.Fprintf(w, verb+"\n", v)
	}
	slog.New(slog.NewTextHandler(w, nil)).Info("v", "v", v)
	slog.New(slog.NewJSONHandler(w, nil)).Info("v", "v", v)
	_ = json.NewEncoder(w).Encode(v)
}

func assertNoSecret(t *testing.T, out string) {
	t.Helper()
	for _, form := range []string{"s3cr3t", fmt.Sprintf("%x", "s3cr3t")} {
		if i := strings.Index(out, form); i >= 0 {
			t.Fatalf("the secret appears: %q", out[max(0, i-200):min(len(out), i+40)])
		}
	}
}

// secretError is an error that holds the secret the way a careless provider's,
// scheme's or sink's error might.
type secretError struct{ text string }

func (e secretError) Error() string { return "failed with " + e.text }

func TestNoSecretInOutput(t *testing.T) {
	t.Parallel()
	var out, logs bytes.Buffer
	var events audit.MemorySink
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rec := audit.New(audit.Tee(&events, audit.NewSlogSink(logger)), audit.WithLogger(logger))
	observe := func(_ context.Context, o credential.Observation) { render(&out, o) }

	good := binding(credential.Static(secret, credential.WithUsername("u-"+secret)))
	leaky := binding(credential.Func(func(context.Context, string) (credential.Material, error) {
		return credential.Material{}, secretError{secret}
	}))
	leaky.Ref = "leaky-provider"
	badScheme := binding(credential.Static(secret))
	badScheme.Ref = "leaky-scheme"
	badScheme.Scheme = func(_ *http.Request, m credential.Material) error { return secretError{m.Secret.Reveal()} }
	control := binding(credential.Static(secret + "\n"))
	control.Ref = "control-character"
	bindings := []credential.Binding{good, leaky, badScheme, control}
	b := newBroker(t, bindings, credential.WithAudit(rec), credential.WithObserver(observe))

	var errs []error
	for _, c := range []struct{ ref, url string }{
		{"api", "https://api.example.com/p?q=" + secret},
		{"api", "https://user:" + secret + "@evil.example.net/"},
		{"api", "http://api.example.com/"},
		{"api", "https://api.example.com./"},
		{"nope", "https://api.example.com/"},
		{"leaky-provider", "https://api.example.com/"},
		{"leaky-scheme", "https://api.example.com/"},
		{"control-character", "https://api.example.com/"},
	} {
		done, err := b.Attach(t.Context(), "acme", c.ref, newRequest(t, c.url))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		done(http.StatusUnauthorized)
	}

	// A sink that cannot write and quotes what it must not.
	failing := audit.New(audit.SinkFunc(func(context.Context, audit.Event) error { return secretError{secret} }))
	_, err := newBroker(t, bindings, credential.WithAudit(failing)).
		Attach(t.Context(), "acme", "api", newRequest(t, "https://api.example.com/"))
	errs = append(errs, err)

	bad := good
	bad.Hosts = []string{"user:" + secret + "@example.com"}
	_, err = credential.New([]credential.Binding{bad})
	errs = append(errs, err)

	if len(errs) != 9 {
		t.Fatalf("errors = %d, want 9", len(errs))
	}
	for _, err := range errs {
		render(&out, err)
		render(&out, fmt.Errorf("wrapped: %w", err))
		render(&out, err.Error())
	}

	m := material(t, good.Provider)
	path := filepath.Join(t.TempDir(), "token")
	writeFile(t, path, secret)
	file := credential.File(path)
	material(t, file)
	for _, v := range []any{
		m, &m, b, good, &good, bindings, good.Provider, file, credential.Env("HOME"), credentialtest.New(secret),
		struct{ M credential.Material }{m},
		b.Transport("acme", "api", nil),
	} {
		render(&out, v)
	}
	// In an unexported field fmt cannot call Format; redact.Secret then hides
	// the value for these verbs only (a documented limit).
	anonymous := m
	anonymous.Username = "" // not secret, and shown in an unexported field
	renderVerbs(&out, struct{ m credential.Material }{anonymous}, "%v", "%+v", "%#v")
	renderVerbs(&out, struct{ b credential.Binding }{good}, "%v", "%+v", "%#v")
	for _, e := range events.Events() {
		render(&out, e)
	}

	assertNoSecret(t, out.String())
	assertNoSecret(t, logs.String())
	if !strings.Contains(out.String(), redact.Redacted) {
		t.Error("nothing was redacted: the check looked at the wrong output")
	}
}

func TestErrorCauses(t *testing.T) {
	t.Parallel()
	cause := errors.New("reconnect the account")
	b := newBroker(t, []credential.Binding{binding(credential.Func(
		func(context.Context, string) (credential.Material, error) { return credential.Material{}, cause }))})
	_, _, err := attach(t.Context(), t, b)
	if !errors.Is(err, cause) || !errors.Is(err, credential.ErrUnavailable) {
		t.Errorf("error = %v", err)
	}
	if got := err.Error(); got != `credential: credential is unavailable: "api"` {
		t.Errorf("message = %q", got)
	}
}
