package sqlkeystore_test

import (
	"context"
	"errors"
	"testing"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/keyring/keyringtest"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
	"github.com/aurimasniekis/go-x/sqlkeystore"
)

// openDB returns a new database with the key store's tables.
func openDB(t *testing.T) *sqlitedb.DB {
	t.Helper()
	db := sqlitetest.Open(t)
	if err := sqlkeystore.Install(t.Context(), db); err != nil {
		t.Fatalf("Install: %v", err)
	}
	return db
}

func TestKeyStore(t *testing.T) {
	t.Parallel()
	keyringtest.Run(t, func(t *testing.T) keyring.KeyStore {
		t.Helper()
		return sqlkeystore.New(openDB(t))
	})
}

func TestInstallIsIdempotent(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	if err := sqlkeystore.Install(t.Context(), db); err != nil {
		t.Fatalf("second Install: %v", err)
	}
	if err := sqlkeystore.Install(t.Context(), nil); !errors.Is(err, sqlkeystore.ErrInvalidOption) {
		t.Errorf("Install(nil) = %v, want ErrInvalidOption", err)
	}
}

func TestInstallCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := sqlkeystore.Install(ctx, sqlitetest.Open(t)); err == nil {
		t.Error("Install with a canceled context succeeded")
	}
}

func TestNewNilPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("New(nil) did not panic")
		}
	}()
	sqlkeystore.New(nil)
}

func TestCreateKeyVersionZero(t *testing.T) {
	t.Parallel()
	st := sqlkeystore.New(openDB(t))
	err := st.CreateKey(t.Context(), keyring.Key{Purpose: "field", WrapperID: "w", CreatedAt: time.Unix(1, 0)})
	if !errors.Is(err, keyring.ErrMalformed) {
		t.Errorf("CreateKey(version 0) = %v, want ErrMalformed", err)
	}
}

func TestKeysSurviveReopen(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	k := keyring.Key{Purpose: "field", Version: 1, WrapperID: "w", Wrapped: []byte{1, 2, 3}, CreatedAt: time.Unix(10, 0).UTC()}
	if err := sqlkeystore.New(db).CreateKey(t.Context(), k); err != nil {
		t.Fatal(err)
	}
	// A second Store over the same database sees the key.
	keys, err := sqlkeystore.New(db).Keys(t.Context())
	if err != nil || len(keys) != 1 || keys[0].Purpose != "field" || !keys[0].CreatedAt.Equal(k.CreatedAt) {
		t.Errorf("Keys = %+v, %v", keys, err)
	}
}
