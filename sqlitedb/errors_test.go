package sqlitedb_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// codeError has a Code method like modernc.org/sqlite's *Error; the code may be
// extended (primary code in the low byte).
type codeError struct {
	code int
	msg  string
}

func (e codeError) Error() string { return e.msg }
func (e codeError) Code() int     { return e.code }

func TestClassify(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		err            error
		busy, conflict bool
	}{
		{"nil", nil, false, false},
		{"plain", errors.New("no such table: kv"), false, false},
		{"busy code", codeError{5, "x"}, true, false},
		{"busy snapshot extended code", codeError{5 | 2<<8, "x"}, true, false},
		{"locked code", codeError{6, "x"}, true, false},
		{"constraint unique extended code", codeError{2067, "x"}, false, true},
		{"code wins over message", codeError{1, "database is locked"}, false, false},
		{"busy message", errors.New("database is locked"), true, false},
		{"locked message", errors.New("database table is locked: kv"), true, false},
		{"busy name", errors.New("sqlite3: SQLITE_BUSY"), true, false},
		{"unique message", errors.New("UNIQUE constraint failed: kv.k"), false, true},
		{"fk message", errors.New("FOREIGN KEY constraint failed"), false, true},
		{"wrapped code", fmt.Errorf("sqlitedb: tx: %w", codeError{19, "x"}), false, true},
		{"joined", errors.Join(errors.New("a"), codeError{5, "x"}), true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sqlitedb.IsBusy(tt.err); got != tt.busy {
				t.Errorf("IsBusy = %v, want %v", got, tt.busy)
			}
			if got := sqlitedb.IsConstraint(tt.err); got != tt.conflict {
				t.Errorf("IsConstraint = %v, want %v", got, tt.conflict)
			}
		})
	}
}

func TestClassifyDriverErrors(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, "INSERT INTO kv (k, v) VALUES ('a', 1)"); err != nil {
		t.Fatal(err)
	}
	_, err := db.Write().ExecContext(ctx, "INSERT INTO kv (k, v) VALUES ('a', 2)")
	if !sqlitedb.IsConstraint(err) || sqlitedb.IsBusy(err) {
		t.Errorf("duplicate key error %v: IsConstraint=%v IsBusy=%v", err, sqlitedb.IsConstraint(err), sqlitedb.IsBusy(err))
	}
	_, err = db.Write().ExecContext(ctx, "INSERT INTO kv (k) VALUES ('b')")
	if !sqlitedb.IsConstraint(err) {
		t.Errorf("NOT NULL error %v: IsConstraint=false", err)
	}
}

// FuzzClassify checks that classification of arbitrary messages never panics,
// survives wrapping and agrees with a plain substring reference.
func FuzzClassify(f *testing.F) {
	for _, s := range []string{"", "database is locked", "DATABASE TABLE IS LOCKED", "CHECK constraint failed: x", "sqlite_busy", "ok"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, msg string) {
		err := errors.New(msg)
		lower := strings.ToLower(msg)
		wantBusy := strings.Contains(lower, "database is locked") || strings.Contains(lower, "database table is locked") ||
			strings.Contains(lower, "sqlite_busy") || strings.Contains(lower, "sqlite_locked")
		wantConstraint := strings.Contains(lower, "constraint failed") || strings.Contains(lower, "sqlite_constraint")
		if got := sqlitedb.IsBusy(err); got != wantBusy {
			t.Errorf("IsBusy(%q) = %v", msg, got)
		}
		if got := sqlitedb.IsConstraint(err); got != wantConstraint {
			t.Errorf("IsConstraint(%q) = %v", msg, got)
		}
		wrapped := fmt.Errorf("outer: %w", err)
		if sqlitedb.IsBusy(wrapped) != wantBusy || sqlitedb.IsConstraint(wrapped) != wantConstraint {
			t.Errorf("wrapping changed the classification of %q", msg)
		}
	})
}
