package sqlusers_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// GetTx sees what the transaction has not committed, under custom table names,
// and returns what Get does.
func TestGetTxUncommitted(t *testing.T) {
	t.Parallel()
	custom := sqlusers.WithTables(customTables())
	db := newDB(t, custom)
	e := newEnvOn(t, db, policy(), append(storeOptions(), custom)...)
	ctx := t.Context()
	a := e.user("carol", "viewer")
	e.group("team", []rbac.Role{"editor"}, a)
	want := e.get(a.ID)

	err := db.Tx(ctx, "app", func(tx *sqlitedb.Tx) error {
		got, err := e.svc.GetTx(ctx, tx, a.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("GetTx = %+v, want %+v", got, want)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE people SET disabled_at = 1 WHERE id = ?", a.ID); err != nil {
			return err
		}
		got, err = e.svc.GetTx(ctx, tx, a.ID)
		if err != nil {
			return err
		}
		if !got.Disabled || !slices.Equal(got.EffectiveRoles, []rbac.Role{"editor", "viewer"}) {
			t.Errorf("uncommitted: %+v", got)
		}
		return errBoom
	})
	if err == nil {
		t.Fatal("not rolled back")
	}
	if e.get(a.ID).Disabled {
		t.Error("GetTx committed the transaction")
	}
}

// The functions that run inside a write may read with GetTx.
func TestGetTxFromFunctions(t *testing.T) {
	t.Parallel()
	var svc *sqlusers.Service
	var target string
	seen := map[string]bool{}
	read := func(ctx context.Context, tx *sqlitedb.Tx, from string) error {
		if target == "" {
			return nil
		}
		a, err := svc.GetTx(ctx, tx, target)
		seen[from] = a.Disabled
		return err
	}
	record := func(ctx context.Context, tx *sqlitedb.Tx, _ sqlusers.Recorded) error {
		return read(ctx, tx, "record")
	}
	e := newEnvOn(t, newDB(t), policy(), append(storeOptions(), sqlusers.WithRecord(record))...)
	var err error
	svc, err = sqlusers.NewService(e.store, policy(), sqlusers.WithSessions(e.sessions), sqlusers.WithRBAC(e.engine),
		sqlusers.WithConfirm(func(ctx context.Context, tx *sqlitedb.Tx, _ sqlusers.Write) error {
			return read(ctx, tx, "confirm")
		}),
		sqlusers.WithRevoke(func(ctx context.Context, tx *sqlitedb.Tx, _, _ string) error {
			return read(ctx, tx, "revoke")
		}))
	must(t, err)
	a := e.user("carol")
	target = a.ID

	must(t, errOnly(svc.Update(t.Context(), a.ID, sqlusers.Change{Disabled: new(true)}, a.Version)))

	// WithConfirm runs before the change, the others after it.
	if want := map[string]bool{"confirm": false, "revoke": true, "record": true}; !reflect.DeepEqual(seen, want) {
		t.Errorf("seen = %v, want %v", seen, want)
	}
}
