package sqlstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// oldTokenSchema is the token table of v0.5, before public_id.
//
//nolint:gosec // a table definition, not a credential
const oldTokenSchema = `CREATE TABLE auth_api_tokens (
	id TEXT NOT NULL PRIMARY KEY, digest BLOB UNIQUE, name TEXT NOT NULL, owner_id TEXT NOT NULL,
	parent_id TEXT NOT NULL, purpose TEXT NOT NULL, hint TEXT NOT NULL, scope TEXT NOT NULL, cidrs TEXT NOT NULL,
	created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, last_used_at INTEGER NOT NULL,
	last_used_ip TEXT NOT NULL, revoked_at INTEGER NOT NULL) STRICT`

// publicIDMigration is the migration SQL of the README.
const publicIDMigration = `BEGIN;
ALTER TABLE auth_api_tokens ADD COLUMN public_id TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS auth_api_tokens_public_id ON auth_api_tokens (public_id);
COMMIT;`

func TestPublicIDMigration(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t, sqlitetest.Exempt("sqlstore.install"))
	ctx := t.Context()
	for _, q := range []string{oldTokenSchema, `INSERT INTO auth_api_tokens VALUES
		('old', x'01', 'n', 'o', '', '', 'h', '{}', '', 1, 0, 0, '', 0)`} {
		if _, err := db.Write().ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	only := sqlstore.WithStores(sqlstore.StoreAPITokens)
	for name, err := range map[string]error{
		"Install": sqlstore.Install(ctx, db, only),
		"Verify":  sqlstore.Verify(ctx, db, only),
	} {
		if !errors.Is(err, sqlitedb.ErrSchemaMismatch) || !strings.Contains(err.Error(), "public_id") {
			t.Errorf("%s on the old table = %v, want ErrSchemaMismatch naming public_id", name, err)
		}
	}
	if _, err := db.Write().ExecContext(ctx, publicIDMigration); err != nil {
		t.Fatal(err)
	}
	if err := sqlstore.Install(ctx, db, only); err != nil {
		t.Fatalf("Install after the migration: %v", err)
	}

	st := sqlstore.Tokens[struct{}](db)
	old, err := st.Get(ctx, "old")
	if err != nil || old.PublicID != "" {
		t.Fatalf("old record = %+v, %v; want an empty PublicID", old, err)
	}
	rec := token.Record[struct{}]{ID: "a", PublicID: "abcd2345", CreatedAt: time.UnixMilli(2)}
	if err := st.Insert(ctx, rec, []byte("a")); err != nil {
		t.Fatal(err)
	}
	rec.ID = "b"
	if err := st.Insert(ctx, rec, []byte("b")); !errors.Is(err, token.ErrDuplicate) {
		t.Errorf("same PublicID = %v, want ErrDuplicate", err)
	}
	err = db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error { return st.InsertTx(ctx, tx, rec, []byte("b")) })
	if !errors.Is(err, token.ErrDuplicate) {
		t.Errorf("InsertTx with the same PublicID = %v, want ErrDuplicate", err)
	}
}

// The manager accepts a public identifier format on this store.
func TestPublicIDManager(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	m, err := token.NewManager[scope](token.MustPublicIDFormat("acme", "at"), sqlstore.Tokens[scope](db),
		token.WithClock(fixedClock()))
	if err != nil {
		t.Fatal(err)
	}
	_, rec, err := m.Issue(t.Context(), token.IssueInput[scope]{OwnerID: "alice", Name: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.FindByPublicID(t.Context(), rec.PublicID)
	if err != nil || got.ID != rec.ID || rec.PublicID == "" {
		t.Errorf("FindByPublicID(%q) = %+v, %v", rec.PublicID, got, err)
	}
}

func TestPurgeSessionRetention(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	const (
		day       = 24 * time.Hour
		retention = 10 * day
		idle      = day
	)
	st := sqlstore.Sessions(db)
	// Each session ended the given time ago, in one of three ways.
	for id, s := range map[string]session.Session{
		"live":        {LastSeenAt: now, ExpiresAt: now.Add(day)},
		"revoked-new": {LastSeenAt: now, ExpiresAt: now.Add(day), RevokedAt: now.Add(-9 * day)},
		"revoked-old": {LastSeenAt: now, ExpiresAt: now.Add(day), RevokedAt: now.Add(-retention)},
		"expired-new": {LastSeenAt: now, ExpiresAt: now.Add(-9 * day)},
		"expired-old": {LastSeenAt: now, ExpiresAt: now.Add(-retention)},
		"idle-new":    {LastSeenAt: now.Add(-idle - 9*day), ExpiresAt: now.Add(day)},
		"idle-old":    {LastSeenAt: now.Add(-idle - retention), ExpiresAt: now.Add(day)},
	} {
		s.ID, s.UserID, s.CreatedAt, s.Data = id, "u", now.Add(-30*day), map[string]string{}
		if err := st.Create(ctx, s, []byte(id), []byte("c")); err != nil {
			t.Fatal(err)
		}
	}
	opts := sqlstore.PurgeOptions{
		SessionIdle: idle, SessionRetention: retention,
		Stores: sqlstore.NewStoreSet(sqlstore.StoreSessions),
	}
	rep, err := sqlstore.Purge(ctx, db, now, opts)
	if err != nil || rep.Sessions != 3 {
		t.Fatalf("Purge = %+v, %v; want 3 sessions", rep, err)
	}
	for _, id := range []string{"live", "revoked-new", "expired-new", "idle-new"} {
		if _, err := st.ByID(ctx, id); err != nil {
			t.Errorf("ByID(%s) = %v, want it kept", id, err)
		}
	}

	// Without SessionIdle no session is deleted for idleness.
	rep, err = sqlstore.Purge(ctx, db, now.Add(2*day), sqlstore.PurgeOptions{
		SessionRetention: 100 * day, Stores: opts.Stores,
	})
	if err != nil || rep.Sessions != 0 {
		t.Errorf("Purge with a longer retention = %+v, %v; want nothing", rep, err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := sqlstore.Purge(canceled, db, now, opts); err == nil {
		t.Error("Purge with a canceled context succeeded")
	}
}

// A manager with retention, reauthentication and validation by ID works on
// this store.
func TestSessionManagerOptionalFeatures(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	m, err := session.NewManager(sqlstore.Sessions(db),
		session.WithClock(func() time.Time { return now }), session.WithRetention(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	tok, s, err := m.Create(ctx, session.CreateInput{UserID: "alice", Method: "password"})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	err = db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
		_, err := m.ReauthenticateTx(ctx, tx, tok, session.ReauthInput{Reauthenticated: true})
		return err
	})
	if err != nil {
		t.Fatalf("ReauthenticateTx: %v", err)
	}
	got, err := m.ValidateID(ctx, s.ID)
	if err != nil || !got.AuthAt.Equal(now) {
		t.Errorf("ValidateID = %+v, %v; want AuthAt %v", got, err, now)
	}
	if err := m.Revoke(ctx, tok, "logout"); err != nil {
		t.Fatal(err)
	}
	if n, err := m.Purge(ctx); err != nil || n != 0 {
		t.Errorf("Purge = %d, %v; want the revoked session kept", n, err)
	}
}
