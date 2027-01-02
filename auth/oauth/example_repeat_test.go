package oauth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// A client that lost the response of a refresh sends the same refresh token
// again and is answered with a new pair.
func ExampleWithRefreshRepeat() {
	ctx := context.Background()
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	srv, err := oauth.New[Project](oauth.NewMemoryStore[Project](),
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithStaticClients(oauth.StaticClient{ID: "app", RedirectURIs: []string{"https://app.example.org/cb"}}),
		oauth.WithRefreshRepeat(time.Hour),
		oauth.WithClock(func() time.Time { return now }),
		oauth.WithAudit(func(_ context.Context, e oauth.Event) {
			if e.Type == oauth.EventRefreshRepeated {
				fmt.Println(e.Type, "after", e.Age)
			}
		}),
	)
	if err != nil {
		panic(err)
	}

	handle, oerr := srv.Authorize(ctx, "192.0.2.10", oauth.AuthorizeParams{
		ResponseType: "code", ClientID: "app", RedirectURI: "https://app.example.org/cb",
		CodeChallenge: "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM", CodeChallengeMethod: "S256",
	})
	if oerr != nil {
		panic(oerr)
	}
	redirect, err := srv.Decide(ctx, handle, "user-1", true, Project{})
	if err != nil {
		panic(err)
	}
	u, err := url.Parse(redirect)
	if err != nil {
		panic(err)
	}
	first, oerr := srv.Token(ctx, "192.0.2.10", url.Values{
		"grant_type": {"authorization_code"}, "client_id": {"app"}, "code": {u.Query().Get("code")},
		"redirect_uri": {"https://app.example.org/cb"}, "code_verifier": {"dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"},
	}, nil)
	if oerr != nil {
		panic(oerr)
	}
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {"app"}, "refresh_token": {first.RefreshToken}}

	// The answer to this request never reaches the client.
	if _, oerr := srv.Token(ctx, "192.0.2.10", refresh, nil); oerr != nil {
		panic(oerr)
	}
	now = now.Add(2 * time.Minute)
	again, oerr := srv.Token(ctx, "192.0.2.10", refresh, nil)
	if oerr != nil {
		panic(oerr)
	}
	_, err = srv.Authenticate(ctx, again.AccessToken)
	fmt.Println("new access token accepted:", err == nil)

	// The new pair was used, so the old token is now a reused one.
	now = now.Add(time.Minute)
	_, oerr = srv.Token(ctx, "192.0.2.10", refresh, nil)
	fmt.Println(oerr.Code)
	_, err = srv.Authenticate(ctx, again.AccessToken)
	fmt.Println("grant revoked:", errors.Is(err, oauth.ErrInvalidToken))
	// Output:
	// refresh_repeated after 2m0s
	// new access token accepted: true
	// invalid_grant
	// grant revoked: true
}

// brokenStore cannot read tokens.
type brokenStore struct{ oauth.Store[Project] }

func (brokenStore) TokenByDigest(context.Context, []byte) (oauth.TokenRecord, error) {
	return oauth.TokenRecord{}, errors.New("database is down")
}

// The hook gets the cause that the client of a server_error is not told.
func ExampleWithErrorHook() {
	srv, err := oauth.New[Project](brokenStore{oauth.NewMemoryStore[Project]()},
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithStaticClients(oauth.StaticClient{ID: "app", RedirectURIs: []string{"https://app.example.org/cb"}}),
		oauth.WithErrorHook(func(_ context.Context, op string, err error) {
			fmt.Println(op+":", err)
		}),
	)
	if err != nil {
		panic(err)
	}
	body := url.Values{
		"grant_type": {"refresh_token"}, "client_id": {"app"},
		"refresh_token": {"oauth_rt_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	}.Encode()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/oauth/token", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	fmt.Print(res.Code, " ", res.Body.String())
	// Output:
	// token: oauth: get token: database is down
	// 500 {"error":"server_error","error_description":"internal error"}
}
