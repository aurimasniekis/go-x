package sqlusers_test

import (
	"os"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// The SQL of the migration guide runs against tables like the example's.
func TestMigrationGuide(t *testing.T) {
	t.Parallel()
	guide, err := os.ReadFile("docs/migrating.md")
	must(t, err)
	_, rest, _ := strings.Cut(string(guide), "```sql\n")
	script, _, ok := strings.Cut(rest, "```")
	if !ok {
		t.Fatal("no SQL in the guide")
	}
	db := newDB(t)
	ctx := t.Context()
	must(t, db.Tx(ctx, "migrate", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, `
			CREATE TABLE users (id TEXT PRIMARY KEY, username TEXT, display_name TEXT, password_hash TEXT,
				totp_secret BLOB, totp_enabled INTEGER, totp_last_step INTEGER, created_at INTEGER);
			CREATE TABLE identities (issuer TEXT, subject TEXT, user_id TEXT, created_at INTEGER);
			CREATE TABLE recovery_codes (id INTEGER PRIMARY KEY, user_id TEXT, digest BLOB, used_at INTEGER);
			CREATE TABLE grants (subject TEXT, role TEXT, domain TEXT);
			INSERT INTO users VALUES ('u1', 'Alice', 'Alice', 'hash', x'01', 1, 5, 1000);
			INSERT INTO identities VALUES ('https://idp.example', 's', 'u1', 1000);
			INSERT INTO recovery_codes VALUES (7, 'u1', x'02', 0);
			INSERT INTO grants VALUES ('u1', 'admin', 'app'), ('tok_1', 'admin', 'app');`+script)
		return err
	}))
	store := sqlusers.New(db, sqlusers.WithDomain("app"))
	u, err := store.UserByUsername(ctx, "alice")
	must(t, err)
	codes, err := store.UnusedRecoveryCodes(ctx, "u1")
	must(t, err)
	grants, err := store.LoadGrants(ctx)
	must(t, err)
	if u.ID != "u1" || !u.TOTPEnabled || len(codes) != 1 || codes[0].ID != "urc_7" || len(grants) != 1 || grants[0].Domain != "app" {
		t.Errorf("migrated: %v, codes %v, grants %v", u, codes, grants)
	}
}
