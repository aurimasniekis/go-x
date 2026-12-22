package sqlstore_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// tableNames lists the tables of db.
func tableNames(t *testing.T, db *sqlitedb.DB) []string {
	t.Helper()
	rows, err := db.Read().QueryContext(t.Context(), `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}

func TestWithStores(t *testing.T) {
	t.Parallel()
	all := []string{
		sqlstore.DefaultAPITokensTable, sqlstore.DefaultLoginThrottleTable,
		sqlstore.DefaultOIDCStatesTable, sqlstore.DefaultSessionsTable,
	}
	tests := []struct {
		name string
		opts []sqlstore.Option
		want []string
	}{
		{"default", nil, all},
		{
			"every store",
			[]sqlstore.Option{sqlstore.WithStores(
				sqlstore.StoreLoginThrottle, sqlstore.StoreOIDCStates, sqlstore.StoreAPITokens, sqlstore.StoreSessions,
			)},
			all,
		},
		{
			"oidc states only",
			[]sqlstore.Option{sqlstore.WithStores(sqlstore.StoreOIDCStates)},
			[]string{sqlstore.DefaultOIDCStatesTable},
		},
		{
			"options add up and repeats are ignored",
			[]sqlstore.Option{
				sqlstore.WithStores(sqlstore.StoreSessions, sqlstore.StoreSessions),
				sqlstore.WithStores(sqlstore.StoreLoginThrottle),
			},
			[]string{sqlstore.DefaultLoginThrottleTable, sqlstore.DefaultSessionsTable},
		},
		{
			"custom name",
			[]sqlstore.Option{
				sqlstore.WithStores(sqlstore.StoreAPITokens),
				sqlstore.WithTables(sqlstore.Tables{APITokens: "app_tokens"}),
			},
			[]string{"app_tokens"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()

			installed := sqlitetest.Open(t, sqlitetest.Exempt("sqlstore.install"))
			if err := sqlstore.Install(ctx, installed, tt.opts...); err != nil {
				t.Fatalf("Install: %v", err)
			}
			if err := sqlstore.Verify(ctx, installed, tt.opts...); err != nil {
				t.Errorf("Verify after Install: %v", err)
			}
			if got := tableNames(t, installed); !slices.Equal(got, tt.want) {
				t.Errorf("Install made %v, want %v", got, tt.want)
			}

			script, err := sqlstore.SchemaFor(tt.opts...)
			if err != nil {
				t.Fatalf("SchemaFor: %v", err)
			}
			migrated := sqlitetest.Open(t)
			if _, err := migrated.Write().ExecContext(ctx, script); err != nil {
				t.Fatalf("run SchemaFor: %v", err)
			}
			if err := sqlstore.Verify(ctx, migrated, tt.opts...); err != nil {
				t.Errorf("Verify after SchemaFor: %v", err)
			}
			if got := tableNames(t, migrated); !slices.Equal(got, tt.want) {
				t.Errorf("SchemaFor made %v, want %v", got, tt.want)
			}
		})
	}
}

func TestWithStoresSubsetStore(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t, sqlitetest.Exempt("sqlstore.install"))
	only := sqlstore.WithStores(sqlstore.StoreOIDCStates)
	if err := sqlstore.Install(t.Context(), db, only); err != nil {
		t.Fatalf("Install: %v", err)
	}
	// The constructor accepts the same options, and the other tables are
	// still reported missing without them.
	if _, err := sqlstore.OIDCStates(db, only).Purge(t.Context(), oauthEpoch); err != nil {
		t.Errorf("Purge: %v", err)
	}
	if err := sqlstore.Verify(t.Context(), db); !errors.Is(err, sqlitedb.ErrTableMissing) {
		t.Errorf("Verify of all stores = %v, want ErrTableMissing", err)
	}
}

func TestWithStoresInvalid(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []sqlstore.Option
	}{
		{"no store", []sqlstore.Option{sqlstore.WithStores()}},
		{"no store besides a valid one", []sqlstore.Option{sqlstore.WithStores(sqlstore.StoreSessions), sqlstore.WithStores()}},
		{"zero store", []sqlstore.Option{sqlstore.WithStores(0)}},
		{"unknown store", []sqlstore.Option{sqlstore.WithStores(sqlstore.StoreLoginThrottle + 1)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := sqlitetest.Open(t)
			if err := sqlstore.Install(t.Context(), db, tt.opts...); !errors.Is(err, sqlstore.ErrInvalidOption) {
				t.Errorf("Install = %v, want ErrInvalidOption", err)
			}
			if err := sqlstore.Verify(t.Context(), db, tt.opts...); !errors.Is(err, sqlstore.ErrInvalidOption) {
				t.Errorf("Verify = %v, want ErrInvalidOption", err)
			}
			if _, err := sqlstore.SchemaFor(tt.opts...); !errors.Is(err, sqlstore.ErrInvalidOption) {
				t.Errorf("SchemaFor = %v, want ErrInvalidOption", err)
			}
			if got := tableNames(t, db); len(got) != 0 {
				t.Errorf("tables created: %v", got)
			}
		})
	}
}
