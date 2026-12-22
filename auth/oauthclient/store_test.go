package oauthclient_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauthclient"
	"github.com/aurimasniekis/go-x/backoff"
)

func oauthclientPolicy() backoff.Policy {
	return backoff.Policy{Base: time.Second, Max: 5 * time.Second, Factor: 2}
}

func oauthclientBadPolicy() backoff.Policy { return backoff.Policy{Base: -1} }

func TestStore(t *testing.T) {
	t.Parallel()
	for name, newStore := range stores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, ctx := newStore(t), t.Context()
			now := newClock().Now()
			r := oauthclient.Record{
				Provider: "p", Owner: "o", Rev: "1", State: oauthclient.StateConnected, TokenType: "Bearer",
				Scopes: []string{"a"}, RefreshToken: []byte{1}, ConnectedAt: now, UpdatedAt: now,
			}
			if _, err := st.Get(ctx, "p", "o"); !errors.Is(err, oauthclient.ErrNotConnected) {
				t.Fatalf("Get = %v", err)
			}
			if err := st.Replace(ctx, r, "0"); !errors.Is(err, oauthclient.ErrConflict) {
				t.Fatalf("Replace of nothing = %v", err)
			}
			if err := st.Put(ctx, r); err != nil {
				t.Fatal(err)
			}
			next := r
			next.Rev, next.State, next.ReauthReason = "2", oauthclient.StateReauthRequired, "why"
			if err := st.Replace(ctx, next, "other"); !errors.Is(err, oauthclient.ErrConflict) {
				t.Fatalf("Replace with a wrong rev = %v", err)
			}
			if err := st.Replace(ctx, next, "1"); err != nil {
				t.Fatal(err)
			}
			got, err := st.Get(ctx, "p", "o")
			if err != nil || got.Rev != "2" || got.State != next.State || got.ReauthReason != "why" ||
				!got.ConnectedAt.Equal(now) || !got.ExpiresAt.IsZero() || len(got.AccessToken) != 0 ||
				string(got.RefreshToken) != "\x01" || got.Scopes[0] != "a" {
				t.Fatalf("Get = %+v, %v", got, err)
			}

			flow := func(digest string, at time.Time) oauthclient.Flow {
				return oauthclient.Flow{
					StateDigest: []byte(digest), Provider: "p", Owner: "o", Verifier: []byte("v"),
					CreatedAt: at, ExpiresAt: at.Add(time.Minute),
				}
			}
			if err := st.PutFlow(ctx, flow("old", now)); err != nil {
				t.Fatal(err)
			}
			if err := st.PutFlow(ctx, flow("new", now.Add(time.Hour))); err != nil {
				t.Fatal(err)
			}
			if _, err := st.TakeFlow(ctx, "p", []byte("old")); !errors.Is(err, oauthclient.ErrInvalidState) {
				t.Fatalf("expired flow kept: %v", err)
			}
			if _, err := st.TakeFlow(ctx, "q", []byte("new")); !errors.Is(err, oauthclient.ErrInvalidState) {
				t.Fatalf("flow of another provider: %v", err)
			}
			var won atomic.Int32
			var wg sync.WaitGroup
			for range 16 {
				wg.Go(func() {
					f, err := st.TakeFlow(context.Background(), "p", []byte("new"))
					switch {
					case err == nil && f.Owner == "o" && string(f.Verifier) == "v":
						won.Add(1)
					case !errors.Is(err, oauthclient.ErrInvalidState):
						t.Errorf("TakeFlow = %+v, %v", f, err)
					}
				})
			}
			wg.Wait()
			if won.Load() != 1 {
				t.Fatalf("%d callers took the flow", won.Load())
			}

			if err := st.PutFlow(ctx, flow("gone", now)); err != nil {
				t.Fatal(err)
			}
			if err := st.Delete(ctx, "p", "o"); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Get(ctx, "p", "o"); !errors.Is(err, oauthclient.ErrNotConnected) {
				t.Fatalf("Get after Delete = %v", err)
			}
			if _, err := st.TakeFlow(ctx, "p", []byte("gone")); !errors.Is(err, oauthclient.ErrInvalidState) {
				t.Fatalf("flow kept after Delete: %v", err)
			}

			done, cancel := context.WithCancel(ctx)
			cancel()
			_, getErr := st.Get(done, "p", "o")
			_, takeErr := st.TakeFlow(done, "p", []byte("x"))
			for _, err := range []error{
				getErr, takeErr, st.Put(done, r), st.Replace(done, r, "1"), st.Delete(done, "p", "o"),
				st.PutFlow(done, flow("x", now)),
			} {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("with a done context: %v", err)
				}
			}
		})
	}
}

func TestNoPlaintextInDatabase(t *testing.T) {
	t.Parallel()
	db, path := newDB(t)
	ctx := t.Context()
	if err := oauthclient.Install(ctx, db); err != nil {
		t.Fatal(err)
	}
	st, err := oauthclient.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, st)
	e.connect(t, owner)
	e.clock.Advance(2 * time.Hour)
	e.token(t)
	u, err := e.m.Connect(ctx, owner) // leaves a pending verifier behind
	if err != nil || u == "" {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	for _, f := range []string{path, path + "-wal"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, b...)
	}
	if !strings.Contains(string(raw), owner) {
		t.Fatal("the scan does not see the stored rows")
	}
	// The fake provider's tokens are "access-N" and "refresh-N".
	for _, secret := range []string{"access-", "refresh-", "app-secret"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("database holds %q in plaintext", secret)
		}
	}
}

func TestInstall(t *testing.T) {
	t.Parallel()

	t.Run("idempotent and custom names", func(t *testing.T) {
		t.Parallel()
		db, _ := newDB(t)
		names := oauthclient.WithTables(oauthclient.Tables{Connections: "links", Flows: "link_flows"})
		if err := oauthclient.Verify(t.Context(), db, names); !errors.Is(err, oauthclient.ErrTableMissing) {
			t.Fatalf("Verify = %v", err)
		}
		for range 2 {
			if err := oauthclient.Install(t.Context(), db, names, nil); err != nil {
				t.Fatal(err)
			}
		}
		if err := oauthclient.Verify(t.Context(), db, names); err != nil {
			t.Fatal(err)
		}
		st, err := oauthclient.NewSQLiteStore(db, names)
		if err != nil {
			t.Fatal(err)
		}
		e := newEnv(t, st)
		e.connect(t, owner)
		e.token(t)
	})
	t.Run("schema in a migration", func(t *testing.T) {
		t.Parallel()
		db, _ := newDB(t)
		ddl, err := oauthclient.SchemaFor()
		if err != nil || ddl != oauthclient.Schema {
			t.Fatalf("SchemaFor = %v", err)
		}
		if _, err := db.Write().ExecContext(t.Context(), ddl); err != nil {
			t.Fatal(err)
		}
		if err := oauthclient.Verify(t.Context(), db); err != nil {
			t.Fatal(err)
		}
	})
	for name, ddl := range map[string]string{
		"other columns": "CREATE TABLE auth_oauthclient_flows (id TEXT PRIMARY KEY) STRICT",
		"not strict":    strings.ReplaceAll(oauthclient.Schema, ") STRICT", ")"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db, _ := newDB(t)
			if _, err := db.Write().ExecContext(t.Context(), ddl); err != nil {
				t.Fatal(err)
			}
			if err := oauthclient.Install(t.Context(), db); !errors.Is(err, oauthclient.ErrSchemaMismatch) {
				t.Fatalf("Install = %v", err)
			}
			if err := oauthclient.Verify(t.Context(), db); err == nil {
				t.Fatal("Verify accepted the tables")
			}
		})
	}
	t.Run("invalid arguments", func(t *testing.T) {
		t.Parallel()
		db, _ := newDB(t)
		ctx := t.Context()
		bad := []oauthclient.SQLiteOption{
			oauthclient.WithTables(oauthclient.Tables{Connections: "x; DROP"}),
			oauthclient.WithTables(oauthclient.Tables{Connections: "same", Flows: "SAME"}),
		}
		for _, o := range bad {
			_, schemaErr := oauthclient.SchemaFor(o)
			_, newErr := oauthclient.NewSQLiteStore(db, o)
			for _, err := range []error{schemaErr, newErr, oauthclient.Install(ctx, db, o), oauthclient.Verify(ctx, db, o)} {
				if !errors.Is(err, oauthclient.ErrInvalidOption) {
					t.Fatalf("error = %v", err)
				}
			}
		}
		_, newErr := oauthclient.NewSQLiteStore(nil)
		for _, err := range []error{newErr, oauthclient.Install(ctx, nil), oauthclient.Verify(ctx, nil)} {
			if !errors.Is(err, oauthclient.ErrInvalidOption) {
				t.Fatalf("error = %v", err)
			}
		}
	})
}
