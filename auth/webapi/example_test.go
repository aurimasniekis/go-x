package webapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

type staticGrants []rbac.Grant

func (g staticGrants) LoadGrants(context.Context) ([]rbac.Grant, error) { return g, nil }

// A user store calls the check of a write inside its transaction, before it
// compares or writes anything.
func ExampleChangeCheckFrom() {
	var mu sync.Mutex
	account := webapi.User{ID: "u1", PasswordHash: "old-hash"}
	replace := func(ctx context.Context, oldHash, newHash string) (bool, error) {
		// An SQL store begins its transaction here, reads the account with
		// the write lock held and passes the transaction to the check.
		mu.Lock()
		defer mu.Unlock()
		if check, ok := webapi.ChangeCheckFrom(ctx); ok {
			if err := check(ctx, nil, account); err != nil {
				return false, fmt.Errorf("replace password hash: %w", err)
			}
		}
		if account.PasswordHash != oldHash {
			return false, nil
		}
		account.PasswordHash = newHash
		return true, nil
	}

	// The API puts the check in the context; a test of a store does it too.
	ctx := context.Background()
	ended := webapi.ContextWithChangeCheck(ctx, func(context.Context, session.Querier, webapi.User) error {
		return webapi.ErrAccountChanged // the session has ended
	})
	_, err := replace(ended, "old-hash", "new-hash")
	fmt.Println(errors.Is(err, webapi.ErrAccountChanged), account.PasswordHash)

	// A write no session asked for has no check.
	won, err := replace(ctx, "old-hash", "new-hash")
	fmt.Println(won, err, account.PasswordHash)
	// Output:
	// true old-hash
	// true <nil> new-hash
}

// tokenStore wraps the store of the token manager, so that the check of a
// write runs in its transaction. Embed the concrete store type to keep its
// optional interfaces.
type tokenStore struct {
	*token.MemoryStore[webapi.TokenScope]
	// inTx begins a transaction (SQLite: BEGIN IMMEDIATE), calls fn with it,
	// and commits, or rolls back when fn fails.
	inTx func(ctx context.Context, fn func(tx session.Querier) error) error
	// account reads a user in tx, locked; the zero User when it is missing or
	// disabled.
	account func(ctx context.Context, tx session.Querier, id string) (webapi.User, error)
}

func (s tokenStore) Insert(ctx context.Context, r token.Record[webapi.TokenScope], digest []byte) error {
	check, ok := webapi.ChangeCheckFrom(ctx)
	if !ok { // no session asked for this write
		return s.MemoryStore.Insert(ctx, r, digest)
	}
	return s.inTx(ctx, func(tx session.Querier) error {
		now, err := s.account(ctx, tx, r.OwnerID)
		if err != nil {
			return err
		}
		if err := check(ctx, tx, now); err != nil {
			return err
		}
		return s.InsertTx(ctx, tx, r, digest)
	})
}

func (s tokenStore) Revoke(ctx context.Context, id string, at time.Time) error {
	check, ok := webapi.ChangeCheckFrom(ctx)
	if !ok {
		return s.MemoryStore.Revoke(ctx, id, at)
	}
	return s.inTx(ctx, func(tx session.Querier) error {
		r, err := s.GetTx(ctx, tx, id)
		if err != nil {
			return err
		}
		now, err := s.account(ctx, tx, r.OwnerID)
		if err != nil {
			return err
		}
		if err := check(ctx, tx, now); err != nil {
			return err
		}
		return s.RevokeTx(ctx, tx, id, at)
	})
}

// The store of the token manager calls the check in Insert and Revoke.
func ExampleChangeCheckFrom_tokenStore() {
	store := tokenStore{
		MemoryStore: token.NewMemoryStore[webapi.TokenScope](),
		// The memory store has no transactions and ignores tx.
		inTx: func(_ context.Context, fn func(session.Querier) error) error { return fn(noTx{}) },
		account: func(context.Context, session.Querier, string) (webapi.User, error) {
			return webapi.User{ID: "u1"}, nil
		},
	}
	tokens, _ := token.NewManager[webapi.TokenScope](token.MustFormat("acme", "at"), store)
	in := token.IssueInput[webapi.TokenScope]{Name: "ci", OwnerID: "u1"}

	// The API puts the check in the context; a test of a store does it too.
	ctx := context.Background()
	ended := webapi.ContextWithChangeCheck(ctx, func(context.Context, session.Querier, webapi.User) error {
		return webapi.ErrAccountChanged // the session has ended
	})
	_, _, err := tokens.Issue(ended, in)
	fmt.Println(errors.Is(err, webapi.ErrAccountChanged))

	// The service's own calls have no check.
	_, rec, err := tokens.Issue(ctx, in)
	fmt.Println(err)
	fmt.Println(errors.Is(tokens.Revoke(ended, rec.ID), webapi.ErrAccountChanged))
	fmt.Println(tokens.Revoke(ctx, rec.ID))
	// Output:
	// true
	// <nil>
	// true
	// <nil>
}

// noTx stands in for the transaction of a write: the memory stores of this
// example ignore it. A service passes its *sql.Tx.
type noTx struct{ session.Querier }

// A user store calls the record of a write last in its transaction, when the
// write has changed something and only the commit can still fail.
func ExampleChangeRecordFrom() {
	hash := "old-hash"
	replace := func(ctx context.Context, oldHash, newHash string) (bool, error) {
		// An SQL store begins its transaction here. It runs the functions
		// given to AfterCommit after a commit, and only then.
		var committed []func()
		tx := session.NewTxQuerier(noTx{}, func(f func()) { committed = append(committed, f) })

		if hash != oldHash {
			return false, nil // nothing changed: no record
		}
		before := hash
		hash = newHash // UPDATE ... through tx
		if record, ok := webapi.ChangeRecordFrom(ctx); ok {
			if err := record(ctx, tx, webapi.Stored{}); err != nil {
				hash = before // roll back
				return false, fmt.Errorf("replace password hash: %w", err)
			}
		}
		// Commit, then report it.
		for _, f := range committed {
			f()
		}
		return true, nil
	}

	// The API puts the record in the context; a test of a store does it too.
	unwritable := errors.New("the audit table is missing")
	ctx := webapi.ContextWithChangeRecord(context.Background(), func(context.Context, session.TxQuerier, webapi.Stored) error {
		return unwritable
	})
	won, err := replace(ctx, "old-hash", "new-hash")
	fmt.Println(won, errors.Is(err, unwritable), hash)

	// The service's own writes, and every write without WithStrictAudit, have
	// none.
	won, err = replace(context.Background(), "old-hash", "new-hash")
	fmt.Println(won, err, hash)
	// Output:
	// false true old-hash
	// true <nil> new-hash
}

// auditedTokenStore wraps the store of the token manager, so that the check of
// a revocation and the record of its audit event run in its transaction. Embed
// the concrete store type to keep its optional interfaces.
type auditedTokenStore struct {
	tokenStore
}

func (s auditedTokenStore) Revoke(ctx context.Context, id string, at time.Time) error {
	check, checked := webapi.ChangeCheckFrom(ctx)
	record, recorded := webapi.ChangeRecordFrom(ctx)
	if !checked && !recorded { // the service's own call
		return s.MemoryStore.Revoke(ctx, id, at)
	}
	// An SQL store begins its transaction here and runs committed after a
	// commit.
	var committed []func()
	err := s.inTx(ctx, func(q session.Querier) error {
		tx := session.NewTxQuerier(q, func(f func()) { committed = append(committed, f) })
		r, err := s.GetTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if checked {
			now, err := s.account(ctx, tx, r.OwnerID)
			if err != nil {
				return err
			}
			if err := check(ctx, tx, now); err != nil {
				return err
			}
		}
		if err := s.RevokeTx(ctx, tx, id, at); err != nil {
			return err
		}
		if recorded && !r.Revoked() { // something changed
			return record(ctx, tx, webapi.Stored{}) // last: on an error, roll back
		}
		return nil
	})
	if err == nil {
		for _, f := range committed {
			f()
		}
	}
	return err
}

// The store of the token manager checks and records a revocation. This memory
// store cannot roll back; an SQL store does, when the record fails.
func ExampleChangeRecordFrom_tokenStore() {
	store := auditedTokenStore{tokenStore{
		MemoryStore: token.NewMemoryStore[webapi.TokenScope](),
		inTx:        func(_ context.Context, fn func(session.Querier) error) error { return fn(noTx{}) },
		account: func(context.Context, session.Querier, string) (webapi.User, error) {
			return webapi.User{ID: "u1"}, nil
		},
	}}
	tokens, _ := token.NewManager[webapi.TokenScope](token.MustFormat("acme", "at"), store)
	ctx := context.Background()
	_, rec, _ := tokens.Issue(ctx, token.IssueInput[webapi.TokenScope]{Name: "ci", OwnerID: "u1"})

	// The API puts both in the context of a revocation a user asks for.
	asked := webapi.ContextWithChangeCheck(ctx, func(context.Context, session.Querier, webapi.User) error {
		return nil // the session is live
	})
	asked = webapi.ContextWithChangeRecord(asked, func(context.Context, session.TxQuerier, webapi.Stored) error {
		fmt.Println("event written in the transaction")
		return nil
	})
	fmt.Println(tokens.Revoke(asked, rec.ID))
	// Revoked already: nothing changes, so nothing is recorded.
	fmt.Println(tokens.Revoke(asked, rec.ID))
	// Output:
	// event written in the transaction
	// <nil>
	// <nil>
}

// With WithStrictAudit a sign-in whose audit event cannot be stored fails, and
// no session is left.
func ExampleWithStrictAudit() {
	ctx := context.Background()
	users := &webapitest.MemoryStore{}
	hasher := &password.Hasher{}
	hash, _ := hasher.Hash(ctx, "correct horse battery staple")
	users.Add(webapi.User{ID: "u1", Username: "alice", PasswordHash: hash})
	engine, _ := rbac.New(ctx, rbac.Policy{}, staticGrants{})
	sessions, _ := session.NewManager(session.NewMemoryStore())

	// A real service gives a sink in the database of its accounts that
	// implements audit.TxSink, such as auditchain.
	down := audit.SinkFunc(func(context.Context, audit.Event) error { return errors.New("disk full") })
	api, err := webapi.New(webapi.Config{
		PublicURL: "https://app.example.com", Users: users, Sessions: sessions, RBAC: engine, Domain: "app",
		RecoveryKey: []byte("0123456789abcdef0123456789abcdef"), // from your secret store
		Hasher:      hasher,
	}, webapi.WithRecorder(audit.New(down)), webapi.WithStrictAudit())
	if err != nil {
		panic(err)
	}

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/auth/login",
		strings.NewReader(`{"username":"alice","password":"correct horse battery staple"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://app.example.com")
	rec := httptest.NewRecorder()
	api.Handler().ServeHTTP(rec, req)
	live, _ := sessions.List(ctx, "u1")
	fmt.Println(rec.Code, rec.Header().Get("Set-Cookie") == "", len(live))
	// Output: 500 true 0
}

// A write of the service confirms, inside its transaction, that the session
// or API token of the request still works.
func ExampleCallerCheckFrom() {
	api, _, tokens := exampleAPI()
	save := func(ctx context.Context) error {
		// The service begins its transaction here.
		var tx session.Querier = noTx{}
		if check, ok := webapi.CallerCheckFrom(ctx); ok {
			if err := check(ctx, tx); err != nil {
				return fmt.Errorf("save note: %w", err) // roll back
			}
		}
		return nil // write and commit
	}

	raw, rec, _ := tokens.Issue(context.Background(), token.IssueInput[webapi.TokenScope]{Name: "ci", OwnerID: "u1"})
	handler := api.Authenticate()(api.RequireAuth(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		fmt.Println(save(r.Context()))
		// The token is revoked while the request runs.
		_ = tokens.Revoke(context.WithoutCancel(r.Context()), rec.ID)
		// A service answers 401 to this error.
		fmt.Println(errors.Is(save(r.Context()), webapi.ErrSessionEnded))
	})))
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/notes", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+raw)
	handler.ServeHTTP(httptest.NewRecorder(), req)
	// Output:
	// <nil>
	// true
}

// exampleAPI wires the collaborators a service already has: a user store,
// the session manager, RBAC and the API token manager.
func exampleAPI() (*webapi.API, *webapitest.MemoryStore, *token.Manager[webapi.TokenScope]) {
	ctx := context.Background()
	users := &webapitest.MemoryStore{}
	hash, _ := (&password.Hasher{}).Hash(ctx, "correct horse battery staple")
	users.Add(webapi.User{ID: "u1", Username: "alice", PasswordHash: hash})

	engine, _ := rbac.New(ctx, rbac.Policy{
		Roles: map[rbac.Role][]rbac.Permission{"member": {{Object: "notes", Action: "read"}}},
		Order: []rbac.Role{"member"},
	}, staticGrants{{Subject: "u1", Role: "member", Domain: "app"}})
	sessions, _ := session.NewManager(session.NewMemoryStore())
	tokens, _ := token.NewManager[webapi.TokenScope](token.MustFormat("acme", "at"), token.NewMemoryStore[webapi.TokenScope]())

	api, err := webapi.New(webapi.Config{
		PublicURL:   "https://app.example.com",
		Users:       users,
		Sessions:    sessions,
		RBAC:        engine,
		Domain:      "app",
		RecoveryKey: []byte("0123456789abcdef0123456789abcdef"), // from your secret store
		Tokens:      tokens,
	})
	if err != nil {
		panic(err)
	}
	return api, users, tokens
}

// Mount the sign-in API on the service's mux. The SPA starts every page load
// with GET /auth/me: it says who is signed in, whether a second factor is
// pending, the CSRF token for unsafe requests and the SSO providers.
func Example() {
	api, _, _ := exampleAPI()
	mux := http.NewServeMux()
	api.Mount(mux)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/auth/me", http.NoBody)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	fmt.Println(rec.Code, rec.Header().Get("Content-Type"))
	fmt.Print(rec.Body.String())
	// Output:
	// 200 application/json
	// {"authenticated":false,"user":null,"roles":[],"permissions":[],"two_factor_enabled":false,"has_password":false,"limited":false,"mfa_required":false,"csrf_token":"","providers":[],"identities":0}
}

// Routes of the service itself use one of the two chains: Browser for the
// SPA (session cookie, same-origin check, CSRF) and Bearer for API clients
// (API token, no cookies, no CSRF). Both yield the same Principal.
func ExampleAPI_Bearer() {
	api, _, tokens := exampleAPI()

	// The service's own route, for API clients holding a token.
	notes := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := webapi.PrincipalFrom(r.Context())
		_, _ = fmt.Fprintln(w, p.UserID, p.FromToken(), p.Can(rbac.Permission{Object: "notes", Action: "read"}))
	})
	read := rbac.Permission{Object: "notes", Action: "read"}
	handler := api.Bearer()(api.RequirePermission(read)(notes))

	raw, _, _ := tokens.Issue(context.Background(), token.IssueInput[webapi.TokenScope]{
		Name: "ci", OwnerID: "u1", Scope: webapi.TokenScope{Permissions: []rbac.Permission{read}},
	})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/notes", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+raw)
	req.RemoteAddr = netip.MustParseAddrPort("192.0.2.1:4000").String()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	fmt.Print(rec.Code, " ", rec.Body.String())

	// Without a token the guard answers 401 problem+json.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/notes", http.NoBody))
	fmt.Println(rec.Code, rec.Header().Get("Content-Type"))
	// Output:
	// 200 u1 true true
	// 401 application/problem+json
}

// A signed-in user whose link or reauthentication fails should not land on
// the sign-in page: give those flows paths of their own, and optionally
// sso_flow in the redirect.
func ExampleWithSSOLinkPaths() {
	opts := []webapi.Option{
		webapi.WithSSOPaths("/", "/login"),
		webapi.WithSSOLinkPaths("/settings/security", "/settings/security"),
		webapi.WithSSOReauthPaths("", "/settings/security"),
		webapi.WithSSOFlowParam(true),
	}
	fmt.Println(len(opts))
	// Output: 4
}

// Status maps the codes this package adds to apperr's. Use it when you
// bring your own apperr.ProblemWriter.
func ExampleStatus() {
	fmt.Println(webapi.Status(webapi.CodeInvalidCredentials), webapi.Status(webapi.CodeCSRFFailed), webapi.Status("not_found"))
	// Output: 401 403 0
}

// Authenticate serves one route to both the app's pages (session cookie) and
// API clients (bearer token). The service's audit events recorded under the
// request's context then name the caller and how they signed in.
func ExampleAPI_Authenticate() {
	api, _, tokens := exampleAPI()
	notes := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a, _ := audit.ActorFrom(r.Context())
		_, _ = fmt.Fprintln(w, a.ID, a.Via)
	})
	handler := api.Authenticate()(api.RequireAuth(notes))

	raw, _, _ := tokens.Issue(context.Background(), token.IssueInput[webapi.TokenScope]{Name: "ci", OwnerID: "u1"})
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/notes", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+raw)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	fmt.Print(rec.Code, " ", rec.Body.String())
	// Output: 200 u1 token
}

// EndWithSession ends a server-sent event stream when the sign-in behind it
// does. The handler only has to return when its context ends.
func ExampleAPI_EndWithSession() {
	api, _, tokens := exampleAPI()
	open := make(chan struct{})
	events := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_ = http.NewResponseController(w).Flush()
		close(open)
		<-r.Context().Done()
		fmt.Println(errors.Is(context.Cause(r.Context()), webapi.ErrSessionEnded))
	})
	stream := api.Authenticate()(api.RequireAuth(api.EndWithSession(webapi.WithRecheck(10 * time.Millisecond))(events)))

	ctx := context.Background()
	raw, rec, _ := tokens.Issue(ctx, token.IssueInput[webapi.TokenScope]{Name: "ci", OwnerID: "u1"})
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/events", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+raw)
	done := make(chan struct{})
	go func() {
		defer close(done)
		stream.ServeHTTP(httptest.NewRecorder(), req)
	}()
	<-open
	_ = tokens.Revoke(ctx, rec.ID)
	<-done
	// Output: true
}

// WithRecheck sets how often open streams check their session.
//
//nolint:testableexamples // the interval shows only on a long-lived stream
func ExampleWithRecheck() {
	api, _, _ := exampleAPI()
	mux := http.NewServeMux()
	mux.Handle("GET /events", api.Browser()(api.RequireAuth(api.EndWithSession(webapi.WithRecheck(time.Minute))(http.NotFoundHandler()))))
}

// Serve the description of the mounted endpoints at a URL of its own.
func ExampleAPI_OpenAPI() {
	api, _, _ := exampleAPI()
	doc, err := api.OpenAPI()
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth-openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(doc)
	})

	var d struct {
		OpenAPI string
		Paths   map[string]map[string]struct{ OperationID string }
	}
	_ = json.Unmarshal(doc, &d)
	fmt.Println(d.OpenAPI, d.Paths["/auth/login"]["post"].OperationID)
	// Output: 3.1.0 authLogin
}
