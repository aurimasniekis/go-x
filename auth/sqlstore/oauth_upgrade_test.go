package sqlstore_test

import (
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// oldOAuthSchema is OAuthSchema as published from v0.4 to v0.7.
const oldOAuthSchema = `CREATE TABLE IF NOT EXISTS auth_oauth_clients (
    id                    TEXT    NOT NULL PRIMARY KEY,
    name                  TEXT    NOT NULL,
    uri                   TEXT    NOT NULL,
    redirect_uris         TEXT    NOT NULL,
    no_refresh            INTEGER NOT NULL CHECK (no_refresh IN (0, 1)),
    auth_method           TEXT    NOT NULL,
    secret_digest         BLOB,
    old_secret_digest     BLOB,
    old_secret_expires_at INTEGER NOT NULL,
    created_at            INTEGER NOT NULL,
    last_used_at          INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_clients_unused ON auth_oauth_clients (created_at, id) WHERE last_used_at = 0;
CREATE TABLE IF NOT EXISTS auth_oauth_requests (
    digest         BLOB    NOT NULL PRIMARY KEY,
    client_id      TEXT    NOT NULL,
    client_name    TEXT    NOT NULL,
    client_uri     TEXT    NOT NULL,
    client_source  TEXT    NOT NULL,
    no_refresh     INTEGER NOT NULL CHECK (no_refresh IN (0, 1)),
    redirect_uri   TEXT    NOT NULL,
    state          TEXT    NOT NULL,
    code_challenge TEXT    NOT NULL,
    scopes         TEXT    NOT NULL,
    resource       TEXT    NOT NULL,
    created_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_requests_expires ON auth_oauth_requests (expires_at);
CREATE TABLE IF NOT EXISTS auth_oauth_codes (
    digest         BLOB    NOT NULL PRIMARY KEY,
    grant_id       TEXT    NOT NULL,
    client_id      TEXT    NOT NULL,
    redirect_uri   TEXT    NOT NULL,
    code_challenge TEXT    NOT NULL,
    created_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL,
    used_at        INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_codes_expires ON auth_oauth_codes (expires_at);
CREATE TABLE IF NOT EXISTS auth_oauth_grants (
    id          TEXT    NOT NULL PRIMARY KEY,
    client_id   TEXT    NOT NULL,
    client_name TEXT    NOT NULL,
    user_id     TEXT    NOT NULL,
    resource    TEXT    NOT NULL,
    scopes      TEXT    NOT NULL,
    no_refresh  INTEGER NOT NULL CHECK (no_refresh IN (0, 1)),
    payload     TEXT    NOT NULL,
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    revoked_at  INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_grants_user ON auth_oauth_grants (user_id, created_at, id) WHERE revoked_at = 0;
CREATE INDEX IF NOT EXISTS auth_oauth_grants_expires ON auth_oauth_grants (expires_at);
CREATE INDEX IF NOT EXISTS auth_oauth_grants_revoked ON auth_oauth_grants (revoked_at) WHERE revoked_at <> 0;
CREATE TABLE IF NOT EXISTS auth_oauth_tokens (
    digest     BLOB    NOT NULL PRIMARY KEY,
    id         TEXT    NOT NULL UNIQUE,
    kind       TEXT    NOT NULL,
    grant_id   TEXT    NOT NULL,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    used_at    INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_tokens_expires ON auth_oauth_tokens (expires_at);
`

// oauthMigration returns the migration SQL the README publishes.
func oauthMigration(t *testing.T) string {
	t.Helper()
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(readme), "### Migrating the OAuth tables")
	_, block, fenced := strings.Cut(section, "```sql\n")
	block, _, closed := strings.Cut(block, "```")
	if !found || !fenced || !closed {
		t.Fatal("README.md has no OAuth migration SQL")
	}
	return block
}

// sqlMaster returns the SQL of every table and index of db, sorted by name.
func sqlMaster(t *testing.T, db *sqlitedb.DB) []string {
	t.Helper()
	return column(t, db, `SELECT name || ': ' || coalesce(sql, '') FROM sqlite_master ORDER BY name`)
}

// column returns the values of a query with one text column.
func column(t *testing.T, db *sqlitedb.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Read().QueryContext(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return out
}

// copyRows copies the rows of from in src to to in dst, taking the columns
// the destination has.
func copyRows(t *testing.T, src, dst *sqlitedb.DB, from, to string) {
	t.Helper()
	cols := column(t, dst, `SELECT name FROM pragma_table_info(?)`, to)
	rows, err := src.Read().QueryContext(t.Context(), "SELECT "+strings.Join(cols, ", ")+" FROM "+from)
	if err != nil {
		t.Fatal(err)
	}
	var all [][]any
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		all = append(all, vals)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	if len(all) == 0 {
		t.Fatalf("%s is empty: the migration is not tested with rows", from)
	}
	insert := "INSERT INTO " + to + " (" + strings.Join(cols, ", ") + ") VALUES (?" + strings.Repeat(", ?", len(cols)-1) + ")"
	for _, vals := range all {
		if _, err := dst.Write().ExecContext(t.Context(), insert, vals...); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOAuthMigration(t *testing.T) {
	t.Parallel()
	defaults := []string{"auth_oauth_clients", "auth_oauth_requests", "auth_oauth_codes", "auth_oauth_grants", "auth_oauth_tokens"}
	for name, names := range map[string][]string{
		"DefaultTables": defaults,
		"CustomTables":  {"app_clients", "app_requests", "app_codes", "app_grants", "app_tokens"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			opt := sqlstore.WithTables(sqlstore.Tables{
				OAuthClients: names[0], OAuthRequests: names[1], OAuthCodes: names[2],
				OAuthGrants: names[3], OAuthTokens: names[4],
			})
			var pairs []string
			for i := range defaults {
				pairs = append(pairs, defaults[i], names[i])
			}
			rename := strings.NewReplacer(pairs...)

			// Records as the old version wrote them: the old columns did not
			// change, so they are made here and copied into the old tables.
			src := openOAuthDB(t)
			srv := oauthServer(t, sqlstore.OAuth[scope](src))
			used := authorize(t, srv, "client_secret_basic")
			tokens, oerr := srv.Token(ctx, oauthIP, used.exchange(), used.clientAuth())
			if oerr != nil {
				t.Fatal(oerr)
			}
			waiting := authorize(t, srv, "client_secret_basic")
			if err := sqlstore.OAuth[scope](src).PutRequest(ctx, []byte("pending"), oauth.PendingRequest{ClientID: used.reg.ClientID}); err != nil {
				t.Fatal(err)
			}
			db := openQuiet(t)
			if _, err := db.Write().ExecContext(ctx, rename.Replace(oldOAuthSchema)); err != nil {
				t.Fatal(err)
			}
			for i := range defaults {
				copyRows(t, src, db, defaults[i], names[i])
			}

			// Unmigrated: refused, naming the columns, and left as it was.
			before := sqlMaster(t, db)
			for op, err := range map[string]error{
				"InstallOAuth": sqlstore.InstallOAuth(ctx, db, opt),
				"VerifyOAuth":  sqlstore.VerifyOAuth(ctx, db, opt),
			} {
				if !errors.Is(err, sqlitedb.ErrSchemaMismatch) ||
					!strings.Contains(err.Error(), "managed") || !strings.Contains(err.Error(), "scopes") {
					t.Errorf("%s on the old tables = %v, want ErrSchemaMismatch naming managed and scopes", op, err)
				}
			}
			if after := sqlMaster(t, db); !slices.Equal(before, after) {
				t.Errorf("a failed InstallOAuth changed the database:\n%s\nwas:\n%s", after, before)
			}

			if _, err := db.Write().ExecContext(ctx, rename.Replace(oauthMigration(t))); err != nil {
				t.Fatal(err)
			}
			if err := sqlstore.VerifyOAuth(ctx, db, opt); err != nil {
				t.Fatalf("VerifyOAuth after the migration: %v", err)
			}
			migrated := sqlMaster(t, db)
			if err := sqlstore.InstallOAuth(ctx, db, opt); err != nil {
				t.Fatalf("InstallOAuth after the migration: %v", err)
			}
			if after := sqlMaster(t, db); !slices.Equal(migrated, after) {
				t.Errorf("InstallOAuth changed a migrated database:\n%s\nwas:\n%s", after, migrated)
			}
			const indexes = `SELECT name FROM sqlite_master WHERE type = 'index' ORDER BY name`
			fresh := openOAuthDB(t, opt)
			if got, want := column(t, db, indexes), column(t, fresh, indexes); !slices.Equal(got, want) {
				t.Errorf("indexes after the migration = %v, want those of a new database %v", got, want)
			}

			st := sqlstore.OAuth[scope](db, opt)
			srv = oauthServer(t, st)
			c, err := st.Client(ctx, used.reg.ClientID)
			if err != nil || c.Managed || c.Scopes != nil || c.LastUsedAt.IsZero() {
				t.Errorf("old client = %+v, %v", c, err)
			}
			grants, err := st.FindGrants(ctx, oauth.GrantFilter{ActiveAt: oauthEpoch})
			if err != nil || len(grants) != 2 || grants[0].RevokeReason != "" || !grants[0].LastUsedAt.IsZero() {
				t.Errorf("old grants = %+v, %v", grants, err)
			}
			if _, err := srv.Authenticate(ctx, tokens.AccessToken); err != nil {
				t.Errorf("old access token: %v", err)
			}
			if _, oerr := srv.Token(ctx, oauthIP, url.Values{
				"grant_type": {"refresh_token"}, "refresh_token": {tokens.RefreshToken},
			}, used.clientAuth()); oerr != nil {
				t.Errorf("old refresh token: %v", oerr)
			}
			if _, oerr := srv.Token(ctx, oauthIP, waiting.exchange(), waiting.clientAuth()); oerr != nil {
				t.Errorf("old code: %v", oerr)
			}
		})
	}
}
