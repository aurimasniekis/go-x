package tokentest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

// base is the creation time of the first record of every check.
var base = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) //nolint:gochecknoglobals // constant time value

// Run checks the store returned by newStore against the [token.Store]
// contract, in subtests. newStore must return a new, empty store on each
// call, and should register its cleanup with t.Cleanup. scope returns a
// distinct sample scope for each i; scopes are compared with
// [reflect.DeepEqual] after a round trip, so it should return values the
// store reproduces exactly.
func Run[S any](t *testing.T, newStore func(t *testing.T) token.Store[S], scope func(i int) S) {
	t.Helper()
	s := suite[S]{newStore: newStore, scope: scope}
	checks := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"RoundTrip", s.roundTrip},
		{"ZeroValues", s.zeroValues},
		{"Duplicate", s.duplicate},
		{"NotFound", s.notFound},
		{"ByDigest", s.byDigest},
		{"Touch", s.touch},
		{"Revoke", s.revoke},
		{"RevokeCascade", s.revokeCascade},
		{"RevokeAgain", s.revokeAgain},
		{"RevokeReport", s.revokeReport},
		{"List", s.list},
		{"Secretless", s.secretless},
		{"ListCopies", s.listCopies},
		{"Concurrent", s.concurrent},
		{"Canceled", s.canceled},
		{"Update", s.update},
		{"PublicID", s.publicID},
	}
	for _, c := range checks {
		t.Run(c.name, c.fn)
	}
}

// suite holds the arguments of one Run.
type suite[S any] struct {
	newStore func(t *testing.T) token.Store[S]
	scope    func(i int) S
}

// publicID checks [token.PublicIDStore]; it skips stores without it.
func (s suite[S]) publicID(t *testing.T) {
	t.Helper()
	st, ok := s.newStore(t).(token.PublicIDStore[S])
	if !ok {
		t.Skip("store does not implement token.PublicIDStore")
	}
	r := s.record(1, "o", "")
	r.PublicID = "abcd2345"
	// Two records without an identifier must not collide.
	s.insert(t, st, r, s.record(2, "o", ""), s.record(3, "o", ""))

	got, err := st.ByPublicID(t.Context(), r.PublicID)
	if err != nil {
		t.Fatalf("ByPublicID: %v", err)
	}
	equal(t, "ByPublicID", got, r)
	equal(t, "Get", get[S](t, st, r.ID), r)
	all, err := st.List(t.Context(), token.Filter{OwnerID: "o"})
	if err != nil || len(all) != 3 {
		t.Fatalf("List = %d records, %v; want 3", len(all), err)
	}
	equal(t, "List", all[0], r)
	for _, id := range []string{"", "zzzz2345", "ABCD2345"} {
		if _, err := st.ByPublicID(t.Context(), id); !errors.Is(err, token.ErrNotFound) {
			t.Errorf("ByPublicID(%q) = %v, want ErrNotFound", id, err)
		}
	}

	again := s.record(4, "o", "")
	again.PublicID = r.PublicID
	if err := st.Insert(t.Context(), again, digest(4)); !errors.Is(err, token.ErrDuplicate) {
		t.Errorf("Insert with a stored public ID = %v, want ErrDuplicate", err)
	}
	if _, err := st.Get(t.Context(), again.ID); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("a refused Insert stored the record: Get = %v", err)
	}

	if err := st.Revoke(t.Context(), r.ID, base); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	got, err = st.ByPublicID(t.Context(), r.PublicID)
	if err != nil || !got.Revoked() {
		t.Errorf("ByPublicID of a revoked record = %+v, %v; want the revoked record", got, err)
	}
}

// record returns a sample record number i.
func (s suite[S]) record(i int, owner, parent string) token.Record[S] {
	return token.Record[S]{
		ID:        fmt.Sprintf("rec%03d", i),
		Name:      fmt.Sprintf("token %d", i),
		OwnerID:   owner,
		ParentID:  parent,
		Purpose:   fmt.Sprintf("purpose%d", i%3),
		Hint:      fmt.Sprintf("h%03d", i),
		Scope:     s.scope(i),
		CreatedAt: base.Add(time.Duration(i) * time.Second),
		ExpiresAt: base.Add(24 * time.Hour),
	}
}

// digest returns the sample digest of record i.
func digest(i int) []byte {
	return bytes.Repeat([]byte{byte(i), 0xa5}, 16)
}

// insert stores records, failing the test on error.
func (s suite[S]) insert(t *testing.T, st token.Store[S], recs ...token.Record[S]) {
	t.Helper()
	for _, r := range recs {
		var n int
		if _, err := fmt.Sscanf(r.ID, "rec%03d", &n); err != nil {
			t.Fatalf("bad sample id %q", r.ID)
		}
		if err := st.Insert(t.Context(), r, digest(n)); err != nil {
			t.Fatalf("Insert(%s): %v", r.ID, err)
		}
	}
}

// get loads one record, failing the test on error.
func get[S any](t *testing.T, st token.Store[S], id string) token.Record[S] {
	t.Helper()
	r, err := st.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("Get(%s): %v", id, err)
	}
	return r
}

func (s suite[S]) roundTrip(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	r := s.record(1, "owner1", "")
	r.CIDRs = []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16"), netip.MustParsePrefix("2001:db8:1::/48")}
	r.LastUsedAt = base.Add(time.Hour)
	r.LastUsedIP = netip.MustParseAddr("2001:db8:1::7")
	r.RevokedAt = base.Add(2 * time.Hour)
	parent := s.record(2, "owner1", "")
	child := s.record(3, "owner1", parent.ID)
	s.insert(t, st, r, parent, child)
	for _, want := range []token.Record[S]{r, parent, child} {
		equal(t, "Get", get(t, st, want.ID), want)
	}
}

func (s suite[S]) zeroValues(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	r := s.record(1, "", "")
	r.Name, r.Purpose, r.Hint, r.ExpiresAt = "", "", "", time.Time{}
	s.insert(t, st, r)
	got := get(t, st, r.ID)
	equal(t, "Get", got, r)
	if !got.ExpiresAt.IsZero() || !got.LastUsedAt.IsZero() || !got.RevokedAt.IsZero() || got.LastUsedIP.IsValid() || len(got.CIDRs) != 0 {
		t.Errorf("zero fields did not round-trip as unset: %+v", got)
	}
}

func (s suite[S]) duplicate(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	s.insert(t, st, s.record(1, "o", ""))
	again := s.record(1, "o", "")
	if err := st.Insert(t.Context(), again, digest(9)); !errors.Is(err, token.ErrDuplicate) {
		t.Errorf("Insert with a stored ID = %v, want ErrDuplicate", err)
	}
	other := s.record(2, "o", "")
	if err := st.Insert(t.Context(), other, digest(1)); !errors.Is(err, token.ErrDuplicate) {
		t.Errorf("Insert with a stored digest = %v, want ErrDuplicate", err)
	}
	if _, err := st.Get(t.Context(), other.ID); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("a refused Insert stored the record: Get = %v", err)
	}
}

func (s suite[S]) notFound(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	s.insert(t, st, s.record(1, "o", ""))
	ctx := t.Context()
	if _, err := st.Get(ctx, "missing"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("Get(missing) = %v, want ErrNotFound", err)
	}
	if _, err := st.ByDigest(ctx, digest(2)); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("ByDigest(unknown) = %v, want ErrNotFound", err)
	}
	if _, err := st.ByDigest(ctx, digest(1)[:31]); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("ByDigest(prefix of a stored digest) = %v, want ErrNotFound", err)
	}
	if err := st.Touch(ctx, "missing", base, netip.Addr{}, base); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("Touch(missing) = %v, want ErrNotFound", err)
	}
	if err := st.Revoke(ctx, "missing", base); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("Revoke(missing) = %v, want ErrNotFound", err)
	}
}

func (s suite[S]) byDigest(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	recs := []token.Record[S]{s.record(1, "a", ""), s.record(2, "b", ""), s.record(3, "c", "")}
	recs[2].RevokedAt = base
	s.insert(t, st, recs...)
	for i, want := range recs {
		got, err := st.ByDigest(t.Context(), digest(i+1))
		if err != nil {
			t.Fatalf("ByDigest(%d): %v", i+1, err)
		}
		equal(t, "ByDigest", got, want)
	}
}

func (s suite[S]) touch(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	r := s.record(1, "o", "")
	s.insert(t, st, r)
	ctx := t.Context()
	ip1 := netip.MustParseAddr("192.0.2.1")
	ip2 := netip.MustParseAddr("2001:db8::2")
	t1 := base.Add(time.Minute)
	steps := []struct {
		name     string
		at       time.Time
		ip       netip.Addr
		ifBefore time.Time
		wantAt   time.Time
		wantIP   netip.Addr
	}{
		{"first use is written", t1, ip1, t1.Add(-time.Minute), t1, ip1},
		{"within the interval is skipped", t1.Add(30 * time.Second), ip2, t1.Add(-30 * time.Second), t1, ip1},
		{"ifBefore equal to last use is skipped", t1.Add(time.Minute), ip2, t1, t1, ip1},
		{"after the interval is written", t1.Add(2 * time.Minute), ip2, t1.Add(time.Minute), t1.Add(2 * time.Minute), ip2},
		{"unknown address clears it", t1.Add(4 * time.Minute), netip.Addr{}, t1.Add(3 * time.Minute), t1.Add(4 * time.Minute), netip.Addr{}},
	}
	for i := range steps {
		step := &steps[i]
		if err := st.Touch(ctx, r.ID, step.at, step.ip, step.ifBefore); err != nil {
			t.Fatalf("%s: Touch: %v", step.name, err)
		}
		got := get(t, st, r.ID)
		if !got.LastUsedAt.Equal(step.wantAt) || got.LastUsedIP != step.wantIP {
			t.Errorf("%s: last use = %s from %v, want %s from %v", step.name, got.LastUsedAt, got.LastUsedIP, step.wantAt, step.wantIP)
		}
	}
	want := r
	want.LastUsedAt, want.LastUsedIP = t1.Add(4*time.Minute), netip.Addr{}
	equal(t, "Touch changed other fields", get(t, st, r.ID), want)
}

func (s suite[S]) revoke(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	r, other := s.record(1, "o", ""), s.record(2, "o", "")
	s.insert(t, st, r, other)
	ctx := t.Context()
	t1, t2 := base.Add(time.Hour), base.Add(2*time.Hour)
	if err := st.Revoke(ctx, r.ID, t1); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := st.Revoke(ctx, r.ID, t2); err != nil {
		t.Fatalf("second Revoke = %v, want nil", err)
	}
	want := r
	want.RevokedAt = t1
	equal(t, "revoked record", get(t, st, r.ID), want)
	equal(t, "unrelated record", get(t, st, other.ID), other)
}

func (s suite[S]) revokeCascade(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	// root -> mid -> leaf1, leaf2; mid -> sub -> deep; root2 separate;
	// leaf2 was revoked before.
	root := s.record(1, "o", "")
	mid := s.record(2, "o", root.ID)
	leaf1 := s.record(3, "o", mid.ID)
	leaf2 := s.record(4, "o", mid.ID)
	sub := s.record(5, "o", mid.ID)
	deep := s.record(6, "o", sub.ID)
	root2 := s.record(7, "o", "")
	early := base.Add(time.Minute)
	leaf2.RevokedAt = early
	s.insert(t, st, root, mid, leaf1, leaf2, sub, deep, root2)
	ctx := t.Context()
	t1 := base.Add(time.Hour)
	if err := st.Revoke(ctx, mid.ID, t1); err != nil {
		t.Fatalf("Revoke(mid): %v", err)
	}
	for _, c := range []struct {
		id   string
		want time.Time
	}{
		{root.ID, time.Time{}},
		{mid.ID, t1},
		{leaf1.ID, t1},
		{leaf2.ID, early},
		{sub.ID, t1},
		{deep.ID, t1},
		{root2.ID, time.Time{}},
	} {
		if got := get(t, st, c.id).RevokedAt; !got.Equal(c.want) {
			t.Errorf("after Revoke(mid): %s RevokedAt = %v, want %v", c.id, got, c.want)
		}
	}
	t2 := base.Add(2 * time.Hour)
	if err := st.Revoke(ctx, root.ID, t2); err != nil {
		t.Fatalf("Revoke(root): %v", err)
	}
	if got := get(t, st, root.ID).RevokedAt; !got.Equal(t2) {
		t.Errorf("root RevokedAt = %v, want %v", got, t2)
	}
	if got := get(t, st, deep.ID).RevokedAt; !got.Equal(t1) {
		t.Errorf("deep RevokedAt = %v, want the first revocation %v", got, t1)
	}
}

// revokeReport checks the optional [token.RevokeReporter] contract; it skips
// stores without it.
func (s suite[S]) revokeReport(t *testing.T) {
	t.Helper()
	st, ok := s.newStore(t).(token.RevokeReporter[S])
	if !ok {
		t.Skip("store does not implement token.RevokeReporter")
	}
	ctx := t.Context()
	root := s.record(1, "o", "")
	child := s.record(2, "o", root.ID)
	other := s.record(3, "o", "")
	s.insert(t, st, root, child, other)
	t1, t2 := base.Add(time.Hour), base.Add(2*time.Hour)
	report := func(what, id string, at time.Time, want bool) {
		t.Helper()
		got, err := st.RevokeReport(ctx, id, at)
		must(t, what, err)
		if got != want {
			t.Errorf("%s = %t, want %t", what, got, want)
		}
	}
	report("RevokeReport(child)", child.ID, t1, true)
	report("RevokeReport(child) again", child.ID, t2, false)
	report("RevokeReport(root) with a revoked child", root.ID, t2, true)
	report("RevokeReport(root) again", root.ID, t2, false)
	for id, want := range map[string]time.Time{root.ID: t2, child.ID: t1, other.ID: {}} {
		if got := get(t, st, id).RevokedAt; !got.Equal(want) {
			t.Errorf("%s: RevokedAt = %v, want %v", id, got, want)
		}
	}

	// A child stored after the cascade: the revoked parent still ends it.
	s.insert(t, st, s.record(4, "o", root.ID))
	report("RevokeReport(root) with a late child", root.ID, t2, true)

	ended, err := st.RevokeReport(ctx, "nope", t2)
	wantErr(t, "RevokeReport(unknown)", err, token.ErrNotFound)
	if ended {
		t.Error("RevokeReport(unknown) = true")
	}

	const n = 16
	var wg sync.WaitGroup
	var wins atomic.Int32
	for range n {
		wg.Go(func() {
			ok, err := st.RevokeReport(ctx, other.ID, t2)
			if err != nil {
				t.Errorf("concurrent RevokeReport: %v", err)
			}
			if ok {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if got := wins.Load(); got != 1 {
		t.Errorf("%d concurrent RevokeReport calls ended the token, want exactly 1", got)
	}
}

// revokeAgain checks that revoking an already revoked record still
// reaches its unrevoked descendants. That is how an application cleans up
// a child inserted while its parent was being revoked.
func (s suite[S]) revokeAgain(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	t0, t1 := base.Add(time.Hour), base.Add(2*time.Hour)
	root := s.record(1, "o", "")
	root.RevokedAt = t0
	mid := s.record(2, "o", root.ID) // revoked, with an unrevoked child below
	mid.RevokedAt = t0
	late := s.record(3, "o", root.ID) // inserted after the cascade
	deep := s.record(4, "o", mid.ID)
	s.insert(t, st, root, mid, late, deep)
	if err := st.Revoke(t.Context(), root.ID, t1); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	for _, c := range []struct {
		id   string
		want time.Time
	}{{root.ID, t0}, {mid.ID, t0}, {late.ID, t1}, {deep.ID, t1}} {
		if got := get(t, st, c.id).RevokedAt; !got.Equal(c.want) {
			t.Errorf("after re-revoking: %s RevokedAt = %v, want %v", c.id, got, c.want)
		}
	}
}

// concurrent runs Touch, Insert and List from many goroutines. It is meant for
// the race detector and for stores that read and then write: a duplicate
// digest or ID must be accepted exactly once, and a record's last use must
// be one complete write (time and address of the same call), never a mix.
func (s suite[S]) concurrent(t *testing.T) {
	t.Helper()
	const n = 16
	st := s.newStore(t)
	ctx := t.Context()
	r := s.record(1, "o", "")
	s.insert(t, st, r)

	var wg sync.WaitGroup
	touchAt := func(i int) time.Time { return base.Add(time.Hour + time.Duration(i)*time.Second) }
	touchIP := func(i int) netip.Addr { return netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)}) }
	sameDigest := make([]error, n)
	sameID := make([]error, n)
	for i := range n {
		wg.Go(func() {
			// All calls share the same ifBefore: only one may write.
			if err := st.Touch(ctx, r.ID, touchAt(i), touchIP(i), base.Add(time.Hour)); err != nil {
				t.Errorf("Touch: %v", err)
			}
		})
		wg.Go(func() {
			rec := s.record(100+i, "o", "")
			sameDigest[i] = st.Insert(ctx, rec, digest(77))
		})
		wg.Go(func() {
			rec := s.record(50, "o", "")
			sameID[i] = st.Insert(ctx, rec, digest(100+i))
		})
		wg.Go(func() {
			if _, err := st.List(ctx, token.Filter{}); err != nil {
				t.Errorf("List: %v", err)
			}
		})
	}
	wg.Wait()

	got := get(t, st, r.ID)
	ok := false
	for i := range n {
		if got.LastUsedAt.Equal(touchAt(i)) && got.LastUsedIP == touchIP(i) {
			ok = true
		}
	}
	if !ok {
		t.Errorf("concurrent Touch left a mixed or missing last use: %s from %v", got.LastUsedAt, got.LastUsedIP)
	}
	for name, errs := range map[string][]error{"same digest": sameDigest, "same ID": sameID} {
		var okCount int
		for _, err := range errs {
			switch {
			case err == nil:
				okCount++
			case !errors.Is(err, token.ErrDuplicate):
				t.Errorf("concurrent Insert with the %s: %v, want nil or ErrDuplicate", name, err)
			}
		}
		if okCount != 1 {
			t.Errorf("concurrent Insert with the %s succeeded %d times, want exactly once", name, okCount)
		}
	}
}

func (s suite[S]) list(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	a1 := s.record(1, "alice", "")
	b1 := s.record(2, "bob", "")
	a2 := s.record(3, "alice", a1.ID)
	a3 := s.record(4, "alice", a1.ID)
	a3.RevokedAt = base
	b2 := s.record(5, "bob", "")
	b2.CreatedAt = b1.CreatedAt // same time: ordered by ID
	// Insert out of order to check sorting.
	s.insert(t, st, b2, a3, a1, b1, a2)
	ids := func(recs []token.Record[S]) []string {
		out := []string{}
		for _, r := range recs {
			out = append(out, r.ID)
		}
		return out
	}
	cases := []struct {
		name   string
		filter token.Filter
		want   []string
	}{
		{"zero filter skips revoked", token.Filter{}, []string{a1.ID, b1.ID, b2.ID, a2.ID}},
		{"include revoked", token.Filter{IncludeRevoked: true}, []string{a1.ID, b1.ID, b2.ID, a2.ID, a3.ID}},
		{"owner", token.Filter{OwnerID: "alice"}, []string{a1.ID, a2.ID}},
		{"owner with revoked", token.Filter{OwnerID: "alice", IncludeRevoked: true}, []string{a1.ID, a2.ID, a3.ID}},
		{"parent", token.Filter{ParentID: a1.ID, IncludeRevoked: true}, []string{a2.ID, a3.ID}},
		{"owner and parent", token.Filter{OwnerID: "bob", ParentID: a1.ID}, []string{}},
		{"unknown owner", token.Filter{OwnerID: "carol"}, []string{}},
	}
	for _, c := range cases {
		got, err := st.List(t.Context(), c.filter)
		if err != nil {
			t.Fatalf("%s: List: %v", c.name, err)
		}
		if g := ids(got); !slices.Equal(g, c.want) {
			t.Errorf("%s: List = %v, want %v", c.name, g, c.want)
		}
	}
	got, err := st.List(t.Context(), token.Filter{OwnerID: "alice"})
	if err != nil || len(got) == 0 {
		t.Fatalf("List: %v", err)
	}
	equal(t, "List record", got[0], a1)
}

func (s suite[S]) listCopies(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	r := s.record(1, "o", "")
	r.CIDRs = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	s.insert(t, st, r)
	r.CIDRs[0] = netip.MustParsePrefix("198.51.100.0/24")
	got, err := st.List(t.Context(), token.Filter{})
	if err != nil || len(got) != 1 {
		t.Fatalf("List = %d records, %v", len(got), err)
	}
	got[0].CIDRs[0] = netip.MustParsePrefix("203.0.113.0/24")
	if c := get(t, st, r.ID).CIDRs; len(c) != 1 || c[0] != netip.MustParsePrefix("192.0.2.0/24") {
		t.Errorf("stored CIDRs changed through a caller's slice: %v", c)
	}
}

func (s suite[S]) canceled(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	r := s.record(1, "o", "")
	s.insert(t, st, r)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	calls := map[string]error{
		"Insert": st.Insert(ctx, s.record(2, "o", ""), digest(2)),
		"Touch":  st.Touch(ctx, r.ID, base, netip.Addr{}, base.Add(time.Hour)),
		"Revoke": st.Revoke(ctx, r.ID, base),
	}
	_, calls["Get"] = st.Get(ctx, r.ID)
	_, calls["ByDigest"] = st.ByDigest(ctx, digest(1))
	_, calls["List"] = st.List(ctx, token.Filter{})
	for name, err := range calls {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s with a canceled context = %v, want context.Canceled", name, err)
		}
	}
	equal(t, "record after canceled calls", get(t, st, r.ID), r)
}

// errUpdate is returned by the update callbacks of the Update check.
var errUpdate = errors.New("tokentest: update refused")

// update checks the optional [token.Updater] contract; it skips stores
// without it.
func (s suite[S]) update(t *testing.T) {
	t.Helper()
	st, ok := s.newStore(t).(token.Updater[S])
	if !ok {
		t.Skip("store does not implement token.Updater")
	}
	ctx := t.Context()
	r, other := s.record(1, "o", ""), s.record(2, "o", "")
	s.insert(t, st, r, other)
	newExp := base.Add(48 * time.Hour)
	err := st.Update(ctx, r.ID, func(p *token.Record[S]) error {
		equal(t, "record passed to fn", *p, r)
		p.Name, p.ExpiresAt = "renamed", newExp
		// Changes to other fields must not be saved.
		p.OwnerID, p.Purpose, p.Hint, p.RevokedAt = "x", "x", "x", base
		return nil
	})
	must(t, "Update", err)
	want := r
	want.Name, want.ExpiresAt = "renamed", newExp
	equal(t, "updated record", get(t, st, r.ID), want)
	equal(t, "unrelated record", get(t, st, other.ID), other)

	err = st.Update(ctx, r.ID, func(p *token.Record[S]) error {
		p.ExpiresAt = time.Time{}
		return nil
	})
	must(t, "Update to never expires", err)
	want.ExpiresAt = time.Time{}
	equal(t, "record that never expires", get(t, st, r.ID), want)
	byDigest, err := st.ByDigest(ctx, digest(1))
	must(t, "ByDigest after Update", err)
	equal(t, "ByDigest after Update", byDigest, want)

	err = st.Update(ctx, r.ID, func(p *token.Record[S]) error {
		p.Name = "discarded"
		return errUpdate
	})
	wantErr(t, "Update with a failing fn", err, errUpdate)
	equal(t, "record after a failing fn", get(t, st, r.ID), want)

	called := false
	err = st.Update(ctx, "nope", func(*token.Record[S]) error { called = true; return nil })
	wantErr(t, "Update(unknown)", err, token.ErrNotFound)
	if called {
		t.Error("Update(unknown) called fn")
	}

	must(t, "Revoke", st.Revoke(ctx, r.ID, base.Add(time.Hour)))
	err = st.Update(ctx, r.ID, func(p *token.Record[S]) error {
		if p.RevokedAt.IsZero() {
			t.Error("fn got a revoked record without RevokedAt")
		}
		p.Name = "after revoke"
		return nil
	})
	must(t, "Update of a revoked record", err)
	if got := get(t, st, r.ID); got.Name != "after revoke" || got.RevokedAt.IsZero() {
		t.Errorf("revoked record after Update = %+v", got)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	err = st.Update(cctx, other.ID, func(p *token.Record[S]) error { p.Name = "canceled"; return nil })
	wantErr(t, "Update with a canceled context", err, context.Canceled)
	equal(t, "record after canceled Update", get(t, st, other.ID), other)
}

// equal fails the test unless got and want hold the same values.
func equal[S any](t *testing.T, what string, got, want token.Record[S]) {
	t.Helper()
	var diffs []string
	check := func(field string, ok bool, g, w any) {
		if !ok {
			diffs = append(diffs, fmt.Sprintf("%s = %v, want %v", field, g, w))
		}
	}
	check("ID", got.ID == want.ID, got.ID, want.ID)
	check("Name", got.Name == want.Name, got.Name, want.Name)
	check("OwnerID", got.OwnerID == want.OwnerID, got.OwnerID, want.OwnerID)
	check("ParentID", got.ParentID == want.ParentID, got.ParentID, want.ParentID)
	check("Purpose", got.Purpose == want.Purpose, got.Purpose, want.Purpose)
	check("PublicID", got.PublicID == want.PublicID, got.PublicID, want.PublicID)
	check("Hint", got.Hint == want.Hint, got.Hint, want.Hint)
	check("Scope", reflect.DeepEqual(got.Scope, want.Scope), got.Scope, want.Scope)
	check("CIDRs", slices.Equal(got.CIDRs, want.CIDRs), got.CIDRs, want.CIDRs)
	check("CreatedAt", got.CreatedAt.Equal(want.CreatedAt), got.CreatedAt, want.CreatedAt)
	check("ExpiresAt", got.ExpiresAt.Equal(want.ExpiresAt), got.ExpiresAt, want.ExpiresAt)
	check("LastUsedAt", got.LastUsedAt.Equal(want.LastUsedAt), got.LastUsedAt, want.LastUsedAt)
	check("LastUsedIP", got.LastUsedIP == want.LastUsedIP, got.LastUsedIP, want.LastUsedIP)
	check("RevokedAt", got.RevokedAt.Equal(want.RevokedAt), got.RevokedAt, want.RevokedAt)
	for _, d := range diffs {
		t.Errorf("%s: %s: %s", what, want.ID, d)
	}
}

// secretless checks records stored with an empty digest and the Purpose
// filter.
func (s suite[S]) secretless(t *testing.T) {
	t.Helper()
	st := s.newStore(t)
	a, b, c := s.record(1, "o", ""), s.record(2, "o", ""), s.record(3, "o2", "")
	a.Purpose, b.Purpose, c.Purpose = "verify", "verify", "reset"
	a.Hint, b.Hint, c.Hint = "", "", ""
	for _, r := range []token.Record[S]{a, b, c} {
		must(t, "Insert without digest", st.Insert(t.Context(), r, nil))
	}
	for _, r := range []token.Record[S]{a, b, c} {
		equal(t, "Get", get(t, st, r.ID), r)
	}
	_, err := st.ByDigest(t.Context(), nil)
	wantErr(t, "ByDigest(nil)", err, token.ErrNotFound)
	_, err = st.ByDigest(t.Context(), []byte{})
	wantErr(t, "ByDigest(empty)", err, token.ErrNotFound)
	for _, tc := range []struct {
		name string
		f    token.Filter
		want []string
	}{
		{"purpose", token.Filter{Purpose: "verify"}, []string{a.ID, b.ID}},
		{"purpose and owner", token.Filter{Purpose: "reset", OwnerID: "o2"}, []string{c.ID}},
		{"no match", token.Filter{Purpose: "verify", OwnerID: "o2"}, nil},
	} {
		got, err := st.List(t.Context(), tc.f)
		must(t, "List "+tc.name, err)
		var ids []string
		for _, r := range got {
			ids = append(ids, r.ID)
		}
		if !slices.Equal(ids, tc.want) {
			t.Errorf("List %s = %v, want %v", tc.name, ids, tc.want)
		}
	}
}
