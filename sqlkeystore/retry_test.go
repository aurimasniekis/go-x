package sqlkeystore_test

import (
	"bytes"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
	"github.com/aurimasniekis/go-x/sqlkeystore"
)

// TestKeyListReadRetried makes the end of one key list read busy, after its
// rows were read, so that sqlitedb runs the transaction function again.
func TestKeyListReadRetried(t *testing.T) {
	t.Parallel()
	wrapper := func(t *testing.T, kek byte) keyring.KeyWrapper {
		t.Helper()
		w, err := keyring.NewLocalWrapper(bytes.Repeat([]byte{kek}, keyring.KEKSize))
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	purposes := []keyring.Purpose{"field", "token"}

	tests := []struct {
		name string
		run  func(t *testing.T, st *sqlkeystore.Store, busy func())
	}{
		{"Keys", func(t *testing.T, st *sqlkeystore.Store, busy func()) {
			t.Helper()
			busy()
			keys, err := st.Keys(t.Context())
			if err != nil {
				t.Fatalf("Keys: %v", err)
			}
			var got []keyring.Purpose
			for _, k := range keys {
				got = append(got, k.Purpose)
			}
			if !slices.Equal(got, purposes) {
				t.Errorf("Keys lists %v, want %v", got, purposes)
			}
		}},
		{"Load", func(t *testing.T, st *sqlkeystore.Store, busy func()) {
			t.Helper()
			busy()
			if _, err := keyring.Load(t.Context(), st, wrapper(t, 1), purposes); err != nil {
				t.Errorf("Load: %v", err)
			}
		}},
		{"RotateWrapper", func(t *testing.T, st *sqlkeystore.Store, busy func()) {
			t.Helper()
			busy()
			n, err := keyring.RotateWrapper(t.Context(), st, wrapper(t, 1), wrapper(t, 2))
			if err != nil || n != len(purposes) {
				t.Errorf("RotateWrapper = %d, %v, want %d, nil", n, err, len(purposes))
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var armed atomic.Bool
			db := sqlitetest.Open(t, sqlitetest.CommitFault(func(name string) error {
				if name == "sqlkeystore.keys" && armed.CompareAndSwap(true, false) {
					return sqlitetest.Busy()
				}
				return nil
			}), sqlitetest.With(sqlitedb.WithMaxAttempts(2)))
			if err := sqlkeystore.Install(t.Context(), db); err != nil {
				t.Fatalf("Install: %v", err)
			}
			st := sqlkeystore.New(db)
			if _, err := keyring.Load(t.Context(), st, wrapper(t, 1), purposes); err != nil {
				t.Fatalf("seed: %v", err)
			}
			tt.run(t, st, func() { armed.Store(true) })
			if armed.Load() {
				t.Error("no key list read was made busy")
			}
		})
	}
}
