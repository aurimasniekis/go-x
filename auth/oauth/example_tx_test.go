package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

const exampleRedirect = "https://client.example.org/callback"

// exampleHandle registers a client and starts an authorization.
func exampleHandle(ctx context.Context, srv *oauth.Server[Project]) (clientID, verifier, handle string) {
	reg, oerr := srv.Register(ctx, "192.0.2.10", oauth.Registration{RedirectURIs: []string{exampleRedirect}})
	if oerr != nil {
		panic(oerr)
	}
	verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	handle, oerr = srv.Authorize(ctx, "192.0.2.10", oauth.AuthorizeParams{
		ResponseType: "code", ClientID: reg.ClientID, RedirectURI: exampleRedirect,
		CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]), CodeChallengeMethod: "S256",
	})
	if oerr != nil {
		panic(oerr)
	}
	return reg.ClientID, verifier, handle
}

// The server opens a transaction for each change, also for Handler, and
// writes the audit entry in it. With sqlitedb the function is
// db.Tx(ctx, name, func(tx *sqlitedb.Tx) error { return fn(tx) }); the memory
// store used here needs no real transaction.
func ExampleWithTransactor() {
	ctx := context.Background()
	run := func(ctx context.Context, name string, fn func(oauth.TxQuerier) error) error {
		var committed []func()
		q := oauth.NewTxQuerier(nil, func(f func()) { committed = append(committed, f) })
		fmt.Println("begin", name)
		if err := fn(q); err != nil {
			return err // roll back
		}
		fmt.Println("commit")
		for _, f := range committed {
			f()
		}
		return nil
	}
	srv, err := oauth.New[Project](oauth.NewMemoryStore[Project](),
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithDCR(0),
		oauth.WithTransactor(run),
		oauth.WithAuditTx(func(_ context.Context, _ oauth.TxQuerier, e oauth.Event) error {
			fmt.Println("audit entry:", e.Type) // INSERT through q here
			return nil
		}),
	)
	if err != nil {
		panic(err)
	}
	_, _, handle := exampleHandle(ctx, srv)
	if _, err := srv.Decide(ctx, handle, "user-42", true, Project{Name: "demo"}); err != nil {
		panic(err)
	}
	// Output:
	// begin oauth.register
	// audit entry: client_registered
	// commit
	// begin oauth.decide
	// audit entry: approved
	// commit
}

// The Tx methods write in a transaction of the application's own. Client
// authentication and rate limits (PrepareToken, PrepareRevoke) stay outside
// it. A refusal is a result, not an error: commit it, because it may carry the
// revocation of a reused token.
func ExampleServer_TokenTx() {
	ctx := context.Background()
	srv, err := oauth.New[Project](oauth.NewMemoryStore[Project](),
		oauth.WithIssuer("https://auth.example.com"), oauth.WithDCR(0))
	if err != nil {
		panic(err)
	}
	clientID, verifier, handle := exampleHandle(ctx, srv)

	// Stands for your transaction, such as a *sqlitedb.Tx.
	tx := oauth.NewTxQuerier(nil, nil)

	decided, err := srv.DecideTx(ctx, tx, handle, oauth.Decision[Project]{UserID: "user-42", Approve: true})
	if err != nil {
		panic(err) // roll back
	}
	u, _ := url.Parse(decided.RedirectURL) // holds the code: do not log it

	exchange := func(form url.Values) oauth.TokenResult {
		req, oerr := srv.PrepareToken(ctx, "192.0.2.10", form, nil) // before the transaction
		if oerr != nil {
			panic(oerr)
		}
		res, err := srv.TokenTx(ctx, tx, req)
		if err != nil {
			panic(err) // roll back and answer server_error
		}
		return res // commit, then answer
	}
	res := exchange(url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {u.Query().Get("code")},
		"redirect_uri": {exampleRedirect}, "code_verifier": {verifier},
	})
	fmt.Println("issued:", res.Response.TokenType, "for", res.UserID)

	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {res.Response.RefreshToken}}
	fmt.Println("refreshed:", exchange(refresh).Refused == nil)
	reused := exchange(refresh)
	fmt.Println("reused:", reused.Refused.Code, "grant revoked:", reused.GrantID == decided.GrantID)

	rev, oerr := srv.PrepareRevoke(ctx, "192.0.2.10", url.Values{"client_id": {clientID}, "token": {"unknown"}}, nil)
	if oerr != nil {
		panic(oerr)
	}
	out, err := srv.RevokeTx(ctx, tx, rev)
	fmt.Println("revoked:", out.Revoked, err)
	// Output:
	// issued: Bearer for user-42
	// refreshed: true
	// reused: invalid_grant grant revoked: true
	// revoked: false <nil>
}
