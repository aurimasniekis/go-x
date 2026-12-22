package oauthclient_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"

	"golang.org/x/oauth2"

	"github.com/aurimasniekis/go-x/auth/oauthclient"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// exampleProvider stands in for the external service: a token endpoint that
// issues one-time refresh tokens, and one API.
type exampleProvider struct {
	*httptest.Server

	issued  int
	revoked bool // the user removed the app's access at the provider
}

func newExampleProvider() *exampleProvider {
	p := &exampleProvider{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if p.revoked {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "{\"error\":\"invalid_grant\"}")
			return
		}
		p.issued++
		_, _ = fmt.Fprintf(w, "{\"access_token\":\"at-%d\",\"refresh_token\":\"rt-%d\",\"expires_in\":3600}", p.issued, p.issued)
	})
	mux.HandleFunc("GET /me", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "called with "+r.Header.Get("Authorization")) //nolint:gosec // a test server echoing its input
	})
	p.Server = httptest.NewServer(mux)
	return p
}

func (p *exampleProvider) config() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     "my-app",
		ClientSecret: "from-configuration",
		RedirectURL:  "https://app.example.com/oauth/callback",
		Scopes:       []string{"profile.read"},
		Endpoint:     oauth2.Endpoint{AuthURL: p.URL + "/authorize", TokenURL: p.URL + "/token"},
	}
}

// redirect plays the user agreeing at the provider: it returns the query the
// provider would send to the callback.
func redirect(authURL string) url.Values {
	u, err := url.Parse(authURL)
	if err != nil {
		panic(err) // the URL comes from Connect
	}
	return url.Values{"code": {"one-time-code"}, "state": {u.Query().Get("state")}}
}

// exampleSealer seals tokens with a keyring. An application loads its
// key-encryption key from a file or secret store and keeps the data keys in
// its database (see the sqlkeystore module).
func exampleSealer() keyring.Sealer {
	kek, err := keyring.NewLocalWrapper(bytes.Repeat([]byte{7}, keyring.KEKSize))
	if err != nil {
		panic(err) // fixed inputs: cannot happen
	}
	kr, err := keyring.Load(context.Background(), keyring.NewMemoryStore(), kek, []keyring.Purpose{"oauth"})
	if err != nil {
		panic(err) // fixed inputs: cannot happen
	}
	return kr.Sealer("oauth")
}

// Connect a user's account, then use it: tokens are refreshed as needed, and
// a revoked grant asks for a new connection.
func Example() {
	ctx := context.Background()
	provider := newExampleProvider()
	defer provider.Close()

	m, err := oauthclient.New(provider.config(), oauthclient.NewMemoryStore(), exampleSealer())
	if err != nil {
		fmt.Println(err)
		return
	}

	// In the "connect" handler: send the signed-in user to the provider.
	authURL, err := m.Connect(ctx, "user-42")
	if err != nil {
		fmt.Println(err)
		return
	}
	// In the callback handler, with r.URL.Query() and the same user.
	account, err := m.Callback(ctx, "user-42", redirect(authURL))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(account.State, account.Scopes)

	tok, err := m.Token(ctx, "user-42")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(tok.AccessToken)

	// The API rejected the token early and the user has revoked the app.
	provider.revoked = true
	_, err = m.Refresh(ctx, "user-42", tok.AccessToken)
	fmt.Println(errors.Is(err, oauthclient.ErrReauthRequired))

	// No further refresh is attempted until the user connects again.
	_, err = m.Token(ctx, "user-42")
	fmt.Println(err)
	// Output:
	// connected [profile.read]
	// at-1
	// true
	// oauthclient: account must be connected again
}

// Call the provider's API as a user with an http.Client that sets the
// Authorization header.
func ExampleManager_Client() {
	ctx := context.Background()
	provider := newExampleProvider()
	defer provider.Close()
	m, err := oauthclient.New(provider.config(), oauthclient.NewMemoryStore(), exampleSealer())
	if err != nil {
		fmt.Println(err)
		return
	}
	authURL, err := m.Connect(ctx, "user-42")
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := m.Callback(ctx, "user-42", redirect(authURL)); err != nil {
		fmt.Println(err)
		return
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, provider.URL+"/me", nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	resp, err := m.Client("user-42").Do(req)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	fmt.Println(string(body))

	// Disconnecting deletes the account (and revokes the token when the
	// manager has WithRevocationURL).
	if err := m.Disconnect(ctx, "user-42"); err != nil {
		fmt.Println(err)
		return
	}
	_, err = m.Account(ctx, "user-42")
	fmt.Println(errors.Is(err, oauthclient.ErrNotConnected))
	// Output:
	// called with Bearer at-1
	// true
}

// Keep accounts in SQLite. The application registers a driver (here
// modernc.org/sqlite) and opens the database with sqlitedb.
func ExampleNewSQLiteStore() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "oauthclient")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()

	if err := oauthclient.Install(ctx, db); err != nil {
		fmt.Println(err)
		return
	}
	store, err := oauthclient.NewSQLiteStore(db)
	if err != nil {
		fmt.Println(err)
		return
	}
	provider := newExampleProvider()
	defer provider.Close()
	m, err := oauthclient.New(provider.config(), store, exampleSealer(), oauthclient.WithProvider("calendar"))
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = m.Token(ctx, "user-42")
	fmt.Println(errors.Is(err, oauthclient.ErrNotConnected))
	// Output: true
}
