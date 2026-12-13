package sqlmigrate

import (
	"errors"
	"testing"
)

func TestIsMissingTable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		msg   string
		table string
		want  bool
	}{
		{"sqlite", "no such table: schema_migrations", "schema_migrations", true},
		{"postgres", `relation "schema_migrations" does not exist (SQLSTATE 42P01)`, "schema_migrations", true},
		{"postgres qualified", `relation "app.schema_migrations" does not exist`, "app.schema_migrations", true},
		{"mysql", "Error 1146: Table 'db.schema_migrations' doesn't exist", "schema_migrations", true},
		{"postgres column", `column "name" does not exist (SQLSTATE 42703)`, "schema_migrations", false},
		{"postgres column of table", `column schema_migrations.name does not exist`, "schema_migrations", false},
		{"sqlite column", "no such column: name", "schema_migrations", false},
		{"mysql column", "Error 1054: Unknown column 'name' in 'field list'", "schema_migrations", false},
		{"postgres database", `database "x" does not exist`, "schema_migrations", false},
		{"other table", "no such table: other", "schema_migrations", false},
		{"longer name", "no such table: schema_migrations_old", "schema_migrations", false},
		{"unrelated", "connection refused", "schema_migrations", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isMissingTable(errors.New(tc.msg), tc.table); got != tc.want {
				t.Errorf("isMissingTable(%q, %q) = %v, want %v", tc.msg, tc.table, got, tc.want)
			}
		})
	}
	if isMissingTable(nil, "t") {
		t.Error("nil error reported as missing table")
	}
}
