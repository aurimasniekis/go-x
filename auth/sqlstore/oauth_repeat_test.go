package sqlstore_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// openOAuthFile returns n stores on separate handles of one database file,
// which behave like separate processes.
func openOAuthFile(t *testing.T, n int) []*sqlstore.OAuthStore[scope] {
	t.Helper()
	path := filepath.Join(t.TempDir(), "oauth.db")
	stores := make([]*sqlstore.OAuthStore[scope], n)
	for i := range stores {
		db, err := sqlitedb.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if err := sqlstore.InstallOAuth(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		stores[i] = sqlstore.OAuth[scope](db)
	}
	return stores
}

// atOnce calls fn(0) to fn(n-1) at the same time and returns how many of the
// calls reported true. An error fails the test.
func atOnce(t *testing.T, n int, fn func(i int) (bool, error)) int {
	t.Helper()
	var (
		won   atomic.Int32
		wg    sync.WaitGroup
		start = make(chan struct{})
	)
	for i := range n {
		wg.Go(func() {
			<-start
			ok, err := fn(i)
			if err != nil {
				t.Errorf("call %d: %v", i, err)
			}
			if ok {
				won.Add(1)
			}
		})
	}
	close(start)
	wg.Wait()
	return int(won.Load())
}

// Parallel rotations, adoptions and claims on one database file keep their
// bounds: one first use, one adopted replacement and at most limit repeats,
// none of them after the adoption.
func TestOAuthRepeatAtomicAcrossDatabases(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	stores := openOAuthFile(t, 4)
	at, until := oauthEpoch.Add(time.Minute), oauthEpoch.Add(time.Hour)
	const calls, limit = 8, 3
	put := func(id string) {
		t.Helper()
		if err := stores[0].PutToken(ctx, []byte(id), oauth.TokenRecord{ID: id, Kind: oauth.KindRefresh, ExpiresAt: until}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(id string) oauth.TokenRecord {
		t.Helper()
		rec, err := stores[0].TokenByDigest(ctx, []byte(id))
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	for round := range 10 {
		// Claims alone: exactly limit of them succeed.
		alone := fmt.Sprint("alone-", round)
		put(alone)
		if n := atOnce(t, calls, func(i int) (bool, error) {
			return stores[i%len(stores)].RotateRefresh(ctx, alone, at, until)
		}); n != 1 {
			t.Fatalf("round %d: %d first uses, want 1", round, n)
		}
		claimed := atOnce(t, calls, func(i int) (bool, error) {
			return stores[i%len(stores)].ClaimRepeat(ctx, alone, at, at, limit)
		})
		if got := get(alone).Repeats; claimed != limit || got != limit {
			t.Fatalf("round %d: %d claims, Repeats %d, want %d", round, claimed, got, limit)
		}

		// Claims against adoptions: however they fall, one adoption wins,
		// the count matches the claims and none succeeds afterwards.
		raced := fmt.Sprint("raced-", round)
		put(raced)
		if _, err := stores[0].RotateRefresh(ctx, raced, at, until); err != nil {
			t.Fatal(err)
		}
		var claims, adoptions atomic.Int32
		atOnce(t, 2*calls, func(i int) (bool, error) {
			st := stores[(i/2)%len(stores)]
			if i%2 == 0 {
				// overlapFrom is after UsedAt, so the adoption stops claims.
				ok, err := st.ClaimRepeat(ctx, raced, at, at, limit)
				if ok {
					claims.Add(1)
				}
				return false, err
			}
			ok, err := st.AdoptReplacement(ctx, raced, fmt.Sprint("child-", i), at)
			if ok {
				adoptions.Add(1)
			}
			return false, err
		})
		rec := get(raced)
		if adoptions.Load() != 1 || rec.ReplacementID == "" || !rec.ReplacementUsedAt.Equal(at) {
			t.Fatalf("round %d: %d adoptions, record %+v", round, adoptions.Load(), rec)
		}
		if n := int(claims.Load()); n > limit || rec.Repeats != n {
			t.Fatalf("round %d: %d claims, Repeats %d, limit %d", round, n, rec.Repeats, limit)
		}
		if ok, err := stores[1].ClaimRepeat(ctx, raced, at, at, limit); err != nil || ok {
			t.Fatalf("round %d: claim after the adoption = %v, %v", round, ok, err)
		}
	}
}

// Every repeat operation changes the row it names and no other.
func TestOAuthRepeatChangesOneRow(t *testing.T) {
	t.Parallel()
	at, until := oauthEpoch.Add(time.Minute), oauthEpoch.Add(time.Hour)
	// The bystanders are in every state an operation would change.
	unused := oauth.TokenRecord{ID: "unused", Kind: oauth.KindRefresh, ExpiresAt: until}
	open := oauth.TokenRecord{ID: "open", Kind: oauth.KindRefresh, ExpiresAt: until, UsedAt: oauthEpoch, RepeatUntil: until}
	tests := []struct {
		name   string
		target oauth.TokenRecord
		call   func(ctx context.Context, st *sqlstore.OAuthStore[scope]) error
	}{
		{"RotateRefresh", oauth.TokenRecord{ID: "target"}, func(ctx context.Context, st *sqlstore.OAuthStore[scope]) error {
			_, err := st.RotateRefresh(ctx, "target", at, until)
			return err
		}},
		{"ClaimRepeat", oauth.TokenRecord{ID: "target", UsedAt: at, RepeatUntil: until}, func(ctx context.Context, st *sqlstore.OAuthStore[scope]) error {
			_, err := st.ClaimRepeat(ctx, "target", at, oauthEpoch, 1)
			return err
		}},
		{"AdoptReplacement", oauth.TokenRecord{ID: "target"}, func(ctx context.Context, st *sqlstore.OAuthStore[scope]) error {
			_, err := st.AdoptReplacement(ctx, "target", "child", at)
			return err
		}},
		{"MarkReplacementUsed", oauth.TokenRecord{ID: "target"}, func(ctx context.Context, st *sqlstore.OAuthStore[scope]) error {
			return st.MarkReplacementUsed(ctx, "target", "missing", at)
		}},
		{"MarkReplacementUsed token", oauth.TokenRecord{ID: "target"}, func(ctx context.Context, st *sqlstore.OAuthStore[scope]) error {
			return st.MarkReplacementUsed(ctx, "missing", "target", at)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openOAuthDB(t)
			st := sqlstore.OAuth[scope](db)
			for _, rec := range []oauth.TokenRecord{tt.target, unused, open} {
				if err := st.PutToken(ctx, []byte(rec.ID), rec); err != nil {
					t.Fatal(err)
				}
			}
			const others = `SELECT json_array(id, used_at, repeat_until, repeats, replacement_used_at, replacement_id)
				FROM auth_oauth_tokens WHERE (id = ?) = ? ORDER BY id`
			bystanders := column(t, db, others, "target", false)
			target := column(t, db, others, "target", true)
			if err := tt.call(ctx, st); err != nil {
				t.Fatal(err)
			}
			if got := column(t, db, others, "target", true); slices.Equal(got, target) {
				t.Errorf("the target is unchanged: %v", got)
			}
			if got := column(t, db, others, "target", false); !slices.Equal(got, bystanders) {
				t.Errorf("other rows = %v, were %v", got, bystanders)
			}
		})
	}
}

// Of 16 requests with one refresh token all are accepted, one as the first use
// and the others as repeats, with and without a transactor.
func TestOAuthRefreshRepeatParallel(t *testing.T) {
	t.Parallel()
	for name, transaction := range map[string]bool{"Plain": false, "Transactor": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openTxDB(t)
			var repeated atomic.Int32
			opts := []oauth.Option{
				oauth.WithRefreshRepeat(time.Hour),
				oauth.WithAudit(func(_ context.Context, e oauth.Event) {
					if e.Type == oauth.EventRefreshRepeated {
						repeated.Add(1)
					}
				}),
			}
			if transaction {
				opts = append(opts, oauth.WithTransactor(transactor(db)))
			}
			srv := oauthServer(t, sqlstore.OAuth[scope](db), opts...)
			a := authorize(t, srv, "")
			form := a.exchange()
			form.Set("client_id", a.reg.ClientID)
			first, oerr := srv.Token(ctx, oauthIP, form, nil)
			if oerr != nil {
				t.Fatal(oerr)
			}
			refresh := url.Values{
				"grant_type": {"refresh_token"}, "client_id": {a.reg.ClientID}, "refresh_token": {first.RefreshToken},
			}
			const calls = 16
			if n := atOnce(t, calls, func(int) (bool, error) {
				if _, oerr := srv.Token(ctx, oauthIP, refresh, nil); oerr != nil {
					return false, errors.New(oerr.Error())
				}
				return true, nil
			}); n != calls {
				t.Fatalf("%d requests accepted, want %d", n, calls)
			}
			if n := repeated.Load(); n != calls-1 {
				t.Errorf("%d refresh_repeated events, want %d", n, calls-1)
			}
		})
	}
}
