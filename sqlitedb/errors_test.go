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

func TestClassifyStorage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                       string
		err                        error
		full, io, corrupt, busyOrC bool
	}{
		{name: "nil"},
		{name: "plain", err: errors.New("no such table: kv")},
		{name: "full code", err: codeError{13, "x"}, full: true},
		{name: "full extended code", err: codeError{13 | 1<<8, "x"}, full: true},
		{name: "ioerr code", err: codeError{10, "x"}, io: true},
		{name: "ioerr extended code", err: codeError{10 | 13<<8, "x"}, io: true},
		{name: "cantopen code", err: codeError{14, "x"}, io: true},
		{name: "readonly code", err: codeError{8, "x"}, io: true},
		{name: "corrupt code", err: codeError{11, "x"}, corrupt: true},
		{name: "notadb code", err: codeError{26, "x"}, corrupt: true},
		{name: "busy code is none of them", err: codeError{5, "x"}, busyOrC: true},
		{name: "code wins over message", err: codeError{1, "database or disk is full"}},
		{name: "full message", err: errors.New("database or disk is full"), full: true},
		{name: "full name", err: errors.New("SQLITE_FULL"), full: true},
		{name: "io message", err: errors.New("disk I/O error"), io: true},
		{name: "cantopen message", err: errors.New("unable to open database file: out of memory (14)"), io: true},
		{name: "readonly message", err: errors.New("attempt to write a readonly database"), io: true},
		{name: "corrupt message", err: errors.New("database disk image is malformed"), corrupt: true},
		{name: "notadb message", err: errors.New("file is not a database"), corrupt: true},
		{name: "ErrCorrupt", err: fmt.Errorf("check: %w", sqlitedb.ErrCorrupt), corrupt: true},
		{name: "wrapped code", err: fmt.Errorf("sqlitedb: tx: %w", codeError{13, "x"}), full: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sqlitedb.IsFull(tt.err); got != tt.full {
				t.Errorf("IsFull = %v, want %v", got, tt.full)
			}
			if got := sqlitedb.IsIO(tt.err); got != tt.io {
				t.Errorf("IsIO = %v, want %v", got, tt.io)
			}
			if got := sqlitedb.IsCorrupt(tt.err); got != tt.corrupt {
				t.Errorf("IsCorrupt = %v, want %v", got, tt.corrupt)
			}
			if tt.busyOrC && !sqlitedb.IsBusy(tt.err) {
				t.Error("IsBusy = false")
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
