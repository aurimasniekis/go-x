package ca_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/pki/ca"
)

func confirm(context.Context, string, int64, time.Time) error { return nil }

var errNotYet = errors.New("not yet")

func TestAnnounce(t *testing.T) {
	t.Parallel()
	t.Run("allowed", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		create(t, e.m, "d", ca.Spec{})
		_, before, err := e.m.Roots(t.Context(), "d")
		must(t, err)
		leaf := certificate(t, e.m, "d", "a.test")
		g := announce(t, e.m, "d")
		if g.State != ca.Announced || g.Number != 2 || len(g.Chain) != 2 || !g.ActivatedAt.IsZero() {
			t.Errorf("generation = %+v", g)
		}
		roots, after, err := e.m.Roots(t.Context(), "d")
		must(t, err)
		if len(roots) != 2 || after <= before {
			t.Errorf("roots = %d, sequence %d after %d", len(roots), after, before)
		}
		// It signs nothing: the next leaf still comes from generation 1.
		next := certificate(t, e.m, "d", "a.test")
		if next.Leaf.Issuer.String() != leaf.Leaf.Issuer.String() || len(next.Certificate) != 2 {
			t.Errorf("announced generation signs: %s", next.Leaf.Issuer)
		}
	})
	tests := []struct {
		name  string
		setup func(t *testing.T, e env)
		want  error
	}{
		{"unknown domain", func(*testing.T, env) {}, ca.ErrUnknownDomain},
		{"announced already", func(t *testing.T, e env) {
			t.Helper()
			create(t, e.m, "d", ca.Spec{})
			announce(t, e.m, "d")
		}, ca.ErrState},
		{"one still retiring", func(t *testing.T, e env) {
			t.Helper()
			create(t, e.m, "d", ca.Spec{})
			rotate(t, e, "d")
		}, ca.ErrState},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tt.setup(t, e)
			_, err := e.m.Announce(t.Context(), "d", ca.Spec{})
			wantErr(t, err, tt.want)
		})
	}
}

func TestActivate(t *testing.T) {
	t.Parallel()
	t.Run("allowed", func(t *testing.T) {
		t.Parallel()
		var asked int64
		e := newEnv(t, ca.WithActivateCheck(func(_ context.Context, _ string, n int64) error {
			asked = n
			return nil
		}))
		create(t, e.m, "d", ca.Spec{})
		rotate(t, e, "d")
		if got := states(t, e.m, "d"); !slices.Equal(got, []ca.State{ca.Retiring, ca.Active}) || asked != 2 {
			t.Errorf("states = %v, check asked for %d", got, asked)
		}
	})
	tests := []struct {
		name    string
		opts    []ca.Option
		advance time.Duration
		number  int64
		want    error
	}{
		{"too early", nil, 59 * time.Second, 2, ca.ErrTooEarly},
		{"already active", nil, time.Minute, 1, ca.ErrState},
		{"no such generation", nil, time.Minute, 7, ca.ErrUnknownGeneration},
		{"longer announce time", []ca.Option{ca.WithMinAnnounce(time.Hour)}, time.Minute, 2, ca.ErrTooEarly},
		{"issuer expired", nil, 31 * 24 * time.Hour, 2, ca.ErrExpired},
		{"check refuses", []ca.Option{ca.WithActivateCheck(func(context.Context, string, int64) error {
			return errNotYet
		})}, time.Minute, 2, ca.ErrNotConfirmed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, tt.opts...)
			create(t, e.m, "d", ca.Spec{})
			announce(t, e.m, "d")
			e.clock.Advance(tt.advance)
			wantErr(t, e.m.Activate(t.Context(), "d", tt.number), tt.want)
			if got := states(t, e.m, "d"); !slices.Equal(got, []ca.State{ca.Active, ca.Announced}) {
				t.Errorf("states = %v", got)
			}
		})
	}
}

func TestRetire(t *testing.T) {
	t.Parallel()
	t.Run("allowed after the longest leaf", func(t *testing.T) {
		t.Parallel()
		var since time.Time
		e := newEnv(t, ca.WithRetireCheck(func(_ context.Context, _ string, _ int64, announced time.Time) error {
			since = announced
			return nil
		}))
		create(t, e.m, "d", ca.Spec{})
		second := rotate(t, e, "d")
		e.clock.Advance(25*time.Hour - time.Second)
		wantErr(t, e.m.Retire(t.Context(), "d", 1), ca.ErrTooEarly)
		e.clock.Advance(time.Second)
		must(t, e.m.Retire(t.Context(), "d", 1))
		if got := states(t, e.m, "d"); !slices.Equal(got, []ca.State{ca.Retired, ca.Active}) {
			t.Errorf("states = %v", got)
		}
		if !since.Equal(second.CreatedAt) {
			t.Errorf("check got %s, want the announcement %s", since, second.CreatedAt)
		}
		roots, _, err := e.m.Roots(t.Context(), "d")
		must(t, err)
		if len(roots) != 1 || !roots[0].Equal(second.Root) {
			t.Errorf("bundle still holds the retired root")
		}
		if n := len(certificate(t, e.m, "d", "a.test").Certificate); n != 2 {
			t.Errorf("chain has %d certificates, want no cross certificate", n)
		}
		editDocument(t, e.store, "d", func(doc map[string]any) {
			for _, k := range []string{"root_key", "issuer_key"} {
				if _, ok := genDoc(doc, 0)[k]; ok {
					t.Errorf("retired generation keeps %s", k)
				}
			}
		})
	})
	t.Run("the longest lifetime any manager used counts", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, ca.WithLeafLifetime(72*time.Hour), ca.WithRetireCheck(confirm))
		create(t, e.m, "d", ca.Spec{})
		rotate(t, e, "d")
		short := e.manager(t, ca.WithRetireCheck(confirm))
		e.clock.Advance(26 * time.Hour)
		wantErr(t, short.Retire(t.Context(), "d", 1), ca.ErrTooEarly)
		e.clock.Advance(47 * time.Hour)
		must(t, short.Retire(t.Context(), "d", 1))
	})
	tests := []struct {
		name   string
		opts   []ca.Option
		number int64
		want   error
	}{
		{"cross-signed and no check", nil, 1, ca.ErrNotConfirmed},
		{"check refuses", []ca.Option{ca.WithRetireCheck(func(context.Context, string, int64, time.Time) error {
			return errNotYet
		})}, 1, ca.ErrNotConfirmed},
		{"active", []ca.Option{ca.WithRetireCheck(confirm)}, 2, ca.ErrState},
		{"no such generation", nil, 9, ca.ErrUnknownGeneration},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, tt.opts...)
			create(t, e.m, "d", ca.Spec{})
			rotate(t, e, "d")
			e.clock.Advance(48 * time.Hour)
			wantErr(t, e.m.Retire(t.Context(), "d", tt.number), tt.want)
		})
	}
}

func TestRevoke(t *testing.T) {
	t.Parallel()
	t.Run("active: nothing is issued until another is active", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		create(t, e.m, "d", ca.Spec{})
		certificate(t, e.m, "d", "cached.test")
		must(t, e.m.Revoke(t.Context(), "d", 1, "key leaked"))
		for _, host := range []string{"cached.test", "new.test"} {
			_, err := e.m.Certificate(t.Context(), "d", host)
			wantErr(t, err, ca.ErrNoActive)
		}
		_, err := e.m.Issue(t.Context(), ca.LeafRequest{Domain: "d", DNSNames: []string{"a.test"}})
		wantErr(t, err, ca.ErrNoActive)
		_, err = e.m.RenewIssuer(t.Context(), "d")
		wantErr(t, err, ca.ErrNoActive)
		roots, _, err := e.m.Roots(t.Context(), "d")
		must(t, err)
		if len(roots) != 0 {
			t.Errorf("revoked root is still in the bundle")
		}

		g := announce(t, e.m, "d")
		if len(g.Chain) != 1 {
			t.Errorf("a revoked root cross-signed the new one")
		}
		_, err = e.m.Certificate(t.Context(), "d", "cached.test")
		wantErr(t, err, ca.ErrNoActive)
		e.clock.Advance(time.Minute)
		must(t, e.m.Activate(t.Context(), "d", g.Number))
		cert := certificate(t, e.m, "d", "cached.test")
		must(t, verify(cert, g.Root, cert.Certificate[1:], "cached.test", e.clock.Now()))
	})
	t.Run("retiring: its cross certificate goes", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		create(t, e.m, "d", ca.Spec{})
		rotate(t, e, "d")
		if n := len(certificate(t, e.m, "d", "a.test").Certificate); n != 3 {
			t.Fatalf("chain = %d", n)
		}
		must(t, e.m.Revoke(t.Context(), "d", 1, ""))
		if n := len(certificate(t, e.m, "d", "a.test").Certificate); n != 2 {
			t.Errorf("chain = %d, want the cross certificate gone", n)
		}
	})
	t.Run("announced", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		create(t, e.m, "d", ca.Spec{})
		announce(t, e.m, "d")
		var still *ca.StillTrustedError
		err := e.m.Revoke(t.Context(), "d", 2, "")
		if !errors.As(err, &still) || still.Through != 1 || still.Generation != 2 || still.SharedRoot {
			t.Fatalf("Revoke = %v", err)
		}
		wantErr(t, err, ca.ErrStillTrusted)
		certificate(t, e.m, "d", "a.test")
		e.clock.Advance(time.Minute)
		wantErr(t, e.m.Activate(t.Context(), "d", 2), ca.ErrState)
	})
	tests := []struct {
		name   string
		domain string
		number int64
		want   error
	}{
		{"revoked already", "d", 1, ca.ErrState},
		{"no such generation", "d", 5, ca.ErrUnknownGeneration},
		{"unknown domain", "nope", 1, ca.ErrUnknownDomain},
		{"invalid domain", "", 1, ca.ErrInvalidDomain},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			create(t, e.m, "d", ca.Spec{})
			must(t, e.m.Revoke(t.Context(), "d", 1, ""))
			wantErr(t, e.m.Revoke(t.Context(), tt.domain, tt.number, ""), tt.want)
		})
	}
}

// Any sequence of calls leaves exactly one active generation, except after the
// active one was revoked, until another is activated.
func TestOneActiveGeneration(t *testing.T) {
	t.Parallel()
	for seed := range uint64(30) {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // a repeatable sequence is the point
			e := newEnv(t, ca.WithRetireCheck(confirm))
			external := newSigner(t)
			ctx := t.Context()
			create(t, e.m, "d", ca.Spec{})
			revoked := false
			var trace []string
			for range 60 {
				gens, err := e.m.Generations(ctx, "d")
				must(t, err)
				// Mostly a recent generation, so that calls succeed often.
				n := int64(max(1, len(gens)-r.IntN(3)))
				var op string
				switch r.IntN(9) {
				case 0:
					op = "announce"
					_, err = e.m.Announce(ctx, "d", ca.Spec{})
				case 1:
					op = "activate"
					if err = e.m.Activate(ctx, "d", n); err == nil {
						revoked = false
					}
				case 2:
					op = "retire"
					// Aim at the retiring generation, after its wait.
					if i := slices.IndexFunc(gens, func(g ca.Generation) bool { return g.State == ca.Retiring }); i >= 0 {
						n = gens[i].Number
						e.clock.Advance(26 * time.Hour)
					}
					err = e.m.Retire(ctx, "d", n)
				case 3:
					op = "revoke"
					was := gens[n-1].State
					if err = e.m.Revoke(ctx, "d", n, "test"); (err == nil || errors.Is(err, ca.ErrStillTrusted)) && was == ca.Active {
						revoked = true
					}
				case 4:
					op = "adopt"
					_, err = e.m.Adopt(ctx, "d", external.External())
				case 5:
					op = "renew"
					_, err = e.m.RenewIssuer(ctx, "d")
				case 6:
					op = "maintain"
					err = e.m.Maintain(ctx)
				case 7:
					op = "create"
					_, err = e.m.Create(ctx, "d", ca.Spec{})
				default:
					op = "wait"
					e.clock.Advance(time.Duration(r.IntN(30)) * time.Hour)
				}
				trace = append(trace, fmt.Sprintf("%s %d: %v", op, n, err))
				count := map[ca.State]int{}
				for _, s := range states(t, e.m, "d") {
					count[s]++
				}
				want := 1
				if revoked {
					want = 0
				}
				if count[ca.Active] != want || count[ca.Announced] > 1 || count[ca.Retiring] > 1 {
					t.Fatalf("states %v after %q", count, trace)
				}
			}
		})
	}
}

func TestMaintain(t *testing.T) {
	t.Parallel()
	e := newEnv(t, ca.WithRetireCheck(confirm))
	first := create(t, e.m, "d", ca.Spec{})
	create(t, e.m, "other", ca.Spec{})
	ctx := t.Context()

	e.clock.Advance(14 * 24 * time.Hour)
	must(t, e.m.Maintain(ctx))
	gens, err := e.m.Generations(ctx, "d")
	must(t, err)
	if !gens[0].Issuer.Equal(first.Issuer) {
		t.Fatalf("issuer renewed with more than half its life left")
	}
	e.clock.Advance(2 * 24 * time.Hour)
	must(t, e.m.Maintain(ctx))
	gens, err = e.m.Generations(ctx, "d")
	must(t, err)
	if gens[0].Issuer.Equal(first.Issuer) || !gens[0].Root.Equal(first.Root) {
		t.Fatalf("issuer not renewed under the same root")
	}

	rotate(t, e, "d")
	must(t, e.m.Maintain(ctx)) // too early to retire: not an error
	e.clock.Advance(26 * time.Hour)
	must(t, e.m.Maintain(ctx))
	if got := states(t, e.m, "d"); !slices.Equal(got, []ca.State{ca.Retired, ca.Active}) {
		t.Errorf("states = %v", got)
	}
}

// Near the end of the root a new issuer would not last longer than the old.
func TestMaintainNearRootExpiry(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	create(t, e.m, "d", ca.Spec{RootLifetime: 10 * 24 * time.Hour})
	_, before, err := e.m.Roots(t.Context(), "d")
	must(t, err)
	e.clock.Advance(9 * 24 * time.Hour)
	wantErr(t, e.m.Maintain(t.Context()), ca.ErrExpiring)
	_, after, err := e.m.Roots(t.Context(), "d")
	must(t, err)
	if after != before {
		t.Errorf("sequence %d -> %d: pointless renewal", before, after)
	}
	e.clock.Advance(2 * 24 * time.Hour)
	_, err = e.m.RenewIssuer(t.Context(), "d")
	wantErr(t, err, ca.ErrExpired)
}

func TestMaintainReportsEveryDomain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	create(t, e.m, "a", ca.Spec{})
	create(t, e.m, "b", ca.Spec{})
	create(t, e.m, "c", ca.Spec{})
	for _, d := range []string{"a", "b"} {
		_, version, err := e.store.Load(t.Context(), d)
		must(t, err)
		must(t, e.store.Save(t.Context(), d, []byte("junk"), version))
	}
	err := e.m.Maintain(t.Context())
	wantErr(t, err, ca.ErrCorrupt)
	for _, d := range []string{`"a"`, `"b"`} {
		if !strings.Contains(err.Error(), d) {
			t.Errorf("error %v does not name %s", err, d)
		}
	}
	// What cannot be read is not served from memory either.
	_, err = e.m.Certificate(t.Context(), "a", "a.test")
	wantErr(t, err, ca.ErrCorrupt)
	certificate(t, e.m, "c", "a.test")

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	wantErr(t, e.m.Maintain(canceled), context.Canceled)
}
