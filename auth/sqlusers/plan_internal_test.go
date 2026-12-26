package sqlusers

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// The last-administrator check runs under the write lock, so it starts from
// the holders of the role and does not scan the accounts.
func TestUsableAdminQueryPlan(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t, sqlitetest.TxMax(0))
	if err := Install(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Read().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+usableAdminQuery, "admin")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	got := plan.String()
	t.Log(got)
	for _, want := range []string{"SEARCH u USING", "auth_user_roles_role", "auth_group_roles_role"} {
		if !strings.Contains(got, want) {
			t.Errorf("the plan has no %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "SCAN u") {
		t.Errorf("the accounts are scanned:\n%s", got)
	}
}
