package sqlstore_test

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// openUserFKDB returns a database holding sqlstore.Schema with a users table
// and the foreign keys an application may add in its own migrations:
// auth_sessions.user_id and auth_api_tokens.owner_id reference users(id) ON
// DELETE CASCADE. Foreign keys stay on, as sqlitedb.Open sets them.
func openUserFKDB(t *testing.T) *sqlitedb.DB {
	t.Helper()
	db := sqlitetest.Open(t)
	ddl := replaceOnce(t, sqlstore.Schema,
		"    user_id       TEXT    NOT NULL,",
		"    user_id       TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,")
	ddl = replaceOnce(t, ddl,
		"    owner_id     TEXT    NOT NULL,",
		"    owner_id     TEXT    NOT NULL REFERENCES users (id) ON DELETE CASCADE,")
	ddl = "CREATE TABLE users (id TEXT NOT NULL PRIMARY KEY, name TEXT NOT NULL) STRICT;\n" + ddl
	if _, err := db.Write().ExecContext(t.Context(), ddl); err != nil {
		t.Fatalf("create the tables with foreign keys: %v", err)
	}
	return db
}

// replaceOnce replaces old, which must occur exactly once in ddl, so that the
// test fails rather than quietly testing without the foreign key when the
// schema's text changes.
func replaceOnce(t *testing.T, ddl, old, next string) string {
	t.Helper()
	if n := strings.Count(ddl, old); n != 1 {
		t.Fatalf("schema has %d copies of %q, want 1: update the test's edit", n, old)
	}
	return strings.Replace(ddl, old, next, 1)
}

// TestVerifyAcceptsUserForeignKeys checks that Verify and VerifyOAuth ignore
// foreign keys, which they do not compare, and that the foreign keys are in
// the database.
func TestVerifyAcceptsUserForeignKeys(t *testing.T) {
	t.Parallel()
	db := openUserFKDB(t)
	ctx := t.Context()

	var fk int
	if err := db.Write().QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, %v; want 1", fk, err)
	}
	for _, tt := range []struct{ table, from string }{
		{"auth_sessions", "user_id"},
		{"auth_api_tokens", "owner_id"},
	} {
		var n int
		err := db.Read().QueryRowContext(ctx,
			`SELECT count(*) FROM pragma_foreign_key_list(?) WHERE "from" = ? AND "table" = 'users' AND "to" = 'id' AND on_delete = 'CASCADE'`,
			tt.table, tt.from).Scan(&n)
		if err != nil || n != 1 {
			t.Fatalf("%s.%s: foreign keys to users(id) ON DELETE CASCADE = %d, %v; want 1", tt.table, tt.from, n, err)
		}
	}
	if err := sqlstore.Verify(ctx, db); err != nil {
		t.Errorf("Verify with user foreign keys: %v", err)
	}
}

// TestStoresWithUserForeignKeys runs the session and token stores on a schema
// with user foreign keys: rows for known users are stored, rows for unknown
// users are refused, and deleting a user removes its sessions and tokens.
func TestStoresWithUserForeignKeys(t *testing.T) {
	t.Parallel()
	db := openUserFKDB(t)
	ctx := t.Context()
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

	if _, err := db.Write().ExecContext(ctx, `INSERT INTO users (id, name) VALUES ('u1', 'Ada'), ('u2', 'Grace')`); err != nil {
		t.Fatalf("insert users: %v", err)
	}
	sessions := sqlstore.Sessions(db)
	tokens := sqlstore.Tokens[scope](db)

	session1 := func(id, user string) session.Session {
		return session.Session{
			ID: id, UserID: user, Method: "password", AuthAt: at, MFAAt: at,
			CreatedAt: at, LastSeenAt: at, ExpiresAt: at.Add(time.Hour),
			IP: "192.0.2.10", UserAgent: "Example/1.0", Data: map[string]string{},
		}
	}
	token1 := func(id, owner string) token.Record[scope] {
		return token.Record[scope]{
			ID: id, Name: "ci", OwnerID: owner, Hint: "abcd",
			Scope: scope{Org: "acme", Roles: []string{"reader"}}, CreatedAt: at,
		}
	}

	if err := sessions.Create(ctx, session1("ses-u1", "u1"), []byte("digest-ses-u1"), []byte("csrf-ses-u1")); err != nil {
		t.Fatalf("Create session for u1: %v", err)
	}
	if err := sessions.Create(ctx, session1("ses-u2", "u2"), []byte("digest-ses-u2"), []byte("csrf-ses-u2")); err != nil {
		t.Fatalf("Create session for u2: %v", err)
	}
	if err := tokens.Insert(ctx, token1("tok-u1", "u1"), []byte("digest-tok-u1")); err != nil {
		t.Fatalf("Insert token for u1: %v", err)
	}
	if err := tokens.Insert(ctx, token1("tok-u2", "u2"), []byte("digest-tok-u2")); err != nil {
		t.Fatalf("Insert token for u2: %v", err)
	}

	got, _, err := sessions.ByDigest(ctx, []byte("digest-ses-u1"))
	if err != nil || got.UserID != "u1" {
		t.Fatalf("ByDigest = %+v, %v; want the session of u1", got, err)
	}
	gotTok, err := tokens.Get(ctx, "tok-u2")
	if err != nil || gotTok.OwnerID != "u2" {
		t.Fatalf("Get = %+v, %v; want the token of u2", gotTok, err)
	}

	// The foreign keys are enforced: rows for an unknown user are refused.
	if err := sessions.Create(ctx, session1("ses-ghost", "ghost"), []byte("digest-ses-ghost"), []byte("csrf-ghost")); err == nil {
		t.Error("Create session for an unknown user succeeded, want a foreign key error")
	}
	if err := tokens.Insert(ctx, token1("tok-ghost", "ghost"), []byte("digest-tok-ghost")); err == nil {
		t.Error("Insert token for an unknown owner succeeded, want a foreign key error")
	}

	if _, err := db.Write().ExecContext(ctx, `DELETE FROM users WHERE id = 'u1'`); err != nil {
		t.Fatalf("delete user u1: %v", err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM auth_sessions WHERE user_id = 'u1'`,
		`SELECT count(*) FROM auth_api_tokens WHERE owner_id = 'u1'`,
	} {
		var n int
		if err := db.Read().QueryRowContext(ctx, q).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s = %d, %v after the user was deleted; want 0 (ON DELETE CASCADE)", q, n, err)
		}
	}
	if _, _, err := sessions.ByDigest(ctx, []byte("digest-ses-u1")); err == nil {
		t.Error("ByDigest found the session of the deleted user u1")
	}
	if _, err := tokens.Get(ctx, "tok-u2"); err != nil {
		t.Errorf("Get of u2's token after deleting u1: %v", err)
	}
	if err := sqlstore.Verify(ctx, db); err != nil {
		t.Errorf("Verify after the stores ran: %v", err)
	}
}
