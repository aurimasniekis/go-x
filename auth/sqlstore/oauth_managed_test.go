package sqlstore_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// The client and grant administration changes commit and roll back with the
// caller's transaction.
func TestOAuthAdminTxRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openTxDB(t)
	st := sqlstore.OAuth[scope](db)
	client := oauth.Client{ID: "kept", Name: "before", Managed: true, CreatedAt: oauthEpoch}
	if err := errors.Join(st.InsertClient(ctx, client), st.PutGrant(ctx, oauth.Grant[scope]{ID: "g", ClientID: "kept"})); err != nil {
		t.Fatal(err)
	}
	change := func(tx *sqlitedb.Tx) error {
		renamed := client
		renamed.Name, renamed.Scopes = "after", []string{"read"}
		_, err := st.RevokeGrantsTx(ctx, tx, oauth.GrantSelector{ClientID: "kept"}, "why", oauthEpoch)
		return errors.Join(err,
			st.TouchGrantTx(ctx, tx, "g", oauthEpoch),
			st.UpdateClientTx(ctx, tx, renamed),
			st.InsertClientTx(ctx, tx, oauth.Client{ID: "new", Managed: true}),
			st.DeleteClientTx(ctx, tx, "kept"))
	}
	undone := errors.New("undone")
	err := db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
		if err := change(tx); err != nil {
			return err
		}
		return undone
	})
	if !errors.Is(err, undone) {
		t.Fatal(err)
	}
	c, err := st.Client(ctx, "kept")
	if err != nil || c.Name != "before" || c.Scopes != nil {
		t.Errorf("client after rollback = %+v, %v", c, err)
	}
	g, err := st.Grant(ctx, "g")
	if err != nil || !g.RevokedAt.IsZero() || !g.LastUsedAt.IsZero() || g.RevokeReason != "" {
		t.Errorf("grant after rollback = %+v, %v", g, err)
	}
	if _, err := st.Client(ctx, "new"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("inserted client after rollback: %v", err)
	}

	if err := db.Tx(ctx, "test", change); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Client(ctx, "kept"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("deleted client after commit: %v", err)
	}
	if g, err = st.Grant(ctx, "g"); err != nil || g.RevokeReason != "why" || g.LastUsedAt.IsZero() {
		t.Errorf("grant after commit = %+v, %v", g, err)
	}
}

// Database failures and damaged rows are errors, not empty results.
func TestOAuthAdminErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openOAuthDB(t)
	st := sqlstore.OAuth[scope](db)
	if err := errors.Join(
		st.PutClient(ctx, oauth.Client{ID: "c"}),
		st.PutGrant(ctx, oauth.Grant[scope]{ID: "g"}),
	); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, revokeErr := st.RevokeGrants(canceled, oauth.GrantSelector{GrantID: "g"}, "x", oauthEpoch)
	_, grantsErr := st.FindGrants(canceled, oauth.GrantFilter{})
	_, clientsErr := st.FindClients(canceled, oauth.ClientFilter{})
	if _, err := db.Write().ExecContext(ctx, `UPDATE auth_oauth_clients SET scopes = '{'`); err != nil {
		t.Fatal(err)
	}
	_, damagedErr := st.FindClients(ctx, oauth.ClientFilter{})
	for name, err := range map[string]error{
		"RevokeGrants": revokeErr, "FindGrants": grantsErr, "FindClients": clientsErr, "damaged scopes": damagedErr,
	} {
		if err == nil || errors.Is(err, oauth.ErrNotFound) {
			t.Errorf("%s = %v, want an error", name, err)
		}
	}
}
