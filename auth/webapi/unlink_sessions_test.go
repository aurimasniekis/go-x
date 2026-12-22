package webapi_test

import (
	"net/http"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// newCorpEnv is an API with the provider "idp" of newSSOEnv and, when id is
// not empty, a second provider id served by corp. With prev it keeps prev's
// users and sessions: the same service after a change of settings.
func newCorpEnv(t *testing.T, prev *ssoEnv, idp, corp *oidctest.IDP, id string) *ssoEnv {
	t.Helper()
	var extra []webapi.Option
	if id != "" {
		client := oidc.NewClient(oidc.NewMemoryStore(), oidc.WithNetPolicy(corp.NetPolicy()))
		extra = append(extra, webapi.WithOIDC(client, webapi.SSOProvider{Provider: corp.Provider(id)}))
	}
	return newSSOEnvWith(t, idp, nil, func(e *env) {
		if prev != nil {
			e.users, e.sessions = prev.users, prev.sessions
		}
	}, extra...)
}

func TestUnlinkEndsSessionsAfterTheProviderChanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, newID string }{
		{"renamed", "b"},
		{"removed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			idp, corp := newIDP(t), newIDP(t)
			before := newCorpEnv(t, nil, idp, corp, "a")
			alice := before.addUser("alice", "member")
			c := before.newClient()
			c.login("alice")
			viaCorp := &ssoEnv{env: before.env, idp: corp}
			start := c.postEmpty("/auth/sso/a/link")
			c.wantStatus(start, http.StatusOK, "")
			c.get(corp.Authorize(t.Context(), start.str("url")).RequestURI())
			ids := before.identityIDs(c)
			if len(ids) != 1 {
				t.Fatalf("identities: %v", ids)
			}
			if r := viaCorp.flow(before.newClient(), "/auth/sso/a/start"); r.Header.Get("Location") != "/" {
				t.Fatalf("SSO sign-in: %q", r.Header.Get("Location"))
			}

			after := newCorpEnv(t, before, idp, corp, tc.newID)
			c2 := after.newClient()
			c2.login("alice")
			c2.wantStatus(c2.delete("/auth/identities/"+ids[0]), http.StatusNoContent, "")

			list, err := before.sessions.List(t.Context(), alice.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range list {
				if s.Method == "oidc" {
					t.Errorf("SSO session still signed in: provider %q", s.Provider)
				}
			}
			if len(list) != 2 {
				t.Errorf("%d sessions left, want the two password ones", len(list))
			}
		})
	}
}

// Which sessions unlinking the identity of the provider "idp" ends, by what
// each session holds.
func TestUnlinkSessionsByWhatTheyRecord(t *testing.T) {
	t.Parallel()
	idp, corp := newIDP(t), newIDP(t)
	se := newCorpEnv(t, nil, idp, corp, "corp")
	alice := se.addUser("alice", "member")
	c := se.newClient()
	c.login("alice")
	se.linkFlow(c, "")
	ids := se.identityIDs(c)
	if len(ids) != 1 {
		t.Fatalf("identities: %v", ids)
	}

	// issuer is the recorded one; empty stands for a session of an earlier
	// version, which recorded none.
	cases := []struct {
		name, provider, issuer string
		ends                   bool
	}{
		{"0.2.x, the identity's issuer URL", idp.Issuer(), "", true},
		{"0.2.x, another issuer URL", corp.Issuer(), "", false},
		{"0.2.x, another issuer URL, not configured", "https://gone.example", "", false},
		{"0.3.x, the identity's provider", "idp", "", true},
		{"0.3.x, another provider", "corp", "", false},
		{"0.3.x, a provider not configured any more", "gone", "", true},
		{"recorded issuer, ID now used by another", "corp", idp.Issuer(), true},
		{"recorded other issuer under the same ID", "idp", corp.Issuer(), false},
		{"recorded other issuer, provider gone", "gone", corp.Issuer(), false},
	}
	sessions := make([]string, len(cases))
	for i, tc := range cases {
		in := session.CreateInput{UserID: alice.ID, Method: "oidc", Provider: tc.provider}
		if tc.issuer != "" {
			in.Data = map[string]string{"webapi.oidc_issuer": tc.issuer}
		}
		_, s, err := se.sessions.Create(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		sessions[i] = s.ID
	}

	c.wantStatus(c.delete("/auth/identities/"+ids[0]), http.StatusNoContent, "")
	list, err := se.sessions.List(t.Context(), alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]bool{}
	for _, s := range list {
		live[s.ID] = true
	}
	for i, tc := range cases {
		if live[sessions[i]] == tc.ends {
			t.Errorf("%s: ended = %t, want %t", tc.name, !live[sessions[i]], tc.ends)
		}
	}
}
