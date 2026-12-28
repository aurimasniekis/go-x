package sqlusers_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// auditTable is an audit sink in the database of the accounts. It notes whether
// an event was written in the transaction of its caller.
type auditTable struct {
	db   *sqlitedb.DB
	fail atomic.Bool
}

var errSink = errors.New("the audit table is broken")

func (s *auditTable) Write(ctx context.Context, e audit.Event) error {
	if s.fail.Load() {
		return errSink
	}
	return s.db.Tx(ctx, "audit_table", func(tx *sqlitedb.Tx) error { return insertEvent(ctx, tx, e, false) })
}

func (s *auditTable) WriteTx(ctx context.Context, q audit.Querier, e audit.Event) error {
	if s.fail.Load() {
		return errSink
	}
	return insertEvent(ctx, q, e, true)
}

func insertEvent(ctx context.Context, q audit.Querier, e audit.Event, inTx bool) error {
	_, err := q.ExecContext(ctx, "INSERT INTO audit_table (action, outcome, actor, in_tx) VALUES (?, ?, ?, ?)",
		e.Action, string(e.Outcome), e.Actor.Name, inTx)
	return err
}

// stored returns "actor in_tx" of every success event of the action.
func (s *auditTable) stored(t *testing.T, action string) []string {
	t.Helper()
	rows, err := s.db.Read().QueryContext(t.Context(),
		"SELECT actor, in_tx FROM audit_table WHERE action = ? AND outcome = ?", action, string(audit.OutcomeSuccess))
	must(t, err)
	defer func() { must(t, rows.Close()) }()
	var out []string
	for rows.Next() {
		var actor string
		var inTx bool
		must(t, rows.Scan(&actor, &inTx))
		out = append(out, actor+" "+sprint(inTx))
	}
	must(t, rows.Err())
	return out
}

// strictChange is a request whose audit event the Store is to store.
type strictChange struct {
	apiChange
	// tx is the name of the Store's transaction, action the event and actor
	// who it names.
	tx, action, actor string
}

func strictChanges() []strictChange {
	names := map[string][2]string{
		"password":           {"replace_password_hash", "password.change"},
		"begin two-factor":   {"begin_totp", "mfa.enroll_begin"},
		"enable two-factor":  {"enable_totp", "mfa.enable"},
		"disable two-factor": {"disable_totp", "mfa.disable"},
		"recovery codes":     {"replace_recovery_codes", "mfa.recovery_codes_regenerate"},
		"link identity":      {"link_identity", "identity.link"},
		"unlink identity":    {"unlink_identity", "identity.unlink"},
	}
	var out []strictChange
	for _, c := range apiChanges() {
		out = append(out, strictChange{c, names[c.name][0], names[c.name][1], "bob"})
	}
	return append(out,
		strictChange{apiChange{"sign-up", signUpBySSO}, "create_federated", "user.signup", "dora"},
		strictChange{apiChange{"recovery code", useCode}, "use_recovery_code", "mfa.recovery_code_used", "bob"},
	)
}

// signUpBySSO signs a new person in through the identity provider, in a browser
// with no session.
func signUpBySSO(a *apiEnv) func() *httptest.ResponseRecorder {
	a.cookies, a.csrf = map[string]*http.Cookie{}, ""
	a.idp.ModifyClaims(func(claims map[string]any) { claims["preferred_username"] = "dora" })
	start := a.do(http.MethodGet, "/auth/sso/idp/start", nil)
	back := a.idp.Authorize(a.t.Context(), start.Header().Get("Location"))
	return func() *httptest.ResponseRecorder { return a.do(http.MethodGet, back.RequestURI(), nil) }
}

// useCode signs in up to the second factor, to be passed with a recovery code.
func useCode(a *apiEnv) func() *httptest.ResponseRecorder {
	var doc struct {
		Codes []string `json:"recovery_codes"`
	}
	must(a.t, json.Unmarshal(a.ok(a.do(http.MethodPost, "/auth/2fa/confirm", a.enroll())).Body.Bytes(), &doc))
	a.cookies, a.csrf = map[string]*http.Cookie{}, ""
	a.login()
	return func() *httptest.ResponseRecorder {
		return a.do(http.MethodPost, "/auth/login/2fa", map[string]string{"recovery_code": doc.Codes[0]})
	}
}

// With webapi.WithStrictAudit the change and its event are stored together,
// through the real sign-in API.
func TestStrictAudit(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stored", "commit busy once", "commit fails", "sink fails"} {
		for _, c := range strictChanges() {
			t.Run(mode+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				testStrictAudit(t, mode, c)
			})
		}
	}
}

func testStrictAudit(t *testing.T, mode string, c strictChange) {
	t.Helper()
	var armed atomic.Bool
	var commits atomic.Int32
	sink := &auditTable{}
	a := newAPIEnv(t, apiSetup{
		db: []sqlitetest.Option{sqlitetest.CommitFault(func(name string) error {
			if !armed.Load() || name != "sqlusers."+c.tx {
				return nil
			}
			switch n := commits.Add(1); {
			case mode == "commit busy once" && n == 1:
				return sqlitetest.Busy()
			case mode == "commit fails":
				return errors.New("disk I/O error")
			}
			return nil
		})},
		api: []webapi.Option{webapi.WithRecorder(audit.New(sink)), webapi.WithStrictAudit(), webapi.WithJIT(oidc.JITRules{})},
	})
	sink.db = a.db
	must(t, a.db.Tx(t.Context(), "app", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(t.Context(),
			"CREATE TABLE audit_table (action TEXT NOT NULL, outcome TEXT NOT NULL, actor TEXT NOT NULL, in_tx INTEGER NOT NULL)")
		return err
	}))
	a.signUp()
	send := c.prepare(a)
	// Preparing the request may have made the same change already.
	must(t, a.db.Tx(t.Context(), "clear", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(t.Context(), "DELETE FROM audit_table")
		return err
	}))
	dump := (&env{tb: t, db: a.db}).dump
	before := dump()

	armed.Store(true)
	sink.fail.Store(mode == "sink fails")
	rec := send()
	armed.Store(false)

	failed := rec.Code == http.StatusInternalServerError || strings.Contains(rec.Header().Get("Location"), "sso_error=failed")
	got := sink.stored(t, c.action)
	switch mode {
	case "commit fails", "sink fails":
		if !failed {
			t.Errorf("status %d %s %s, want a failure", rec.Code, rec.Header().Get("Location"), rec.Body)
		}
		if after := dump(); after != before {
			t.Errorf("the change was stored without its event:\n%s\nwas\n%s", after, before)
		}
		if len(got) != 0 {
			t.Errorf("success events = %q, want none", got)
		}
	default:
		a.ok(rec)
		// One event, written in a transaction: the Store's.
		if want := c.actor + " true"; len(got) != 1 || got[0] != want {
			t.Errorf("success events = %q, want [%q]", got, want)
		}
	}
	want := int32(1)
	switch mode {
	case "commit busy once":
		want = 2
	case "sink fails":
		want = 0 // the record fails before the commit
	}
	if n := commits.Load(); n != want {
		t.Errorf("commits = %d, want %d", n, want)
	}
}

// The record runs after the functions of WithRecord, in their transaction. An
// error of either rolls back the change and both.
func TestChangeRecordOrder(t *testing.T) {
	t.Parallel()
	for _, fails := range []string{"", "WithRecord", "ChangeRecord"} {
		t.Run(fails, func(t *testing.T) {
			t.Parallel()
			db := newDB(t)
			var order []string
			var recordTx *sqlitedb.Tx
			step := func(name string) error {
				order = append(order, name)
				if name == fails {
					return errBoom
				}
				return nil
			}
			store := sqlusers.New(db, sqlusers.WithRecord(func(_ context.Context, tx *sqlitedb.Tx, _ sqlusers.Recorded) error {
				recordTx = tx
				return step("WithRecord")
			}))
			s := seeder{store, t, db}
			s.Add(webapi.User{ID: "u1", Username: "alice", PasswordHash: "hash-1"})
			dump := (&env{tb: t, db: db}).dump
			before := dump()
			ctx := webapi.ContextWithChangeRecord(t.Context(), func(_ context.Context, q session.TxQuerier, got webapi.Stored) error {
				if q != session.TxQuerier(recordTx) || got != (webapi.Stored{}) {
					t.Errorf("q = %p, Stored = %+v; want the transaction %p and nothing", q, got, recordTx)
				}
				return step("ChangeRecord")
			})

			_, err := store.ReplacePasswordHash(ctx, "u1", "hash-1", "hash-2")
			want := []string{"WithRecord", "ChangeRecord"}
			switch fails {
			case "WithRecord":
				want = want[:1]
			case "":
				must(t, err)
			}
			if !slices.Equal(order, want) {
				t.Errorf("order = %v, want %v", order, want)
			}
			if fails != "" {
				if !errors.Is(err, errBoom) {
					t.Errorf("error = %v, want %v", err, errBoom)
				}
				if after := dump(); after != before {
					t.Errorf("a failed write changed the account:\n%s\nwas\n%s", after, before)
				}
			}
		})
	}
}

// The writes of the Service and MarkEmailVerified have no audit event of
// auth/webapi, also with a record in their context.
func TestChangeRecordNotForOperatorWrites(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := webapi.ContextWithChangeRecord(t.Context(), func(context.Context, session.TxQuerier, webapi.Stored) error {
		t.Error("the record was called")
		return errBoom
	})
	a, err := e.svc.Create(ctx, sqlusers.NewAccount{Username: "alice", Password: "pw", Email: "alice@example.com", Roles: adminRole})
	must(t, err)
	must(t, e.store.MarkEmailVerified(ctx, a.ID, "alice@example.com"))
	got, err := e.svc.Get(ctx, a.ID)
	must(t, err)
	got, err = e.svc.Update(ctx, a.ID, sqlusers.Change{Password: new("another")}, got.Version)
	must(t, err)
	_, err = e.svc.ResetTwoFactor(ctx, a.ID)
	must(t, err)
}
