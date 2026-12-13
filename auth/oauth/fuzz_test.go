package oauth_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

func FuzzRegistrationJSON(f *testing.F) {
	for _, s := range []string{
		`{"redirect_uris":["https://app.example.org/callback"]}`,
		`{"client_name":"x","redirect_uris":["http://127.0.0.1/cb","myapp://cb"],"grant_types":["authorization_code"]}`,
		`{"redirect_uris":["javascript:alert(1)"]}`,
		`{"redirect_uris":null}`, `[]`, `{`, ``, `{"client_name":"\\u202e"}`,
	} {
		f.Add(s)
	}
	e := newEnv(f)
	h := e.srv.Handler()
	f.Fuzz(func(t *testing.T, body string) {
		w := do(h, "POST", "/oauth/register", "application/json", body)
		switch w.Code {
		case http.StatusCreated, http.StatusBadRequest, http.StatusTooManyRequests:
		default:
			t.Fatalf("status %d for %q", w.Code, body)
		}
	})
}

func FuzzAuthorizeRedirectURI(f *testing.F) {
	for _, s := range []string{testRedirect, "http://127.0.0.1:8080/cb", "javascript:x", "https://app.example.org/cb#x", "", "//x", "http://localhost:99999999/cb"} {
		f.Add(s)
	}
	e := newEnv(f)
	clientID := e.register(f)
	f.Fuzz(func(t *testing.T, redirect string) {
		handle, oerr := e.srv.Authorize(t.Context(), testIP, e.params(clientID, redirect))
		if (handle == "") == (oerr == nil) {
			t.Fatalf("handle %q with error %v", handle, oerr)
		}
		if oerr != nil && oerr.RedirectURL() != "" && redirect != testRedirect {
			t.Fatalf("error redirected to an unregistered URI: %q", oerr.RedirectURL())
		}
		if handle != "" && redirect != testRedirect {
			u, err := url.Parse(redirect)
			if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Path != "/cb" || u.RawQuery != "" {
				t.Fatalf("accepted redirect %q", redirect)
			}
		}
	})
}

func FuzzTokenForm(f *testing.F) {
	f.Add("authorization_code", "code", "verifier", testRedirect, "client")
	f.Add("refresh_token", "", "", "", "client")
	f.Add("", "", "", "", "")
	e := newEnv(f)
	f.Fuzz(func(t *testing.T, grantType, code, verifier, redirect, clientID string) {
		form := url.Values{
			"grant_type": {grantType}, "code": {code}, "code_verifier": {verifier}, "redirect_uri": {redirect},
			"client_id": {clientID}, "refresh_token": {code},
		}
		resp, oerr := e.srv.Token(t.Context(), testIP, form, nil)
		if oerr == nil || resp != nil {
			t.Fatalf("a made-up request was accepted: %+v", resp)
		}
		if oerr.Status < 400 || oerr.Status > 500 || oerr.Code == "" {
			t.Fatalf("malformed error %+v", oerr)
		}
	})
}

func FuzzAuthenticate(f *testing.F) {
	f.Add("oauth_at_" + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	f.Add("")
	f.Add("Bearer x")
	e := newEnv(f)
	f.Fuzz(func(t *testing.T, raw string) {
		if _, err := e.srv.Authenticate(t.Context(), raw); err != oauth.ErrInvalidToken { //nolint:errorlint // the contract is the unwrapped sentinel
			t.Fatalf("err = %v, want ErrInvalidToken", err)
		}
	})
}
