package sqlmigrate_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/sqlmigrate"
)

func TestSchemaConstMatchesDefaultMigrator(t *testing.T) {
	t.Parallel()
	if got := mustNew(t, nil).Schema(); got != sqlmigrate.Schema {
		t.Errorf("Migrator.Schema() = %q, want the Schema const %q", got, sqlmigrate.Schema)
	}
	got, err := sqlmigrate.SchemaFor("schema_migrations")
	if err != nil || got != sqlmigrate.Schema {
		t.Errorf("SchemaFor(default) = %q, %v", got, err)
	}
	custom, err := sqlmigrate.SchemaFor("app_migrations")
	if err != nil || !strings.Contains(custom, "app_migrations") || !strings.HasSuffix(custom, "STRICT") {
		t.Errorf("SchemaFor(custom) = %q, %v", custom, err)
	}
	if _, err := sqlmigrate.SchemaFor("bad name"); !errors.Is(err, sqlmigrate.ErrInvalid) {
		t.Errorf("SchemaFor(bad) err = %v, want ErrInvalid", err)
	}
	if s := mustNew(t, nil, sqlmigrate.WithStrict(false)).Schema(); strings.Contains(s, "STRICT") || !strings.Contains(s, "BIGINT") {
		t.Errorf("non-strict Schema = %q", s)
	}
}

func TestInstallCreatesStrictTable(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	m := mustNew(t, nil, sqlmigrate.WithTable("app_migrations"))
	if err := m.Verify(t.Context(), db); !errors.Is(err, sqlmigrate.ErrSchema) {
		t.Fatalf("Verify on a missing table = %v, want ErrSchema", err)
	}
	for range 2 { // idempotent
		if err := m.Install(t.Context(), db); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Verify(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	var strict int
	if err := db.QueryRowContext(t.Context(), "SELECT strict FROM pragma_table_list('app_migrations')").Scan(&strict); err != nil || strict != 1 {
		t.Fatalf("strict = %d, %v; want a STRICT table", strict, err)
	}
	// A STRICT table refuses a text time.
	if _, err := db.ExecContext(t.Context(), "INSERT INTO app_migrations VALUES (1, 'x', '', 'yesterday')"); err == nil {
		t.Error("STRICT table accepted text in applied_at")
	}
}

func TestInstallRefusesOtherColumns(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"golang-migrate": "CREATE TABLE schema_migrations (version BIGINT NOT NULL PRIMARY KEY, dirty BOOLEAN NOT NULL)",
		"previous shape": "CREATE TABLE schema_migrations (version BIGINT NOT NULL PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, applied_at BIGINT NOT NULL)",
		"extra column":   "CREATE TABLE schema_migrations (version INTEGER NOT NULL PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, applied_at INTEGER NOT NULL, extra TEXT)",
	}
	for name, ddl := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t)
			if _, err := db.ExecContext(t.Context(), ddl); err != nil {
				t.Fatal(err)
			}
			m := mustNew(t, base())
			for label, err := range map[string]error{
				"Install": m.Install(t.Context(), db),
				"Verify":  m.Verify(t.Context(), db),
				"Up":      func() error { _, err := m.Up(t.Context(), db); return err }(),
				"Status":  func() error { _, err := m.Status(t.Context(), db); return err }(),
			} {
				if !errors.Is(err, sqlmigrate.ErrSchema) || !strings.Contains(err.Error(), "WithTable") {
					t.Errorf("%s err = %v, want ErrSchema pointing to WithTable", label, err)
				}
			}
			if tableExists(t, db, "users") {
				t.Error("a migration ran against the foreign table")
			}
		})
	}
}

func TestNonStrictVerify(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	m := mustNew(t, base(), sqlmigrate.WithStrict(false))
	if err := m.Verify(t.Context(), db); !errors.Is(err, sqlmigrate.ErrSchema) {
		t.Fatalf("Verify missing = %v", err)
	}
	if _, err := m.Up(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if err := m.Verify(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	other := openDB(t)
	if _, err := other.ExecContext(t.Context(), "CREATE TABLE schema_migrations (version BIGINT, dirty BOOLEAN)"); err != nil {
		t.Fatal(err)
	}
	if err := m.Verify(t.Context(), other); !errors.Is(err, sqlmigrate.ErrSchema) {
		t.Fatalf("Verify other columns = %v, want ErrSchema", err)
	}
}
