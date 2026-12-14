package sqlkeystore_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlkeystore"
)

// newKeyring returns a keyring over a store in db with the given purposes.
func newKeyring(t *testing.T, db *sqlitedb.DB, purposes ...keyring.Purpose) *keyring.Keyring {
	t.Helper()
	w, err := keyring.NewLocalWrapper(bytes.Repeat([]byte{7}, keyring.KEKSize))
	if err != nil {
		t.Fatal(err)
	}
	kr, err := keyring.Load(t.Context(), sqlkeystore.New(db), w, purposes)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return kr
}

// seedNotes creates a notes table and seals n rows into its body column.
func seedNotes(t *testing.T, db *sqlitedb.DB, kr *keyring.Keyring, n int) {
	t.Helper()
	exec(t, db, "CREATE TABLE notes (id TEXT PRIMARY KEY, body BLOB)")
	for i := range n {
		id := fmt.Sprintf("n%02d", i)
		sealed, err := kr.Seal("field", keyring.AAD("notes", "body", id), []byte("secret "+id))
		if err != nil {
			t.Fatal(err)
		}
		exec(t, db, "INSERT INTO notes VALUES (?, ?)", id, sealed)
	}
}

func exec(t *testing.T, db *sqlitedb.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

var notes = sqlkeystore.Column{Table: "notes", IDColumn: "id", BlobColumn: "body", Purpose: "field"}

func TestResealInBatches(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	kr := newKeyring(t, db, "field")
	seedNotes(t, db, kr, 5)
	cols := []sqlkeystore.Column{notes}

	usage, err := sqlkeystore.VersionsInUse(t.Context(), db, cols)
	if want := []sqlkeystore.Usage{{Purpose: "field", Version: 1, Count: 5}}; err != nil || !equalUsage(usage, want) {
		t.Fatalf("VersionsInUse before rotation = %v, %v; want %v", usage, err, want)
	}
	if _, err := kr.Rotate(t.Context(), "field"); err != nil {
		t.Fatal(err)
	}

	// Nothing is resealed beyond the batch size, and the report says so.
	rep, err := sqlkeystore.ResealColumns(t.Context(), db, kr, cols, 2)
	if err != nil {
		t.Fatalf("ResealColumns: %v", err)
	}
	want := []sqlkeystore.Usage{{Purpose: "field", Version: 1, Count: 3}, {Purpose: "field", Version: 2, Count: 2}}
	if rep.Resealed != 2 || rep.Done || !equalUsage(rep.InUse, want) {
		t.Fatalf("first report = %+v, want 2 resealed, not done, in use %v", rep, want)
	}
}

func TestResealResumesUntilDone(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	kr := newKeyring(t, db, "field")
	seedNotes(t, db, kr, 5)
	if _, err := kr.Rotate(t.Context(), "field"); err != nil {
		t.Fatal(err)
	}
	total, calls := 0, 0
	for {
		rep, err := sqlkeystore.ResealColumns(t.Context(), db, kr, []sqlkeystore.Column{notes}, 2)
		if err != nil {
			t.Fatal(err)
		}
		total += rep.Resealed
		calls++
		if rep.Done {
			if want := []sqlkeystore.Usage{{Purpose: "field", Version: 2, Count: 5}}; !equalUsage(rep.InUse, want) {
				t.Errorf("InUse = %v, want %v", rep.InUse, want)
			}
			break
		}
		if calls > 10 {
			t.Fatal("not done after 10 calls")
		}
	}
	if total != 5 || calls != 3 {
		t.Errorf("resealed %d values in %d calls, want 5 in 3", total, calls)
	}
	// The values still open with their row's AAD under the new version.
	var sealed []byte
	if err := db.Read().QueryRowContext(t.Context(), "SELECT body FROM notes WHERE id = 'n03'").Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	pt, err := kr.Open("field", keyring.AAD("notes", "body", "n03"), sealed)
	if v, _ := keyring.SealedVersion(sealed); err != nil || string(pt) != "secret n03" || v != 2 {
		t.Errorf("after reseal: version %d, %q, %v", v, pt, err)
	}
	// Once done, a further call changes nothing, and the old key retires.
	rep, err := sqlkeystore.ResealColumns(t.Context(), db, kr, []sqlkeystore.Column{notes}, 2)
	if err != nil || rep.Resealed != 0 || !rep.Done {
		t.Errorf("extra call = %+v, %v", rep, err)
	}
	if err := kr.Retire(t.Context(), "field", 1); err != nil {
		t.Errorf("Retire(1): %v", err)
	}
}

func TestResealIgnoresNullsAndEmpty(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	kr := newKeyring(t, db, "field")
	seedNotes(t, db, kr, 1)
	exec(t, db, "INSERT INTO notes VALUES ('null', NULL), ('empty', x'')")
	if _, err := kr.Rotate(t.Context(), "field"); err != nil {
		t.Fatal(err)
	}
	rep, err := sqlkeystore.ResealColumns(t.Context(), db, kr, []sqlkeystore.Column{notes}, 10)
	if err != nil || rep.Resealed != 1 || !rep.Done {
		t.Errorf("report = %+v, %v; want 1 resealed and done", rep, err)
	}
}

func TestResealIntegerIDsAndCustomAAD(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	kr := newKeyring(t, db, "field")
	exec(t, db, "CREATE TABLE ledger (rowid_ INTEGER PRIMARY KEY, secret BLOB)")
	aad := func(id string) []byte { return keyring.AAD("custom", id) }
	for i := 1; i <= 3; i++ {
		sealed, err := kr.Seal("field", aad(strconv.Itoa(i)), []byte("x"))
		if err != nil {
			t.Fatal(err)
		}
		exec(t, db, "INSERT INTO ledger VALUES (?, ?)", i, sealed)
	}
	if _, err := kr.Rotate(t.Context(), "field"); err != nil {
		t.Fatal(err)
	}
	col := sqlkeystore.Column{Table: "ledger", IDColumn: "rowid_", BlobColumn: "secret", Purpose: "field", AAD: aad}
	rep, err := sqlkeystore.ResealColumns(t.Context(), db, kr, []sqlkeystore.Column{col}, 10)
	if err != nil || rep.Resealed != 3 || !rep.Done {
		t.Errorf("report = %+v, %v; want 3 resealed", rep, err)
	}
}

func TestResealMultipleColumnsAndPurposes(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	kr := newKeyring(t, db, "field", "token")
	seedNotes(t, db, kr, 2)
	exec(t, db, "CREATE TABLE tokens (id TEXT PRIMARY KEY, secret BLOB)")
	sealed, err := kr.Seal("token", keyring.AAD("tokens", "secret", "t1"), []byte("tok"))
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, "INSERT INTO tokens VALUES ('t1', ?)", sealed)
	cols := []sqlkeystore.Column{notes, {Table: "tokens", IDColumn: "id", BlobColumn: "secret", Purpose: "token"}}

	if _, err := kr.Rotate(t.Context(), "field"); err != nil {
		t.Fatal(err)
	}
	rep, err := sqlkeystore.ResealColumns(t.Context(), db, kr, cols, 10)
	if err != nil || rep.Resealed != 2 || !rep.Done {
		t.Fatalf("report = %+v, %v", rep, err)
	}
	want := []sqlkeystore.Usage{{Purpose: "field", Version: 2, Count: 2}, {Purpose: "token", Version: 1, Count: 1}}
	if !equalUsage(rep.InUse, want) {
		t.Errorf("InUse = %v, want %v", rep.InUse, want)
	}
}

func TestResealConflictLeavesConcurrentUpdate(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	kr := newKeyring(t, db, "field")
	seedNotes(t, db, kr, 1)
	if _, err := kr.Rotate(t.Context(), "field"); err != nil {
		t.Fatal(err)
	}
	// The AAD function runs between the read and the write: change the row there.
	concurrent, err := kr.Seal("field", keyring.AAD("notes", "body", "n00"), []byte("newer")) // sealed with version 2
	if err != nil {
		t.Fatal(err)
	}
	changed := false
	col := notes
	col.AAD = func(id string) []byte {
		if !changed {
			changed = true
			exec(t, db, "UPDATE notes SET body = ? WHERE id = ?", concurrent, id)
		}
		return keyring.AAD("notes", "body", id)
	}
	rep, err := sqlkeystore.ResealColumns(t.Context(), db, kr, []sqlkeystore.Column{col}, 10)
	if err != nil || rep.Resealed != 0 || rep.Conflicts != 1 {
		t.Fatalf("report = %+v, %v; want 1 conflict", rep, err)
	}
	var got []byte
	if err := db.Read().QueryRowContext(t.Context(), "SELECT body FROM notes").Scan(&got); err != nil || !bytes.Equal(got, concurrent) {
		t.Errorf("concurrent update was overwritten: %v", err)
	}
}

func TestResealErrors(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	kr := newKeyring(t, db, "field")
	seedNotes(t, db, kr, 2)
	if _, err := kr.Rotate(t.Context(), "field"); err != nil {
		t.Fatal(err)
	}
	wrongAAD := notes
	wrongAAD.AAD = func(string) []byte { return []byte("wrong") }
	tests := []struct {
		name  string
		cols  []sqlkeystore.Column
		batch int
		want  error
	}{
		{"batch zero", []sqlkeystore.Column{notes}, 0, sqlkeystore.ErrInvalidOption},
		{"unknown purpose", []sqlkeystore.Column{{Table: "notes", IDColumn: "id", BlobColumn: "body", Purpose: "nope"}}, 1, keyring.ErrUnknownPurpose},
		{"wrong aad", []sqlkeystore.Column{wrongAAD}, 1, keyring.ErrDecrypt},
		{"no purpose", []sqlkeystore.Column{{Table: "notes", IDColumn: "id", BlobColumn: "body"}}, 1, sqlkeystore.ErrInvalidColumn},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := sqlkeystore.ResealColumns(t.Context(), db, kr, tt.cols, tt.batch); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := sqlkeystore.ResealColumns(t.Context(), nil, kr, nil, 1); !errors.Is(err, sqlkeystore.ErrInvalidOption) {
		t.Errorf("nil db: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := sqlkeystore.ResealColumns(ctx, db, kr, []sqlkeystore.Column{notes}, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

func TestInvalidIdentifiers(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	kr := newKeyring(t, db, "field")
	seedNotes(t, db, kr, 1)
	bad := []string{"", "1abc", "a b", "a;b", "a\"b", "notes; DROP TABLE notes", "a-b", "é", "x" + string(bytes.Repeat([]byte{'a'}, 64))}
	for _, name := range bad {
		for field, col := range map[string]sqlkeystore.Column{
			"table": {Table: name, IDColumn: "id", BlobColumn: "body", Purpose: "field"},
			"id":    {Table: "notes", IDColumn: name, BlobColumn: "body", Purpose: "field"},
			"blob":  {Table: "notes", IDColumn: "id", BlobColumn: name, Purpose: "field"},
		} {
			cols := []sqlkeystore.Column{notes, col}
			if _, err := sqlkeystore.ResealColumns(t.Context(), db, kr, cols, 1); !errors.Is(err, sqlkeystore.ErrInvalidColumn) {
				t.Errorf("ResealColumns with %s %q: %v", field, name, err)
			}
			if _, err := sqlkeystore.VersionsInUse(t.Context(), db, cols); !errors.Is(err, sqlkeystore.ErrInvalidColumn) {
				t.Errorf("VersionsInUse with %s %q: %v", field, name, err)
			}
		}
	}
	var n int
	if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM notes").Scan(&n); err != nil || n != 1 {
		t.Errorf("notes table damaged: %d, %v", n, err)
	}
}

func TestVersionsInUseMalformed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		value any
	}{
		{"short", []byte("short")},
		{"unknown format", append([]byte{0x09, 0, 0, 0, 1}, make([]byte, 40)...)},
		{"version zero", append([]byte{0x01, 0, 0, 0, 0}, make([]byte, 40)...)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t)
			exec(t, db, "CREATE TABLE notes (id TEXT PRIMARY KEY, body BLOB)")
			exec(t, db, "INSERT INTO notes VALUES ('a', ?)", tt.value)
			if _, err := sqlkeystore.VersionsInUse(t.Context(), db, []sqlkeystore.Column{notes}); !errors.Is(err, keyring.ErrMalformed) {
				t.Errorf("err = %v, want ErrMalformed", err)
			}
		})
	}
}

func TestVersionsInUseMissingTable(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	_, err := sqlkeystore.VersionsInUse(t.Context(), db, []sqlkeystore.Column{notes})
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		t.Errorf("err = %v, want a database error", err)
	}
	if _, err := sqlkeystore.VersionsInUse(t.Context(), nil, nil); !errors.Is(err, sqlkeystore.ErrInvalidOption) {
		t.Errorf("nil db: %v", err)
	}
}

func equalUsage(a, b []sqlkeystore.Usage) bool { return slices.Equal(a, b) }
