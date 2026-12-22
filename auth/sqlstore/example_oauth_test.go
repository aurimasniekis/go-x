package sqlstore_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Run an authorization server on the database: clients, grants and tokens
// survive restarts and are shared by every process.
func ExampleOAuth() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "sqlstore-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	if err := sqlstore.InstallOAuth(ctx, db); err != nil {
		fmt.Println(err)
		return
	}

	// Access is the application's grant payload, stored as JSON.
	type Access struct{ Project string }
	srv, err := oauth.New[Access](sqlstore.OAuth[Access](db),
		oauth.WithIssuer("https://app.example.com"), oauth.WithDCR(0))
	if err != nil {
		fmt.Println(err)
		return
	}

	// A client registers, asks for access, and the signed-in user approves.
	const redirect, verifier = "https://client.example/cb", "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	client, oerr := srv.Register(ctx, "192.0.2.1", oauth.Registration{RedirectURIs: []string{redirect}})
	if oerr != nil {
		fmt.Println(oerr)
		return
	}
	sum := sha256.Sum256([]byte(verifier))
	handle, oerr := srv.Authorize(ctx, "192.0.2.1", oauth.AuthorizeParams{
		ResponseType: "code", ClientID: client.ClientID, RedirectURI: redirect,
		CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]), CodeChallengeMethod: "S256",
	})
	if oerr != nil {
		fmt.Println(oerr)
		return
	}
	location, err := srv.Decide(ctx, handle, "alice", true, Access{Project: "website"})
	if err != nil {
		fmt.Println(err)
		return
	}
	u, err := url.Parse(location)
	if err != nil {
		fmt.Println(err)
		return
	}

	// The client exchanges the code, and the API checks the access token.
	tokens, oerr := srv.Token(ctx, "192.0.2.1", url.Values{
		"grant_type": {"authorization_code"}, "client_id": {client.ClientID}, "code": {u.Query().Get("code")},
		"redirect_uri": {redirect}, "code_verifier": {verifier},
	}, nil)
	if oerr != nil {
		fmt.Println(oerr)
		return
	}
	grant, err := srv.Authenticate(ctx, tokens.AccessToken)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(grant.UserID, grant.Scope.Project)

	// Run this periodically to delete expired records.
	fmt.Println("purge:", srv.Purge(ctx))
	// Output:
	// alice website
	// purge: <nil>
}

// Let the server write each change in one transaction, with an audit entry
// that commits or rolls back together with it.
func ExampleOAuth_transaction() {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "sqlstore-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = db.Close() }()
	if err := sqlstore.InstallOAuth(ctx, db); err != nil {
		fmt.Println(err)
		return
	}
	if _, err := db.Write().ExecContext(ctx, `CREATE TABLE audit_events (type TEXT NOT NULL, user_id TEXT NOT NULL)`); err != nil {
		fmt.Println(err)
		return
	}

	type Access struct{ Project string }
	store := sqlstore.OAuth[Access](db)
	srv, err := oauth.New[Access](store,
		oauth.WithIssuer("https://app.example.com"), oauth.WithDCR(0),
		oauth.WithTransactor(func(ctx context.Context, name string, fn func(oauth.TxQuerier) error) error {
			return db.Tx(ctx, name, func(tx *sqlitedb.Tx) error { return fn(tx) })
		}),
		oauth.WithAuditTx(func(ctx context.Context, q oauth.TxQuerier, e oauth.Event) error {
			_, err := q.ExecContext(ctx, `INSERT INTO audit_events (type, user_id) VALUES (?, ?)`, string(e.Type), e.UserID)
			return err
		}))
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, oerr := srv.Register(ctx, "192.0.2.1", oauth.Registration{
		RedirectURIs: []string{"https://client.example/cb"},
	}); oerr != nil {
		fmt.Println(oerr)
		return
	}

	var entries int
	if err := db.Read().QueryRowContext(ctx, `SELECT count(*) FROM audit_events`).Scan(&entries); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("audit entries:", entries)
	// Output:
	// audit entries: 1
}
