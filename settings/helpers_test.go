package settings_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/settings"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

type mail struct {
	Host    string            `json:"host"`
	Port    int               `json:"port"`
	TLS     bool              `json:"tls,omitempty"`
	Aliases map[string]string `json:"aliases,omitempty"`
}

func mailDefaults() mail {
	return mail{Host: "localhost", Port: 25, TLS: true, Aliases: map[string]string{"root": "admin"}}
}

func newKeyring(tb testing.TB) *keyring.Keyring {
	tb.Helper()
	kek, err := keyring.NewLocalWrapper(bytes.Repeat([]byte{7}, keyring.KEKSize))
	if err != nil {
		tb.Fatal(err)
	}
	kr, err := keyring.Load(context.Background(), keyring.NewMemoryStore(), kek, []keyring.Purpose{"settings"})
	if err != nil {
		tb.Fatal(err)
	}
	return kr
}

func newDB(tb testing.TB) *sqlitedb.DB {
	tb.Helper()
	db := sqlitetest.Open(tb, sqlitetest.Exempt("settings.install"))
	must(tb, settings.Install(context.Background(), db))
	return db
}

func must(tb testing.TB, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatal(err)
	}
}

func wantErr(tb testing.TB, err, target error) {
	tb.Helper()
	if !errors.Is(err, target) {
		tb.Fatalf("error = %v, want %v", err, target)
	}
}

func mailSection(tb testing.TB, kr *keyring.Keyring, opts ...settings.Option) *settings.Section[mail] {
	tb.Helper()
	opts = append([]settings.Option{settings.Secrets(kr.Sealer("settings"), "password", "token")}, opts...)
	s, err := settings.Define("mail", mailDefaults(), nil, opts...)
	must(tb, err)
	return s
}

// put runs one Put in its own transaction.
func put[T any](tb testing.TB, db *sqlitedb.DB, s *settings.Section[T], v T, secrets map[string]settings.SecretChange, ifVersion settings.Version) (settings.Result, error) {
	tb.Helper()
	var res settings.Result
	err := db.Tx(tb.Context(), "test.put", func(tx *sqlitedb.Tx) error {
		var err error
		res, err = s.Put(tb.Context(), tx, v, secrets, ifVersion)
		return err
	})
	return res, err
}

var errFault = errors.New("injected fault")

// faultQ fails every statement that contains match.
type faultQ struct {
	settings.Querier
	match string
}

func (f faultQ) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.Contains(query, f.match) {
		return nil, errFault
	}
	return f.Querier.ExecContext(ctx, query, args...)
}

func (f faultQ) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, f.match) {
		return nil, errFault
	}
	return f.Querier.QueryContext(ctx, query, args...)
}

func (f faultQ) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, f.match) {
		query = "SELECT * FROM injected_fault"
		args = nil
	}
	return f.Querier.QueryRowContext(ctx, query, args...)
}

type failingSealer struct{}

func (failingSealer) Seal(_, _ []byte) ([]byte, error) { return nil, errFault }
func (failingSealer) Open(_, _ []byte) ([]byte, error) { return nil, errFault }
