package oauth_test

import (
	"net/url"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

func TestRevokeAlreadyRevokedRecordsNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	clientID, tok := e.tokens(t)
	g, err := e.srv.Authenticate(ctx, tok.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.srv.RevokeGrant(ctx, "user-1", g.ID); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	if err := e.srv.RevokeGrant(ctx, "user-1", g.ID); err != nil {
		t.Fatalf("RevokeGrant again: %v", err)
	}
	if oerr := e.srv.Revoke(ctx, testIP, url.Values{"client_id": {clientID}, "token": {tok.RefreshToken}}, nil); oerr != nil {
		t.Fatal(oerr)
	}

	e.events.mu.Lock()
	defer e.events.mu.Unlock()
	var n int
	for _, ev := range e.events.events {
		if ev.Type == oauth.EventRevoked {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("EventRevoked recorded %d times", n)
	}
}
