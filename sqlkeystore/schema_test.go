package sqlkeystore_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
	"github.com/aurimasniekis/go-x/sqlkeystore"
)

func TestVerify(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	if err := sqlkeystore.Verify(t.Context(), db); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	empty := sqlitetest.Open(t)
	if err := sqlkeystore.Verify(t.Context(), empty); !errors.Is(err, sqlkeystore.ErrTableMissing) {
		t.Errorf("Verify(empty) = %v, want ErrTableMissing", err)
	}
	if err := sqlkeystore.Verify(t.Context(), nil); !errors.Is(err, sqlkeystore.ErrInvalidOption) {
		t.Errorf("Verify(nil) = %v, want ErrInvalidOption", err)
	}
}

func TestSchemaIsVerifiable(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	if _, err := db.Write().ExecContext(t.Context(), sqlkeystore.Schema); err != nil {
		t.Fatalf("exec Schema: %v", err)
	}
	if err := sqlkeystore.Verify(t.Context(), db); err != nil {
		t.Errorf("Verify after Schema: %v", err)
	}
}

func TestInstallRejectsOldTables(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ddl  string
		want string
	}{
		{"not strict", `CREATE TABLE keyring_keys (
    purpose TEXT NOT NULL, version INTEGER NOT NULL CHECK (version > 0), wrapper_id TEXT NOT NULL,
    wrapped BLOB, created_at INTEGER NOT NULL, retired_at INTEGER, PRIMARY KEY (purpose, version));
CREATE TABLE keyring_canary (id INTEGER NOT NULL PRIMARY KEY CHECK (id = 1), wrapper_id TEXT NOT NULL, wrapped BLOB NOT NULL)`, "STRICT"},
		{"other columns", "CREATE TABLE keyring_keys (id TEXT PRIMARY KEY)", "unexpected column"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := sqlitetest.Open(t)
			if _, err := db.Write().ExecContext(t.Context(), tt.ddl); err != nil {
				t.Fatalf("setup: %v", err)
			}
			err := sqlkeystore.Install(t.Context(), db)
			if !errors.Is(err, sqlkeystore.ErrSchemaMismatch) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Install = %v, want ErrSchemaMismatch mentioning %q", err, tt.want)
			}
		})
	}
}

func TestCustomTables(t *testing.T) {
	t.Parallel()
	tables := sqlkeystore.Tables{Keys: "app_keys", Canary: "app_canary"}
	db := sqlitetest.Open(t)
	if err := tables.Install(t.Context(), db); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if err := tables.Verify(t.Context(), db); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if err := sqlkeystore.Verify(t.Context(), db); !errors.Is(err, sqlkeystore.ErrTableMissing) {
		t.Errorf("default Verify = %v, want ErrTableMissing", err)
	}
	st := sqlkeystore.New(db, sqlkeystore.WithTables(tables))
	created := time.UnixMilli(1_700_000_000_123).UTC()
	k := keyring.Key{Purpose: "field", Version: 1, WrapperID: "w", Wrapped: []byte{1}, CreatedAt: created}
	if err := st.CreateKey(t.Context(), k); err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	var ms int64
	if err := db.Read().QueryRowContext(t.Context(), "SELECT created_at FROM app_keys").Scan(&ms); err != nil {
		t.Fatal(err)
	}
	if ms != 1_700_000_000_123 {
		t.Errorf("created_at = %d, want Unix milliseconds", ms)
	}
	keys, err := st.Keys(t.Context())
	if err != nil || len(keys) != 1 || !keys[0].CreatedAt.Equal(created) {
		t.Errorf("Keys = %v, %v", keys, err)
	}
}

func TestInvalidTableNames(t *testing.T) {
	t.Parallel()
	for _, tt := range []sqlkeystore.Tables{
		{},
		{Keys: "a b", Canary: "c"},
		{Keys: "k;drop", Canary: "c"},
		{Keys: "same", Canary: "SAME"},
	} {
		if _, err := sqlkeystore.SchemaFor(tt); !errors.Is(err, sqlkeystore.ErrInvalidOption) {
			t.Errorf("SchemaFor(%+v) = %v, want ErrInvalidOption", tt, err)
		}
		if err := tt.Install(t.Context(), sqlitetest.Open(t)); !errors.Is(err, sqlkeystore.ErrInvalidOption) {
			t.Errorf("Install(%+v) = %v, want ErrInvalidOption", tt, err)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("New with an invalid table name did not panic")
		}
	}()
	sqlkeystore.New(sqlitetest.Open(t), sqlkeystore.WithTables(sqlkeystore.Tables{Keys: "x y", Canary: "z"}))
}
