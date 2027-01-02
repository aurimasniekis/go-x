package workload

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// modelStore issues tokens without looking at what was revoked: the worst
// Access that the API allows.
type modelStore struct {
	mu   sync.Mutex // guards what follows
	rnd  *rand.Rand
	live map[string]bool
	n    int
	down bool // revocations mostly fail
}

func (s *modelStore) intn(n int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rnd.IntN(n)
}

func (s *modelStore) latency() time.Duration { return time.Duration(s.intn(14000)) * time.Millisecond }

// revoke is slow, fails, and may ignore its context.
func (s *modelStore) revoke(ctx context.Context) error {
	d := s.latency() / time.Duration(1+s.intn(4))
	early := s.intn(2) == 0
	s.mu.Lock()
	early = early && !s.down
	if early {
		clear(s.live)
	}
	s.mu.Unlock()
	if s.intn(6) == 0 {
		time.Sleep(d)
	} else {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	fail := s.intn(3) != 0
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down && fail {
		return errStore
	}
	if !early {
		clear(s.live)
	}
	return nil
}

// renew issues a token early or late, may lose its answer or panic, and may
// or may not heed the end of its context.
func (s *modelStore) renew(ctx context.Context) (string, time.Time, error) {
	d := s.latency() / 2
	late := s.intn(2) == 0
	sleep := func() {
		if s.intn(2) == 0 {
			time.Sleep(d)
			return
		}
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}
	sleep()
	if late {
		sleep()
	}
	s.mu.Lock()
	s.n++
	token := fmt.Sprintf("t%d", s.n)
	s.live[token] = true
	s.mu.Unlock()
	if !late {
		sleep()
	}
	switch s.intn(8) {
	case 0:
		return "", time.Time{}, errors.New("lost answer")
	case 1:
		panic("renew")
	}
	return token, time.Time{}, nil
}

// Random schedules of renewals and of callers that end the lease: nil means
// that no token is valid, and no wait is longer than the timeout.
func TestLeaseModel(t *testing.T) {
	t.Parallel()
	for seed := range uint64(2000) {
		synctest.Test(t, func(t *testing.T) { runModel(t, seed) })
		if t.Failed() {
			t.Fatalf("seed %d", seed)
		}
	}
}

func runModel(t *testing.T, seed uint64) {
	t.Helper()
	//nolint:gosec // a schedule to repeat, not a secret
	s := &modelStore{rnd: rand.New(rand.NewPCG(seed, 0)), live: map[string]bool{"t0": true}}
	s.down = s.intn(2) == 0
	const timeout = 10 * time.Second
	l := &lease{
		token: "t0", revoke: s.revoke, renew: s.renew, timeout: timeout,
		now: time.Now, log: slog.New(slog.DiscardHandler),
	}
	check := func(who string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.live) > 0 {
			t.Errorf("%s returned nil with %v valid", who, s.live)
		}
	}
	var wg sync.WaitGroup
	at := func(f func()) {
		d := time.Duration(s.intn(30000)) * time.Millisecond
		wg.Go(func() {
			time.Sleep(d)
			f()
		})
	}
	for range 3 + s.intn(4) {
		at(func() {
			defer func() { _ = recover() }()
			_, _, _ = l.gatewayToken(context.Background())
		})
	}
	for range 1 + s.intn(4) {
		canceled, closing := s.intn(2) == 0, s.intn(2) == 0
		at(func() {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if canceled {
				cancel()
			}
			end := l.end
			if closing {
				end = l.endForClose
			}
			before := time.Now()
			err := end(ctx)
			if d := time.Since(before); d > timeout {
				t.Errorf("a wait took %v", d)
			}
			if err == nil {
				check("end")
			} else if !errors.Is(err, ErrRevoke) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s.mu.Lock()
	s.down = false
	s.mu.Unlock()
	for i := 0; l.end(context.Background()) != nil; i++ {
		if i > 50 {
			t.Fatal("never revoked")
		}
	}
	check("the last end")
	if err := l.failure(); err != nil {
		t.Errorf("failure left: %v", err)
	}
	time.Sleep(time.Minute) // what was given up on returns
	check("the quiet after")
}
