package sqlusers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestExistingReportConformance(t *testing.T) {
	t.Parallel()
	for name, wrap := range map[string]func(seeder) webapitest.Seeder{
		"store":   func(s seeder) webapitest.Seeder { return s },
		"wrapper": func(s seeder) webapitest.Seeder { return wrappedSeeder{s} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			webapitest.RunExistingReport(t, func(t *testing.T) webapitest.Seeder {
				t.Helper()
				return wrap(newSeeder(t))
			})
		})
	}
}

// An attempt that found the identity linked and could not commit says nothing
// about the next one, which may create the account.
func TestExistingReportAfterARetry(t *testing.T) {
	t.Parallel()
	var armed, faulted atomic.Bool
	var db *sqlitedb.DB
	db = openDB(t,
		sqlitetest.CommitFault(func(name string) error {
			if name == "sqlusers.create_federated" && armed.Load() && faulted.CompareAndSwap(false, true) {
				return sqlitetest.Busy()
			}
			return nil
		}),
		// The identity is unlinked between the two attempts.
		sqlitetest.BusyRetry(func(string, int, error) {
			must(t, db.Tx(t.Context(), "unlink", func(tx *sqlitedb.Tx) error {
				_, err := tx.ExecContext(t.Context(), "DELETE FROM auth_user_identities")
				return err
			}))
		}))
	must(t, sqlusers.Install(t.Context(), db))
	store := sqlusers.New(db)
	seeder{store, t, db}.Add(webapi.User{ID: "u1", Username: "alice", PasswordHash: "hash"})
	first, err := store.CreateFederated(t.Context(), claimsFor("s1"))
	must(t, err)

	armed.Store(true)
	var reported bool
	ctx := webapi.ContextWithExistingReport(t.Context(), func() { reported = true })
	second, err := store.CreateFederated(ctx, claimsFor("s1"))
	must(t, err)
	if !faulted.Load() || second.ID == first.ID {
		t.Fatalf("faulted = %v, users %q and %q, want a second account", faulted.Load(), first.ID, second.ID)
	}
	if reported {
		t.Error("the account it created was reported as existing")
	}
}

// Several first sign-ins of one person at once, through the real sign-in API.
func TestRacingFirstSignIns(t *testing.T) {
	t.Parallel()
	for name, strict := range map[string]bool{"default": false, "strict audit": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testRacingFirstSignIns(t, strict)
		})
	}
}

func testRacingFirstSignIns(t *testing.T, strict bool) {
	t.Helper()
	const browsers = 5
	sink := &auditTable{}
	opts := []webapi.Option{webapi.WithRecorder(audit.New(sink)), webapi.WithJIT(oidc.JITRules{})}
	if strict {
		opts = append(opts, webapi.WithStrictAudit())
	}
	a := newAPIEnv(t, apiSetup{api: opts})
	sink.db = a.db
	must(t, a.db.Tx(t.Context(), "app", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(t.Context(),
			"CREATE TABLE audit_table (action TEXT NOT NULL, outcome TEXT NOT NULL, actor TEXT NOT NULL, in_tx INTEGER NOT NULL)")
		return err
	}))
	a.signUp()
	a.idp.ModifyClaims(func(claims map[string]any) { claims["preferred_username"] = "dora" })

	callbacks := make([]*http.Request, browsers)
	for i := range callbacks {
		a.cookies, a.csrf = map[string]*http.Cookie{}, ""
		start := a.do(http.MethodGet, "/auth/sso/idp/start", nil)
		back := a.idp.Authorize(t.Context(), start.Header().Get("Location"))
		callbacks[i] = httptest.NewRequestWithContext(t.Context(), http.MethodGet, apiOrigin+back.RequestURI(), nil)
		for _, c := range a.cookies {
			callbacks[i].AddCookie(c)
		}
	}

	// Every callback has found no account before the first one creates it.
	var waiting atomic.Int32
	all := make(chan struct{})
	a.store.signingUp = func(ctx context.Context) {
		if waiting.Add(1) == browsers {
			close(all)
		}
		select {
		case <-all:
		case <-ctx.Done():
		}
	}

	responses := make([]*httptest.ResponseRecorder, browsers)
	var wg sync.WaitGroup
	for i := range callbacks {
		responses[i] = httptest.NewRecorder()
		wg.Go(func() { a.mux.ServeHTTP(responses[i], callbacks[i]) })
	}
	wg.Wait()

	if got := waiting.Load(); got != browsers {
		t.Fatalf("%d callbacks reached CreateFederated, want %d", got, browsers)
	}
	for _, rec := range responses {
		if location := rec.Header().Get("Location"); rec.Code >= http.StatusBadRequest || strings.Contains(location, "sso_error") {
			t.Errorf("callback: %d %q %s", rec.Code, location, rec.Body)
		}
	}
	accounts, err := a.svc.List(t.Context(), sqlusers.Filter{})
	must(t, err)
	// alice, bob and the new one.
	if len(accounts) != 3 {
		t.Errorf("accounts = %d, want 3", len(accounts))
	}
	if got, want := sink.stored(t, "user.signup"), "dora "+sprint(strict); len(got) != 1 || got[0] != want {
		t.Errorf("user.signup events = %q, want [%q]", got, want)
	}
}
