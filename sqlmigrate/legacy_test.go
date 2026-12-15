package sqlmigrate_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlmigrate"
)

// exec runs statements or fails the test.
func exec(t *testing.T, db sqlmigrate.DB, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := db.ExecContext(t.Context(), s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func TestImportLegacyTimeShapes(t *testing.T) {
	t.Parallel()
	want := time.Date(2026, 3, 4, 5, 6, 7, 123_000_000, time.UTC)
	tests := []struct {
		name   string
		colDDL string
		value  string
		opts   []sqlmigrate.LegacyOption
	}{
		{"seconds", "INTEGER", "1772600767", nil}, // no ms: checked separately below
		{"milliseconds", "INTEGER", "1772600767123", nil},
		{"microseconds", "BIGINT", "1772600767123456", nil},
		{"nanoseconds", "INTEGER", "1772600767123456789", nil},
		{"text rfc3339", "TEXT", "'2026-03-04T05:06:07.123Z'", nil},
		{"text sql", "TEXT", "'2026-03-04 05:06:07.123'", nil},
		{"text zone", "TEXT", "'2026-03-04 06:06:07.123+01:00'", nil},
		{"text number", "TEXT", "'1772600767123'", nil},
		{"datetime", "DATETIME", "'2026-03-04 05:06:07.123'", nil},
		{"explicit unit", "INTEGER", "1772600767123", []sqlmigrate.LegacyOption{sqlmigrate.WithLegacyTimeUnit(sqlmigrate.UnitMilliseconds)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t)
			exec(t, db,
				"CREATE TABLE old_migrations (version INTEGER PRIMARY KEY, name TEXT, applied_at "+tc.colDDL+")",
				"INSERT INTO old_migrations VALUES (1, 'legacy_name', "+tc.value+")")
			m := mustNew(t, base())
			n, err := m.ImportLegacy(t.Context(), db, "old_migrations", tc.opts...)
			if err != nil || n != 1 {
				t.Fatalf("ImportLegacy = %d, %v", n, err)
			}
			st, err := m.Status(t.Context(), db)
			if err != nil {
				t.Fatal(err)
			}
			got := st.Applied[0].AppliedAt
			w := want
			if tc.name == "seconds" {
				w = want.Truncate(time.Second)
			}
			if !got.Equal(w) {
				t.Errorf("AppliedAt = %v, want %v", got, w)
			}
		})
	}
}

func TestImportLegacyRows(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	exec(t, db,
		"CREATE TABLE old (v INTEGER, label TEXT, at_us INTEGER)",
		"INSERT INTO old VALUES (1, 'x', 1700000000000000), (2, NULL, NULL), (7, 'only_old', 1700000000000000)")
	fixed := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	m := mustNew(t, base(), sqlmigrate.WithClock(func() time.Time { return fixed }))
	opts := []sqlmigrate.LegacyOption{sqlmigrate.WithLegacyColumns("v", "label", "at_us"), sqlmigrate.WithLegacyTimeUnit(sqlmigrate.UnitMicroseconds)}
	n, err := m.ImportLegacy(t.Context(), db, "old", opts...)
	if err != nil || n != 3 {
		t.Fatalf("ImportLegacy = %d, %v", n, err)
	}
	if n, err := m.ImportLegacy(t.Context(), db, "old", opts...); err != nil || n != 0 {
		t.Fatalf("second ImportLegacy = %d, %v; want idempotent", n, err)
	}
	st, err := m.Status(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Applied) != 3 {
		t.Fatalf("applied = %+v", st.Applied)
	}
	r1, r2, r7 := st.Applied[0], st.Applied[1], st.Applied[2]
	if r1.Name != "create_users" || r1.Checksum != sqlmigrate.Checksum(base()[0].SQL) || r1.AppliedAt.UnixMilli() != 1700000000000 {
		t.Errorf("r1 = %+v", r1)
	}
	if r2.Name != "create_notes" || !r2.AppliedAt.Equal(fixed) {
		t.Errorf("r2 = %+v, want known name and the clock for NULL", r2)
	}
	if r7.Name != "only_old" || r7.Checksum != "" {
		t.Errorf("r7 = %+v", r7)
	}
	// The next Up reports the unknown version rather than hiding it.
	if err := st.Err(); !errors.Is(err, sqlmigrate.ErrTooNew) {
		t.Errorf("Err = %v, want ErrTooNew", err)
	}
}

func TestImportLegacyAdoptsPreviousTable(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	exec(t, db,
		"CREATE TABLE schema_migrations (version BIGINT NOT NULL PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL, applied_at BIGINT NOT NULL)",
		"INSERT INTO schema_migrations VALUES (1, 'create_users', 'stale', 1700000000123456), (2, 'create_notes', 'stale', 1700000000123456), (3, 'index_email', '', 1700000000123456)")
	m := mustNew(t, base())
	if _, err := m.ImportLegacy(t.Context(), db, "schema_migrations"); !errors.Is(err, sqlmigrate.ErrInvalid) {
		t.Fatalf("importing the migrations table itself = %v, want ErrInvalid", err)
	}
	exec(t, db, "ALTER TABLE schema_migrations RENAME TO schema_migrations_old")
	if n, err := m.ImportLegacy(t.Context(), db, "schema_migrations_old"); err != nil || n != 3 {
		t.Fatalf("ImportLegacy = %d, %v", n, err)
	}
	res, err := m.Up(t.Context(), db)
	if err != nil || len(res.Applied) != 0 || res.To != 3 {
		t.Fatalf("Up = %+v, %v; want nothing to apply and no checksum refusal", res, err)
	}
	st, _ := m.Status(t.Context(), db)
	if st.Applied[0].AppliedAt.UnixMilli() != 1700000000123 {
		t.Errorf("AppliedAt = %v", st.Applied[0].AppliedAt)
	}
}

func TestImportLegacyErrors(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	m := mustNew(t, base())
	if _, err := m.ImportLegacy(t.Context(), db, "bad name"); !errors.Is(err, sqlmigrate.ErrInvalid) {
		t.Errorf("bad table = %v", err)
	}
	if _, err := m.ImportLegacy(t.Context(), db, "ok", sqlmigrate.WithLegacyColumns("v;", "", "")); !errors.Is(err, sqlmigrate.ErrInvalid) {
		t.Errorf("bad column = %v", err)
	}
	if _, err := m.ImportLegacy(t.Context(), db, "missing_table"); err == nil {
		t.Error("missing legacy table succeeded")
	}
	exec(t, db, "CREATE TABLE old (version INTEGER, name TEXT, applied_at TEXT)", "INSERT INTO old VALUES (1, 'x', 'last tuesday')")
	if n, err := m.ImportLegacy(t.Context(), db, "old"); err == nil || n != 0 {
		t.Errorf("unreadable time = %d, %v; want an error", n, err)
	}
	if st, _ := m.Status(t.Context(), db); len(st.Applied) != 0 {
		t.Errorf("a failed import recorded %+v", st.Applied)
	}
}
