package revisions_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// newFollowed returns a store with the follower table, on a clock that the
// test moves.
func newFollowed(tb testing.TB, opts ...revisions.Option) (*revisions.Store, *sqlitedb.DB, *clock.Fake) {
	tb.Helper()
	db := openDB(tb)
	clk := clock.NewFake(epoch)
	for _, install := range []func(context.Context, *sqlitedb.DB, ...revisions.Option) error{
		revisions.Install, revisions.InstallFollowers,
	} {
		if err := install(tb.Context(), db, opts...); err != nil {
			tb.Fatal(err)
		}
	}
	s, err := revisions.New(db, append([]revisions.Option{revisions.WithClock(clk.Now)}, opts...)...)
	if err != nil {
		tb.Fatal(err)
	}
	return s, db, clk
}

// publish appends content to name and activates it.
func publish(tb testing.TB, s *revisions.Store, name, content string) revisions.Head {
	tb.Helper()
	var active int64
	_, h, err := s.Active(tb.Context(), name)
	switch {
	case err == nil:
		active = h.Number
	case !errors.Is(err, revisions.ErrNotActive):
		tb.Fatal(err)
	}
	return activate(tb, s, name, add(tb, s, name, content).Number, active)
}

// serving is the report of a follower that applied h.
func serving(id string, h revisions.Head) revisions.Follower {
	return revisions.Follower{ID: id, Name: h.Name, Sequence: h.Sequence, Digest: h.Digest, MaxAge: time.Minute}
}

func report(tb testing.TB, s *revisions.Store, f revisions.Follower) {
	tb.Helper()
	if err := s.Report(tb.Context(), f); err != nil {
		tb.Fatal(err)
	}
}

func ids(fs []revisions.Follower) string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.ID
	}
	return strings.Join(out, ",")
}

type groups struct{ applied, behind, silent, diverged string }

func wantGroups(tb testing.TB, s *revisions.Store, name string, sequence uint64, want groups) revisions.Convergence {
	tb.Helper()
	c, err := s.Converged(tb.Context(), name, sequence)
	if err != nil {
		tb.Fatal(err)
	}
	got := groups{ids(c.Applied), ids(c.Behind), ids(c.Silent), ids(c.Diverged)}
	if got != want || c.Name != name || c.Sequence != sequence {
		tb.Fatalf("Converged(%q, %d) = %+v, want %+v", name, sequence, got, want)
	}
	return c
}

// Applied, behind and silent follow from the clock of the store.
func TestConvergedAppliedBehindSilent(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	first := publish(t, s, "rules", "v1")
	second := publish(t, s, "rules", "v2")
	wantGroups(t, s, "rules", second.Sequence, groups{})

	applied := serving("applied", second)
	old := serving("old", first)
	old.Error = "v2 did not compile"
	old.ConfirmedAt = epoch.Add(time.Hour) // the follower cannot set it
	pending := serving("pending", second)
	pending.Pending = 2
	none := revisions.Follower{ID: "none", Name: "rules", MaxAge: time.Minute}
	brief := serving("brief", first)
	brief.MaxAge = 10*time.Second - time.Microsecond // rounded up to 10s
	for _, f := range []revisions.Follower{applied, old, pending, none, brief} {
		report(t, s, f)
	}
	c := wantGroups(t, s, "rules", second.Sequence, groups{applied: "applied", behind: "brief,none,old,pending"})
	o := c.Behind[2]
	if o.Error != old.Error || !o.ConfirmedAt.Equal(clk.Now()) || o.Sequence != first.Sequence || o.Digest != first.Digest ||
		o.Name != "rules" || o.MaxAge != time.Minute || c.Behind[3].Pending != 2 || c.Behind[0].MaxAge != 10*time.Second {
		t.Fatalf("stored followers: %+v", c.Behind)
	}
	// An older sequence is served by more of them.
	wantGroups(t, s, "rules", first.Sequence, groups{applied: "applied,brief,old", behind: "none,pending"})

	clk.Advance(10 * time.Second) // brief is as old as its maximum age
	wantGroups(t, s, "rules", second.Sequence, groups{applied: "applied", behind: "brief,none,old,pending"})
	clk.Advance(time.Millisecond)
	wantGroups(t, s, "rules", second.Sequence, groups{applied: "applied", behind: "none,old,pending", silent: "brief"})

	clk.Advance(time.Minute)
	report(t, s, applied)
	wantGroups(t, s, "rules", second.Sequence, groups{applied: "applied", silent: "brief,none,old,pending"})

	// A clock that went back does not make anyone silent.
	clk.Set(epoch.Add(-time.Hour))
	wantGroups(t, s, "rules", second.Sequence, groups{applied: "applied", behind: "brief,none,old,pending"})
}

// A follower ahead of the store, or with another document under its sequence,
// is never counted as applied.
func TestConvergedDiverged(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	head := publish(t, s, "rules", "v1")

	ahead := serving("ahead", head)
	ahead.Sequence = head.Sequence + 5
	other := serving("other", head)
	other.Digest = "sha256:" + strings.Repeat("0", 64)
	for _, f := range []revisions.Follower{ahead, other, serving("same", head)} {
		report(t, s, f)
	}
	c := wantGroups(t, s, "rules", head.Sequence, groups{applied: "same", behind: "ahead,other", diverged: "ahead,other"})
	wantDone(t, c, false, false)
	clk.Advance(time.Hour)
	c = wantGroups(t, s, "rules", head.Sequence, groups{silent: "ahead,other,same", diverged: "ahead,other"})
	wantDone(t, c, false, true)
}

func TestReportReplacesAndForget(t *testing.T) {
	t.Parallel()
	s, db, _ := newFollowed(t)
	first := publish(t, s, "rules", "v1")
	report(t, s, serving("a", first))
	second := publish(t, s, "rules", "v2")
	report(t, s, serving("a", second))
	wantGroups(t, s, "rules", second.Sequence, groups{applied: "a"})

	ctx := t.Context()
	for range 2 {
		if err := s.Forget(ctx, "rules", "a"); err != nil {
			t.Fatal(err)
		}
	}
	wantGroups(t, s, "rules", second.Sequence, groups{})

	// Both in the caller's transaction, rolled back together.
	errBack := errors.New("back")
	err := db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
		if err := s.ReportTx(ctx, tx, serving("b", second)); err != nil {
			return err
		}
		if err := s.ForgetTx(ctx, tx, "rules", "b"); err != nil {
			return err
		}
		if err := s.ReportTx(ctx, tx, serving("c", second)); err != nil {
			return err
		}
		return errBack
	})
	if !errors.Is(err, errBack) {
		t.Fatal(err)
	}
	wantGroups(t, s, "rules", second.Sequence, groups{})
}

func TestFollowerArguments(t *testing.T) {
	t.Parallel()
	s, db, _ := newFollowed(t)
	ctx := t.Context()
	ok := serving("a", publish(t, s, "rules", "v1"))
	tests := map[string]func(*revisions.Follower){
		"name":                    func(f *revisions.Follower) { f.Name = "a b" },
		"no name":                 func(f *revisions.Follower) { f.Name = "" },
		"id":                      func(f *revisions.Follower) { f.ID = "" },
		"long id":                 func(f *revisions.Follower) { f.ID = strings.Repeat("a", 129) },
		"sequence":                func(f *revisions.Follower) { f.Sequence = 1 << 63 },
		"digest without sequence": func(f *revisions.Follower) { f.Sequence = 0 },
		"sequence without digest": func(f *revisions.Follower) { f.Digest = "" },
		"digest":                  func(f *revisions.Follower) { f.Digest = "sha256:xyz" },
		"pending":                 func(f *revisions.Follower) { f.Pending = -1 },
		"no maximum age":          func(f *revisions.Follower) { f.MaxAge = 0 },
		"maximum age":             func(f *revisions.Follower) { f.MaxAge = revisions.MaxFollowerAge + 1 },
		"long error":              func(f *revisions.Follower) { f.Error = strings.Repeat("a", revisions.MaxFollowerErrorSize+1) },
		"error that is not UTF-8": func(f *revisions.Follower) { f.Error = "\xff" },
	}
	for name, change := range tests {
		f := ok
		change(&f)
		if err := s.Report(ctx, f); !errors.Is(err, revisions.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"report in a DB":      s.ReportTx(ctx, db.Write(), ok),
		"report nil Querier":  s.ReportTx(ctx, nil, ok),
		"forget in a DB":      s.ForgetTx(ctx, db.Write(), "rules", "a"),
		"forget invalid name": s.Forget(ctx, "a b", "a"),
		"forget invalid id":   s.Forget(ctx, "rules", ""),
		"converged name":      second(s.Converged(ctx, "a b", 1)),
		"converged sequence":  second(s.Converged(ctx, "rules", 1<<63)),
		"converged zero":      second(s.Converged(ctx, "rules", 0)),
		"converged above":     second(s.Converged(ctx, "rules", ok.Sequence+1)),
		"converged unknown":   second(s.Converged(ctx, "rulse", ok.Sequence)),
	} {
		if !errors.Is(err, revisions.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	wantGroups(t, s, "rules", ok.Sequence, groups{})
}

func TestFollowerLimits(t *testing.T) {
	t.Parallel()
	s, _, _ := newFollowed(t, revisions.WithMaxFollowers(2), revisions.WithMaxFollowedNames(3))
	ctx := t.Context()
	f := func(id, name string) revisions.Follower {
		return revisions.Follower{ID: id, Name: name, MaxAge: time.Minute}
	}
	report(t, s, f("a", "one"))
	report(t, s, f("b", "one"))
	if err := s.Report(ctx, f("c", "one")); !errors.Is(err, revisions.ErrFollowerLimit) {
		t.Fatalf("third follower of a name: %v", err)
	}
	report(t, s, f("a", "one")) // a known one still reports
	report(t, s, f("a", "two"))
	report(t, s, f("a", "three"))
	if err := s.Report(ctx, f("a", "four")); !errors.Is(err, revisions.ErrFollowerLimit) {
		t.Fatalf("fourth name of a follower: %v", err)
	}
	if err := s.Forget(ctx, "one", "b"); err != nil {
		t.Fatal(err)
	}
	report(t, s, f("c", "one"))
	for _, opt := range []revisions.Option{revisions.WithMaxFollowers(0), revisions.WithMaxFollowedNames(-1)} {
		if _, err := revisions.SchemaFor(opt); !errors.Is(err, revisions.ErrInvalidOption) {
			t.Fatal(err)
		}
	}
}

// The follower table is STRICT, refuses impossible values and stores times as
// INTEGER milliseconds.
func TestFollowersSchema(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	if err := revisions.Install(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Install and Verify do not concern the follower table.
	if err := revisions.Verify(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := revisions.VerifyFollowers(ctx, db); !errors.Is(err, revisions.ErrTableMissing) {
		t.Fatalf("before install: %v", err)
	}
	for range 2 {
		if err := revisions.InstallFollowers(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	if err := revisions.VerifyFollowers(ctx, db); err != nil {
		t.Fatal(err)
	}
	var strict bool
	if err := db.Read().QueryRowContext(ctx, "SELECT strict FROM pragma_table_list('revision_followers')").Scan(&strict); err != nil || !strict {
		t.Fatalf("strict = %t, %v", strict, err)
	}
	s, err := revisions.New(db, revisions.WithClock(func() time.Time { return epoch }))
	if err != nil {
		t.Fatal(err)
	}
	report(t, s, revisions.Follower{ID: "a", Name: "rules", MaxAge: time.Second})
	var maxAge, confirmed int64
	if err := db.Read().QueryRowContext(ctx, "SELECT max_age, confirmed_at FROM revision_followers").Scan(&maxAge, &confirmed); err != nil {
		t.Fatal(err)
	}
	if maxAge != 1000 || confirmed != epoch.UnixMilli() {
		t.Fatalf("max_age %d, confirmed_at %d", maxAge, confirmed)
	}
	for _, set := range []string{"sequence = -1", "pending = -1", "max_age = 0", "pending = 'many'", "error = NULL"} {
		if _, err := db.Write().ExecContext(ctx, "UPDATE revision_followers SET "+set); !sqlitedb.IsConstraint(err) {
			t.Errorf("%s: %v", set, err)
		}
	}
}

func TestFollowersCustomTable(t *testing.T) {
	t.Parallel()
	opt := revisions.WithTables(revisions.Tables{Followers: "app_followers"})
	s, db, _ := newFollowed(t, opt)
	head := publish(t, s, "rules", "v1")
	report(t, s, serving("a", head))
	wantGroups(t, s, "rules", head.Sequence, groups{applied: "a"})
	if err := revisions.VerifyFollowers(t.Context(), db); !errors.Is(err, revisions.ErrTableMissing) {
		t.Fatalf("default name: %v", err)
	}
	ddl, err := revisions.FollowersSchemaFor(opt)
	if err != nil || !strings.Contains(ddl, "EXISTS app_followers (") {
		t.Fatalf("schema: %q, %v", ddl, err)
	}
	for _, bad := range []string{"revision_heads", "Revisions", "a b"} {
		if _, err := revisions.FollowersSchemaFor(revisions.WithTables(revisions.Tables{Followers: bad})); !errors.Is(err, revisions.ErrInvalidOption) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestSchemaMismatchFollowers(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	exec(t, db, "CREATE TABLE revision_followers (name TEXT) STRICT")
	if err := revisions.InstallFollowers(t.Context(), db); !errors.Is(err, revisions.ErrSchemaMismatch) {
		t.Fatal(err)
	}
}

func TestFollowersCorruptAndClosed(t *testing.T) {
	t.Parallel()
	s, db, _ := newFollowed(t)
	ctx := t.Context()
	head := publish(t, s, "rules", "v1")
	other := publish(t, s, "other", "v1")
	exec(t, db, "UPDATE revision_heads SET activated_at = NULL WHERE name = 'other'")
	if _, err := s.Converged(ctx, "other", other.Sequence); !errors.Is(err, revisions.ErrCorrupt) {
		t.Fatalf("Converged without the activation time: %v", err)
	}
	exec(t, db, "UPDATE revision_heads SET activated_at = 1 WHERE name = 'other'")
	exec(t, db, "DELETE FROM revisions WHERE name = 'other'")
	if _, err := s.Converged(ctx, "other", other.Sequence); !errors.Is(err, revisions.ErrCorrupt) {
		t.Fatalf("Converged without the active revision: %v", err)
	}
	exec(t, db, "DROP TABLE revision_followers")
	if err := s.Report(ctx, serving("a", head)); err == nil {
		t.Fatal("Report without its table")
	}
	if err := s.Forget(ctx, "rules", "a"); err == nil {
		t.Fatal("Forget without its table")
	}
	if _, err := s.Converged(ctx, "rules", head.Sequence); err == nil {
		t.Fatal("Converged without its table")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"report":    s.Report(ctx, serving("a", head)),
		"forget":    s.Forget(ctx, "rules", "a"),
		"converged": second(s.Converged(ctx, "rules", head.Sequence)),
	} {
		if err == nil || !strings.HasPrefix(err.Error(), "revisions: ") {
			t.Errorf("%s: %s", name, strconv.Quote(errString(err)))
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
