package workload

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var errStore = errors.New("store is down")

// renewal is what a controlled Grant.Renew returns.
type renewal struct {
	token string
	err   error
	panic bool
}

// rig is a lease whose Revoke and Renew return what the test sends them, when
// it sends it.
type rig struct {
	t       *testing.T
	l       *lease
	revokes atomic.Int32
	revoke  chan error
	renew   chan renewal
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, revoke: make(chan error), renew: make(chan renewal)}
	r.l = &lease{
		token: "granted", timeout: time.Minute, now: time.Now, log: slog.New(slog.DiscardHandler),
		revoke: func(ctx context.Context) error {
			r.revokes.Add(1)
			select {
			case err := <-r.revoke:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		renew: func(context.Context) (string, time.Time, error) {
			got := <-r.renew
			if got.panic {
				panic("renew")
			}
			return got.token, time.Time{}, got.err
		},
	}
	// The first call hands out the granted token; every later one renews.
	if _, _, err := r.l.gatewayToken(t.Context()); err != nil {
		t.Fatal(err)
	}
	return r
}

type asked struct {
	token string
	err   error
}

// ask asks for a token in the background.
func (r *rig) ask() <-chan asked {
	out := make(chan asked, 1)
	go func() {
		defer func() {
			if recover() != nil {
				out <- asked{err: errors.New("panicked")}
			}
		}()
		token, _, err := r.l.gatewayToken(r.t.Context())
		out <- asked{token, err}
	}()
	synctest.Wait()
	return out
}

// end ends the lease in the background.
func (r *rig) end() <-chan error {
	out := make(chan error, 1)
	go func() { out <- r.l.end(r.t.Context()) }()
	synctest.Wait()
	return out
}

// answer makes the Revoke under way return err.
func (r *rig) answer(err error) {
	r.revoke <- err
	synctest.Wait()
}

func (r *rig) renewed(got renewal) {
	r.renew <- got
	synctest.Wait()
}

// state is the name of the state, as the comment on lease has it.
func (r *rig) state() string {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	switch {
	case !r.l.ending:
		return "held"
	case r.l.current != nil:
		return "revoking"
	case r.l.covered < r.l.need:
		return "unrevoked"
	case r.l.renewing > 0:
		return "draining"
	}
	return "revoked"
}

func (r *rig) want(state string, revokes int32) {
	r.t.Helper()
	if got, n := r.state(), r.revokes.Load(); got != state || n != revokes {
		r.t.Fatalf("state %s after %d revocations, want %s after %d", got, n, state, revokes)
	}
}

func waits(tb testing.TB, c <-chan error) {
	tb.Helper()
	select {
	case err := <-c:
		tb.Fatalf("returned %v, want it to wait", err)
	default:
	}
}

func returns(tb testing.TB, c <-chan error, want error) {
	tb.Helper()
	synctest.Wait()
	select {
	case err := <-c:
		if !errors.Is(err, want) {
			tb.Fatalf("returned %v, want %v", err, want)
		}
	default:
		tb.Fatal("still waiting")
	}
}

func TestLeaseTransitions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		run  func(t *testing.T, r *rig)
	}{
		{"held, revoking, revoked; revoked is final", func(t *testing.T, r *rig) {
			t.Helper()
			r.want("held", 0)
			done := r.end()
			r.want("revoking", 1)
			waits(t, done)
			r.answer(nil)
			returns(t, done, nil)
			r.want("revoked", 1)
			returns(t, r.end(), nil)
			if got := <-r.ask(); !errors.Is(got.err, errEnded) {
				t.Errorf("token = %+v", got)
			}
			r.want("revoked", 1)
		}},
		{"callers share the attempt and its failure", func(t *testing.T, r *rig) {
			t.Helper()
			first, second, third := r.end(), r.end(), r.end()
			r.want("revoking", 1)
			r.answer(errStore)
			for _, done := range []<-chan error{first, second, third} {
				returns(t, done, errStore)
			}
			r.want("unrevoked", 1)
			if err := r.l.failure(); !errors.Is(err, ErrRevoke) || !errors.Is(err, errStore) {
				t.Errorf("failure = %v", err)
			}
			again := r.end()
			r.want("revoking", 2)
			r.answer(nil)
			returns(t, again, nil)
			r.want("revoked", 2)
			if err := r.l.failure(); err != nil {
				t.Errorf("failure = %v", err)
			}
		}},
		{"draining until the renewal returns, which is revoked too", func(t *testing.T, r *rig) {
			t.Helper()
			token := r.ask()
			done := r.end()
			r.answer(nil)
			r.want("draining", 1)
			waits(t, done)
			r.renewed(renewal{token: "late"})
			if got := <-token; !errors.Is(got.err, errEnded) || got.token != "" {
				t.Errorf("token = %+v", got)
			}
			r.want("revoking", 2)
			waits(t, done)
			r.answer(nil)
			returns(t, done, nil)
			r.want("revoked", 2)
		}},
		{"a renewal that returns during the attempt needs the next one", func(t *testing.T, r *rig) {
			t.Helper()
			token := r.ask()
			done := r.end()
			r.renewed(renewal{token: "late"})
			<-token
			r.want("revoking", 1)
			r.answer(nil)
			r.want("revoking", 2)
			waits(t, done)
			r.answer(nil)
			returns(t, done, nil)
			r.want("revoked", 2)
		}},
		{"the next attempt follows although nobody waits", func(t *testing.T, r *rig) {
			t.Helper()
			token := r.ask()
			abandon := make(chan struct{})
			close(abandon)
			if err := r.l.await(t.Context(), abandon, nil); !errors.Is(err, errAbandoned) {
				t.Fatalf("await = %v", err)
			}
			synctest.Wait()
			r.renewed(renewal{token: "late"})
			<-token
			r.want("revoking", 1)
			r.answer(nil)
			r.want("revoking", 2)
			r.answer(nil)
			r.want("revoked", 2)
		}},
		{"a renewal that returns after a failed attempt", func(t *testing.T, r *rig) {
			t.Helper()
			token := r.ask()
			done := r.end()
			r.answer(errStore)
			returns(t, done, errStore)
			r.want("unrevoked", 1)
			r.renewed(renewal{token: "late"})
			<-token
			r.want("revoking", 2)
			r.answer(nil)
			r.want("revoked", 2)
		}},
		{"two renewals", func(t *testing.T, r *rig) {
			t.Helper()
			first, second := r.ask(), r.ask()
			done := r.end()
			r.answer(nil)
			r.renewed(renewal{token: "one"})
			r.answer(nil)
			r.want("draining", 2)
			waits(t, done)
			r.renewed(renewal{token: "two"})
			r.answer(nil)
			returns(t, done, nil)
			r.want("revoked", 3)
			<-first
			<-second
		}},
		{"a failed renewal is covered too", func(t *testing.T, r *rig) {
			t.Helper()
			token := r.ask()
			done := r.end()
			r.answer(nil)
			r.renewed(renewal{err: errStore})
			if got := <-token; !errors.Is(got.err, errEnded) {
				t.Errorf("token = %+v", got)
			}
			r.answer(nil)
			returns(t, done, nil)
		}},
		{"a renewal that panics", func(t *testing.T, r *rig) {
			t.Helper()
			token := r.ask()
			done := r.end()
			r.answer(nil)
			r.renewed(renewal{panic: true})
			<-token
			r.answer(nil)
			returns(t, done, nil)
			r.want("revoked", 2)
		}},
		{"a renewal that does not return in time", func(t *testing.T, r *rig) {
			t.Helper()
			token := r.ask()
			before := time.Now()
			done := r.end()
			r.answer(nil)
			time.Sleep(time.Minute) // fake time: to the revoke timeout
			returns(t, done, ErrRevoke)
			if d := time.Since(before); d != time.Minute {
				t.Errorf("waited %v", d)
			}
			r.want("draining", 1)
			if err := r.l.failure(); !errors.Is(err, ErrRevoke) || !strings.Contains(err.Error(), "renewal") {
				t.Errorf("failure = %v", err)
			}
			// It is revoked when it does return, without anybody waiting.
			r.renewed(renewal{token: "late"})
			<-token
			r.want("revoking", 2)
			r.answer(nil)
			r.want("revoked", 2)
			if err := r.l.failure(); err != nil {
				t.Errorf("failure = %v", err)
			}
		}},
		{"the late token could not be revoked", func(t *testing.T, r *rig) {
			t.Helper()
			token := r.ask()
			done := r.end()
			r.answer(nil)
			r.renewed(renewal{token: "late"})
			<-token
			r.answer(errStore)
			returns(t, done, errStore)
			r.want("unrevoked", 2)
			again := r.end()
			r.answer(nil)
			returns(t, again, nil)
			r.want("revoked", 3)
		}},
		{"a renewal while held", func(t *testing.T, r *rig) {
			t.Helper()
			token := r.ask()
			r.renewed(renewal{token: "next"})
			if got := <-token; got.err != nil || got.token != "next" {
				t.Errorf("token = %+v", got)
			}
			r.want("held", 0)
			done := r.end()
			r.answer(nil)
			returns(t, done, nil)
			r.want("revoked", 1)
		}},
		{"an abandoned wait leaves the attempt", func(t *testing.T, r *rig) {
			t.Helper()
			abandon := make(chan struct{})
			done := make(chan error, 1)
			go func() { done <- r.l.await(r.t.Context(), abandon, nil) }()
			synctest.Wait()
			close(abandon)
			returns(t, done, errAbandoned)
			r.want("revoking", 1)
			again := r.end()
			r.answer(nil)
			returns(t, again, nil)
			r.want("revoked", 1)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { tt.run(t, newRig(t)) })
		})
	}
}

// The tokens that were seen stay known, so that errors can be cleared of them.
func TestLeaseRemembersTokens(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		for _, next := range []string{"second", "third"} {
			token := r.ask()
			r.renewed(renewal{token: next})
			<-token
		}
		done := r.end()
		r.answer(errors.New("cannot revoke granted, second or third"))
		got := <-done
		if got == nil || !strings.HasSuffix(got.Error(), "cannot revoke [redacted], [redacted] or [redacted]") {
			t.Errorf("error = %v", got)
		}
	})
}
