package oauth_test

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// Events, errors and their messages must never carry a code, token, handle
// or verifier.
func TestNoSecretsInEventsOrErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	clientID := e.register(t)
	handle, _ := e.srv.Authorize(ctx, testIP, e.params(clientID, testRedirect))
	loc, _ := e.srv.Decide(ctx, handle, "user-1", true, grantPayload{})
	u, _ := url.Parse(loc)
	code := u.Query().Get("code")
	form := codeForm(clientID, code, testRedirect, testVerifier)
	tok, _ := e.srv.Token(ctx, testIP, form, nil)
	_, replay := e.srv.Token(ctx, testIP, form, nil)
	_, bad := e.srv.Token(ctx, testIP, refreshForm(clientID, tok.RefreshToken+"x"), nil)
	_, reuse := e.srv.Token(ctx, testIP, refreshForm(clientID, tok.RefreshToken), nil)

	secrets := []string{handle, code, testVerifier, tok.AccessToken, tok.RefreshToken}
	var text []string
	e.events.mu.Lock()
	for _, ev := range e.events.events {
		text = append(text, fmt.Sprintf("%+v", ev))
	}
	e.events.mu.Unlock()
	for _, oerr := range []error{replay, bad, reuse} {
		if oerr != nil {
			text = append(text, fmt.Sprintf("%v %+v", oerr, oerr))
		}
	}
	if len(text) < 5 {
		t.Fatalf("too few records to check: %d", len(text))
	}
	for _, s := range text {
		for _, secret := range secrets {
			if strings.Contains(s, secret) || strings.Contains(s, secret[len(secret)-12:]) {
				t.Fatalf("a secret leaked into %q", s)
			}
		}
	}
}
