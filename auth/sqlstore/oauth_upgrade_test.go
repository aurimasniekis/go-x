package sqlstore_test

import (
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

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

// lastOAuthSchema is OAuthSchema as published from v0.8 to v0.9, before
// repeated refresh tokens.
const lastOAuthSchema = `CREATE TABLE IF NOT EXISTS auth_oauth_clients (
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
    last_used_at          INTEGER NOT NULL,
    managed               INTEGER NOT NULL DEFAULT 0 CHECK (managed IN (0, 1)),
    scopes                TEXT    NOT NULL DEFAULT '[]'
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_clients_created ON auth_oauth_clients (created_at, id);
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
    id            TEXT    NOT NULL PRIMARY KEY,
    client_id     TEXT    NOT NULL,
    client_name   TEXT    NOT NULL,
    user_id       TEXT    NOT NULL,
    resource      TEXT    NOT NULL,
    scopes        TEXT    NOT NULL,
    no_refresh    INTEGER NOT NULL CHECK (no_refresh IN (0, 1)),
    payload       TEXT    NOT NULL,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    revoked_at    INTEGER NOT NULL,
    last_used_at  INTEGER NOT NULL DEFAULT 0,
    revoke_reason TEXT    NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_grants_client ON auth_oauth_grants (client_id, created_at, id);
CREATE INDEX IF NOT EXISTS auth_oauth_grants_created ON auth_oauth_grants (created_at, id);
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
    used_at    INTEGER NOT NULL,
    scope      TEXT    NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX IF NOT EXISTS auth_oauth_tokens_expires ON auth_oauth_tokens (expires_at);
`

// The headings of the README's OAuth migrations, oldest first.
const (
	managedMigration = "### Migrating the OAuth tables (managed clients and grants)"
	repeatMigration  = "### Migrating the OAuth tables (repeated refresh tokens)"
)

// oauthMigration returns the migration SQL the README publishes under heading.
func oauthMigration(t *testing.T, heading string) string {
	t.Helper()
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(readme), heading)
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

			for _, heading := range []string{managedMigration, repeatMigration} {
				if _, err := db.Write().ExecContext(ctx, rename.Replace(oauthMigration(t, heading))); err != nil {
					t.Fatalf("%s: %v", heading, err)
				}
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

// A database of the last released schema is refused until it is migrated, and
// no refresh token used before the migration becomes repeatable.
func TestOAuthRepeatMigration(t *testing.T) {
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

			// A server without the option writes the records, as the old
			// version did; only their old columns are copied.
			src := openOAuthDB(t)
			srv := oauthServer(t, sqlstore.OAuth[scope](src))
			refresh := func(a authorization, token string) (*oauth.TokenResponse, *oauth.Error) {
				return srv.Token(ctx, oauthIP, url.Values{
					"grant_type": {"refresh_token"}, "refresh_token": {token},
				}, a.clientAuth())
			}
			exchange := func(a authorization) *oauth.TokenResponse {
				res, oerr := srv.Token(ctx, oauthIP, a.exchange(), a.clientAuth())
				if oerr != nil {
					t.Fatal(oerr)
				}
				return res
			}
			spent := authorize(t, srv, "client_secret_basic")
			first := exchange(spent)
			second, oerr := refresh(spent, first.RefreshToken)
			if oerr != nil {
				t.Fatal(oerr)
			}
			unspent := authorize(t, srv, "client_secret_basic")
			kept := exchange(unspent)
			// A pending request gives the requests table a row.
			if err := sqlstore.OAuth[scope](src).PutRequest(ctx, []byte("pending"), oauth.PendingRequest{}); err != nil {
				t.Fatal(err)
			}

			db := openQuiet(t)
			if _, err := db.Write().ExecContext(ctx, rename.Replace(lastOAuthSchema)); err != nil {
				t.Fatal(err)
			}
			for i := range defaults {
				copyRows(t, src, db, defaults[i], names[i])
			}

			before := sqlMaster(t, db)
			for op, err := range map[string]error{
				"InstallOAuth": sqlstore.InstallOAuth(ctx, db, opt),
				"VerifyOAuth":  sqlstore.VerifyOAuth(ctx, db, opt),
			} {
				if !errors.Is(err, sqlitedb.ErrSchemaMismatch) ||
					!strings.Contains(err.Error(), "missing column parent_id") ||
					!strings.Contains(err.Error(), `"Migrating the OAuth tables" in the auth/sqlstore README`) {
					t.Errorf("%s on the old tables = %v, want ErrSchemaMismatch naming the migration", op, err)
				}
			}
			if after := sqlMaster(t, db); !slices.Equal(before, after) {
				t.Errorf("a failed InstallOAuth changed the database:\n%s\nwas:\n%s", after, before)
			}

			if _, err := db.Write().ExecContext(ctx, rename.Replace(oauthMigration(t, repeatMigration))); err != nil {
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
			used := column(t, db, "SELECT id FROM "+names[4]+" WHERE used_at <> 0")
			if len(used) != 1 {
				t.Fatalf("%d used tokens, want the one that was rotated", len(used))
			}
			// The server's clock has not moved, so only the missing window
			// stands against a repeat.
			ok, err := st.ClaimRepeat(ctx, used[0], oauthEpoch, oauthEpoch.Add(-oauth.RefreshRepeatOverlap), oauth.RefreshRepeatLimit)
			if err != nil || ok {
				t.Errorf("ClaimRepeat of a token used before the migration = %v, %v", ok, err)
			}

			srv = oauthServer(t, st, oauth.WithRefreshRepeat(time.Hour))
			if _, oerr := refresh(spent, first.RefreshToken); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
				t.Errorf("a token used before the migration = %v, want invalid_grant", oerr)
			}
			if _, err := srv.Authenticate(ctx, second.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
				t.Errorf("the grant of the reused token lives: %v", err)
			}
			// An unused one becomes repeatable from its first rotation.
			for _, what := range []string{"rotation", "repeat"} {
				if _, oerr := refresh(unspent, kept.RefreshToken); oerr != nil {
					t.Errorf("%s of a token unused at the migration: %v", what, oerr)
				}
			}
		})
	}
}
