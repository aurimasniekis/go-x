package session_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/aurimasniekis/go-x/auth/session"
)

// An open stream (server-sent events, a WebSocket) watches its session.
// When the session is revoked the watch fires and the stream validates
// the session again, which now fails, and ends.
func ExampleManager_Watch() {
	ctx := context.Background()
	revs := session.NewRevocations()
	m, err := session.NewManager(session.NewMemoryStore(), session.WithRevocations(revs))
	if err != nil {
		fmt.Println(err)
		return
	}
	token, _, _ := m.Create(ctx, session.CreateInput{UserID: "alice"})

	// In the stream handler: authenticate once, then watch.
	s, _ := m.Authenticate(ctx, token)
	w := m.Watch(s)
	defer w.Close()

	// Elsewhere, the user signs out on another device.
	_ = m.Revoke(ctx, token, "")

	<-w.C // a signal means "check again", not "revoked"
	if _, err := m.Validate(ctx, token); err != nil {
		fmt.Println("stream ends:", err)
	}
	// Output: stream ends: session: unauthorized
}

// RotateTx rotates inside the caller's transaction. The revocation
// signal and the audit event wait for the commit, which the caller
// reports through the TxQuerier (a real transaction type from sqlitedb
// has AfterCommit; for a *sql.Tx use [session.NewTxQuerier]).
func ExampleManager_RotateTx() {
	ctx := context.Background()
	m, err := session.NewManager(session.NewMemoryStore(),
		session.WithRevocations(session.NewRevocations()),
		session.WithAudit(func(_ context.Context, e session.Event) { fmt.Println("event:", e.Type) }))
	if err != nil {
		fmt.Println(err)
		return
	}
	token, _, _ := m.Create(ctx, session.CreateInput{UserID: "alice"})

	var afterCommit []func()
	var q session.Querier // the *sql.Tx of the caller; the memory store ignores it
	tx := session.NewTxQuerier(q, func(f func()) { afterCommit = append(afterCommit, f) })

	_, _, err = m.RotateTx(ctx, tx, token, session.RotateInput{MFA: true})
	fmt.Println("rotated:", err == nil)

	// tx.Commit() succeeded: run the deferred work.
	for _, f := range afterCommit {
		f()
	}
	// Output:
	// event: created
	// rotated: true
	// event: rotated
}

// ValidateTx checks the session inside the caller's transaction, so that
// a change is made only while the session that asks for it is live.
func ExampleManager_ValidateTx() {
	ctx := context.Background()
	m, err := session.NewManager(session.NewMemoryStore())
	if err != nil {
		fmt.Println(err)
		return
	}
	token, _, _ := m.Create(ctx, session.CreateInput{UserID: "alice"})

	change := func() {
		var q session.Querier // your *sql.Tx; the memory store ignores it
		s, err := m.ValidateTx(ctx, q, token)
		if err != nil {
			fmt.Println("roll back:", err)
			return
		}
		fmt.Println("change and commit for", s.UserID)
	}
	change()
	_ = m.Revoke(ctx, token, "")
	change()
	// Output:
	// change and commit for alice
	// roll back: session: unauthorized
}

// Bearer sessions for clients that cannot use cookies. A session scope
// (here a link) lets one call end all sessions of that link, and WithCheck
// refuses sessions from an older key generation.
func ExampleManager_BearerMiddleware() {
	ctx := context.Background()
	m, err := session.NewManager(session.NewMemoryStore(),
		session.WithCheck(func(_ context.Context, s session.Session) error {
			if s.Data["keygen"] != "2" {
				return session.ErrUnauthorized // signed under an old key
			}
			return nil
		}))
	if err != nil {
		fmt.Println(err)
		return
	}
	token, _, _ := m.Create(ctx, session.CreateInput{
		UserID: "tg:42", Scope: "link-7", Data: map[string]string{"keygen": "2"},
	})

	handler := m.BearerMiddleware(session.BearerConfig{Prefix: "acme_s_"})(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s, _ := session.FromContext(r.Context())
			_, _ = fmt.Fprint(w, "hello ", s.UserID)
		}))
	call := func() {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api", nil)
		r.Header.Set("Authorization", "Bearer acme_s_"+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		fmt.Println(w.Code)
	}
	call()
	n, _ := m.RevokeScope(ctx, "link-7", "link revoked")
	fmt.Println("revoked:", n)
	call()
	// Output:
	// 200
	// revoked: 1
	// 401
}

func ExampleManager_RevokeScope() {
	ctx := context.Background()
	m, err := session.NewManager(session.NewMemoryStore())
	if err != nil {
		fmt.Println(err)
		return
	}
	for range 2 {
		_, _, _ = m.Create(ctx, session.CreateInput{UserID: "tg:42", Scope: "link-7"})
	}
	n, err := m.RevokeScope(ctx, "link-7", "link revoked")
	fmt.Println(n, err)
	// Output: 2 <nil>
}

// Answer 404 and write an audit record only when the call ended a
// session.
func ExampleManager_RevokeIDReport() {
	ctx := context.Background()
	m, err := session.NewManager(session.NewMemoryStore())
	if err != nil {
		fmt.Println(err)
		return
	}
	_, s, err := m.Create(ctx, session.CreateInput{UserID: "alice"})
	if err != nil {
		fmt.Println(err)
		return
	}
	for range 2 {
		ended, err := m.RevokeIDReport(ctx, "alice", s.ID, "revoked_by_user")
		switch {
		case errors.Is(err, session.ErrNotFound) || err == nil && !ended:
			fmt.Println("404")
		case err != nil:
			fmt.Println(err)
		default:
			fmt.Println("signed out")
		}
	}
	// Output:
	// signed out
	// 404
}

func ExampleNewTxQuerier() {
	var q session.Querier // your *sql.Tx
	var pending []func()
	tx := session.NewTxQuerier(q, func(f func()) { pending = append(pending, f) })
	tx.AfterCommit(func() { fmt.Println("signaled after commit") })
	fmt.Println("before commit:", len(pending))
	for _, f := range pending { // after tx.Commit() succeeded
		f()
	}
	// Output:
	// before commit: 1
	// signaled after commit
}

func ExampleRevocations() {
	revs := session.NewRevocations()
	w := revs.Watch(session.WatchTarget{UserID: "alice", Scopes: []string{"link-7"}}, revs.Generation())
	defer w.Close()

	revs.Notify(session.Revocation{UserID: "bob"}) // not alice: no signal
	revs.Notify(session.Revocation{Scope: "link-7"})
	revs.Notify(session.Revocation{Scope: "link-7"}) // coalesced
	<-w.C
	select {
	case <-w.C:
		fmt.Println("two signals")
	default:
		fmt.Println("one signal, generation", revs.Generation())
	}
	// Output: one signal, generation 3
}
