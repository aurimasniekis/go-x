package sqlusers_test

import (
	"encoding/json"
	"testing"

	"github.com/aurimasniekis/go-x/auth/sqlusers"
)

func TestAccountJSONEmailVerifiedAt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a, err := e.svc.Create(ctx, sqlusers.NewAccount{Username: "alice", Email: "a@example.com"})
	must(t, err)

	if _, ok := accountJSON(t, e.get(a.ID))["email_verified_at"]; ok {
		t.Fatal("an unverified account has the email_verified_at key")
	}
	must(t, e.store.MarkEmailVerified(ctx, a.ID, "a@example.com"))
	if _, ok := accountJSON(t, e.get(a.ID))["email_verified_at"]; !ok {
		t.Fatal("a verified account lacks the email_verified_at key")
	}
}

// accountJSON returns the top-level keys of a's JSON form.
func accountJSON(tb testing.TB, a sqlusers.Account) map[string]json.RawMessage {
	tb.Helper()
	b, err := json.Marshal(a)
	must(tb, err)
	var m map[string]json.RawMessage
	must(tb, json.Unmarshal(b, &m))
	return m
}
