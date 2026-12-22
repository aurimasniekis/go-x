package sqlstore_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestVerifyAfterInstall(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	if err := sqlstore.Verify(t.Context(), db); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if err := sqlstore.Install(t.Context(), db); err != nil {
		t.Fatalf("second Install: %v", err)
	}
	if err := sqlstore.Verify(t.Context(), db, sqlstore.WithTables(sqlstore.Tables{Sessions: "other"})); !errors.Is(err, sqlitedb.ErrTableMissing) {
		t.Errorf("Verify with other name = %v, want ErrTableMissing", err)
	}
}

func TestSchemaRunsAsIs(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	if _, err := db.Write().ExecContext(t.Context(), sqlstore.Schema); err != nil {
		t.Fatal(err)
	}
	if err := sqlstore.Verify(t.Context(), db); err != nil {
		t.Fatal(err)
	}
}

func TestInstallRejectsOldSchema(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	_, err := db.Write().ExecContext(t.Context(), `CREATE TABLE auth_sessions (id TEXT NOT NULL PRIMARY KEY, created_us INTEGER NOT NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	err = sqlstore.Install(t.Context(), db)
	if !errors.Is(err, sqlitedb.ErrSchemaMismatch) {
		t.Fatalf("Install = %v, want ErrSchemaMismatch", err)
	}
	if !strings.Contains(err.Error(), "auth_sessions") || !strings.Contains(err.Error(), "created_us") {
		t.Errorf("error does not name the table and column: %v", err)
	}
	// Install is atomic: nothing else was created.
	if err := sqlstore.Verify(t.Context(), db, sqlstore.WithTables(sqlstore.Tables{Sessions: "auth_sessions"})); !errors.Is(err, sqlitedb.ErrSchemaMismatch) {
		t.Errorf("Verify = %v, want ErrSchemaMismatch", err)
	}
	var n int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_master WHERE name = 'auth_api_tokens'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("auth_api_tokens exists after a failed Install: %d, %v", n, err)
	}
}

func TestCustomTables(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	ctx := t.Context()
	tb := sqlstore.Tables{Sessions: "app_sess", APITokens: "app_tok", OIDCStates: "app_oidc", LoginThrottle: "app_throttle"}
	opt := sqlstore.WithTables(tb)
	if err := sqlstore.Install(ctx, db, opt); err != nil {
		t.Fatal(err)
	}
	if err := sqlstore.Verify(ctx, db, opt); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Read().QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name LIKE 'auth\_%' ESCAPE '\'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("default-named objects exist: %d, %v", n, err)
	}
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	toks := sqlstore.Tokens[struct{}](db, opt)
	rec := token.Record[struct{}]{ID: "tok_a", Name: "old", OwnerID: "o", CreatedAt: at}
	if err := toks.Insert(ctx, rec, []byte("digest-a")); err != nil {
		t.Fatal(err)
	}
	exp := at.Add(time.Hour)
	if err := toks.Update(ctx, "tok_a", func(r *token.Record[struct{}]) error {
		r.Name, r.ExpiresAt, r.OwnerID = "new", exp, "changed"
		return nil
	}); err != nil {
		t.Fatalf("Update in custom table: %v", err)
	}
	if got, err := toks.Get(ctx, "tok_a"); err != nil || got.Name != "new" || !got.ExpiresAt.Equal(exp) || got.OwnerID != "o" {
		t.Errorf("after Update = %+v, %v", got, err)
	}
	m, err := session.NewManager(sqlstore.Sessions(db, opt))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Create(ctx, session.CreateInput{UserID: "u", Method: "password"}); err != nil {
		t.Fatal(err)
	}
	b := ratelimit.NewBackoff(sqlstore.Backoff(db, opt))
	if err := b.Fail(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlstore.Purge(ctx, db, at, sqlstore.PurgeOptions{Tables: tb}); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlstore.Purge(ctx, db, at, sqlstore.PurgeOptions{}); err == nil {
		t.Error("Purge with the default names succeeded on a database with custom names")
	}
	got, err := sqlstore.SchemaFor(opt)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"app_sess (", "app_sess_user ON app_sess", "app_tok_parent", "app_tok_public_id ON app_tok", "app_oidc_expires", "app_throttle ("} {
		if !strings.Contains(got, want) {
			t.Errorf("SchemaFor lacks %q", want)
		}
	}
	if strings.Contains(got, "auth_sessions") || strings.Contains(got, "auth_api_tokens") || strings.Contains(got, "auth_oidc") || strings.Contains(got, "auth_login") {
		t.Errorf("SchemaFor still has default names:\n%s", got)
	}
	if def, _ := sqlstore.SchemaFor(); def != sqlstore.Schema {
		t.Error("SchemaFor() differs from Schema")
	}
}

func TestInvalidTableNames(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	for name, tb := range map[string]sqlstore.Tables{
		"quote":     {Sessions: "a\"b"},
		"space":     {Sessions: "a b"},
		"digit":     {Sessions: "1a"},
		"duplicate": {Sessions: "same", APITokens: "SAME"},
	} {
		opt := sqlstore.WithTables(tb)
		if err := sqlstore.Install(t.Context(), db, opt); !errors.Is(err, sqlstore.ErrInvalidOption) {
			t.Errorf("%s: Install = %v, want ErrInvalidOption", name, err)
		}
		if _, err := sqlstore.SchemaFor(opt); !errors.Is(err, sqlstore.ErrInvalidOption) {
			t.Errorf("%s: SchemaFor = %v, want ErrInvalidOption", name, err)
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: Sessions did not panic", name)
				}
			}()
			sqlstore.Sessions(db, opt)
		}()
	}
}

func TestTimesAreMillisecondsAndBooleansChecked(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	at := time.Date(2030, 1, 2, 3, 4, 5, 123456789, time.UTC)
	s := session.Session{ID: "s1", UserID: "u", CreatedAt: at, LastSeenAt: at, ExpiresAt: at.Add(time.Hour), Limited: true, Data: map[string]string{}}
	if err := sqlstore.Sessions(db).Create(ctx, s, []byte("d"), []byte("c")); err != nil {
		t.Fatal(err)
	}
	var created, limited int64
	if err := db.Read().QueryRowContext(ctx, `SELECT created_at, limited FROM auth_sessions`).Scan(&created, &limited); err != nil {
		t.Fatal(err)
	}
	if created != at.UnixMilli() || limited != 1 {
		t.Errorf("created_at = %d, limited = %d; want %d, 1", created, limited, at.UnixMilli())
	}
	_, err := db.Write().ExecContext(ctx, `UPDATE auth_sessions SET limited = 2`)
	if err == nil || !sqlitedb.IsConstraint(err) {
		t.Errorf("limited = 2 gave %v, want a constraint error", err)
	}
	_, err = db.Write().ExecContext(ctx, `UPDATE auth_sessions SET created_at = 'x'`)
	if err == nil {
		t.Error("STRICT table accepted text in an INTEGER column")
	}
}

func TestIDs(t *testing.T) {
	t.Parallel()
	a, b := sqlstore.NewSessionID(), sqlstore.NewSessionID()
	if !strings.HasPrefix(a, "ses_") || len(a) != 4+26 || a != strings.ToLower(a) || a >= b {
		t.Errorf("session IDs %q, %q: want ses_ + 26 lowercase chars, increasing", a, b)
	}
	if id := sqlstore.NewTokenID(); !strings.HasPrefix(id, "tok_") || len(id) != 4+26 {
		t.Errorf("token ID %q", id)
	}
}
