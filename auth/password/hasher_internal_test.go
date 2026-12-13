package password

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func cheapParams() Params {
	return Params{Memory: 64, Time: 1, Threads: 1, KeyLen: 16, SaltLen: 16}
}

// fakeDerive is a cheap deterministic stand-in for Argon2id that still
// depends on every input.
func fakeDerive(pw, salt []byte, p Params) []byte {
	h := sha256.New()
	h.Write(pw)
	h.Write(salt)
	_ = binary.Write(h, binary.BigEndian, p)
	sum := h.Sum(nil)
	out := make([]byte, p.KeyLen)
	for i := range out {
		out[i] = sum[i%len(sum)]
	}
	return out
}

// blockingDerive counts computations and holds each one until release
// is closed or receives a value.
type blockingDerive struct {
	entered chan struct{}
	release chan struct{}
	running atomic.Int32
	peak    atomic.Int32
}

func newBlockingDerive() *blockingDerive {
	return &blockingDerive{entered: make(chan struct{}, 16), release: make(chan struct{})}
}

func (b *blockingDerive) derive(pw, salt []byte, p Params) []byte {
	n := b.running.Add(1)
	for {
		peak := b.peak.Load()
		if n <= peak || b.peak.CompareAndSwap(peak, n) {
			break
		}
	}
	b.entered <- struct{}{}
	<-b.release
	b.running.Add(-1)
	return fakeDerive(pw, salt, p)
}

// waitingCtx signals on waiting the first time Done is called, which
// compute does only once it has to wait for a slot.
type waitingCtx struct {
	context.Context //nolint:containedctx // a test double wrapping the context it observes

	once    sync.Once
	waiting chan struct{}
}

func (c *waitingCtx) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestConcurrencyCap(t *testing.T) {
	t.Parallel()
	fake := newBlockingDerive()
	h, err := New(WithParams(cheapParams()), WithConcurrency(2))
	if err != nil {
		t.Fatal(err)
	}
	h.derive = fake.derive

	var wg sync.WaitGroup
	results := make(chan error, 4)
	for range 2 {
		wg.Go(func() {
			_, err := h.Hash(t.Context(), "a good long password")
			results <- err
		})
	}
	<-fake.entered
	<-fake.entered

	// A third caller waits for a slot; canceling it returns at once
	// without computing.
	canceled, cancel := context.WithCancel(t.Context())
	wctx := &waitingCtx{Context: canceled, waiting: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := h.Hash(wctx, "a good long password")
		done <- err
	}()
	<-wctx.waiting
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("waiting Hash = %v, want context.Canceled", err)
	}

	// A fourth caller waits, then runs once a slot frees up.
	wctx = &waitingCtx{Context: t.Context(), waiting: make(chan struct{})}
	wg.Go(func() {
		_, err := h.Hash(wctx, "a good long password")
		results <- err
	})
	<-wctx.waiting
	if got := fake.running.Load(); got != 2 {
		t.Fatalf("running = %d while a caller waits, want 2", got)
	}
	fake.release <- struct{}{}
	<-fake.entered
	close(fake.release)
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Error(err)
		}
	}
	if peak := fake.peak.Load(); peak != 2 {
		t.Errorf("peak concurrency = %d, want 2", peak)
	}
}

func TestZeroHasherDefaultConcurrency(t *testing.T) {
	t.Parallel()
	var h Hasher
	if got := cap(h.semaphore()); got != DefaultConcurrency {
		t.Errorf("semaphore capacity = %d, want %d", got, DefaultConcurrency)
	}
}

type derivation struct {
	pw   []byte
	salt int
	p    Params
}

type recorder struct {
	mu    sync.Mutex
	calls []derivation
}

func (r *recorder) derive(pw, salt []byte, p Params) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, derivation{pw: bytes.Clone(pw), salt: len(salt), p: p})
	return fakeDerive(pw, salt, p)
}

func (r *recorder) take() []derivation {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.calls
	r.calls = nil
	return out
}

// TestVerifyDummyMatchesVerify checks that the dummy path does the same
// work as a failed Verify against a current hash: one derivation with the
// same parameters, salt length and normalized password.
func TestVerifyDummyMatchesVerify(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		params Params
	}{
		{name: "cheap", params: cheapParams()},
		{name: "default", params: DefaultParams()},
		{name: "OWASP minimum", params: OWASPMinimumParams()},
		{name: "odd sizes", params: Params{Memory: 72, Time: 2, Threads: 3, KeyLen: 24, SaltLen: 12}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			h, err := New(WithParams(tt.params))
			if err != nil {
				t.Fatal(err)
			}
			h.derive = rec.derive
			phc, err := h.Hash(t.Context(), "a stored password")
			if err != nil {
				t.Fatal(err)
			}
			rec.take()

			ok, _, err := h.Verify(t.Context(), phc, "cafe\u0301 guess!")
			if err != nil || ok {
				t.Fatalf("Verify = %v, %v", ok, err)
			}
			verify := rec.take()
			h.VerifyDummy(t.Context(), "cafe\u0301 guess!")
			dummy := rec.take()

			if len(verify) != 1 || len(dummy) != 1 {
				t.Fatalf("derivations: verify %d, dummy %d; want 1 each", len(verify), len(dummy))
			}
			v, d := verify[0], dummy[0]
			if v.p != tt.params || d.p != tt.params {
				t.Errorf("params: verify %+v, dummy %+v; want %+v", v.p, d.p, tt.params)
			}
			if v.salt != d.salt || !bytes.Equal(v.pw, d.pw) {
				t.Errorf("verify (salt %d, pw %q) and dummy (salt %d, pw %q) differ", v.salt, v.pw, d.salt, d.pw)
			}
		})
	}
}

func TestVerifyDummySkipsRejectedPasswords(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	h, err := New(WithParams(cheapParams()))
	if err != nil {
		t.Fatal(err)
	}
	h.derive = rec.derive
	h.VerifyDummy(t.Context(), strings.Repeat("a", DefaultMaxBytes+1))
	h.VerifyDummy(t.Context(), "nul\x00")
	if calls := rec.take(); len(calls) != 0 {
		t.Errorf("VerifyDummy derived %d times for passwords Verify rejects without deriving", len(calls))
	}
}

func FuzzVerify(f *testing.F) {
	for _, s := range []string{
		"$argon2id$v=19$m=256,t=2,p=1$c29tZXNhbHQ$nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4",
		"$argon2id$v=19$m=64,t=1,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=0256,t=2,p=1$c29tZXNhbHQ$nf65EOgLrQMR",
		"$argon2i$v=19$m=256,t=2,p=1$c29tZXNhbHQ$c29tZXNhbHQ",
		"$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy",
		"$argon2id$v=19$m=1048577,t=65,p=255$$",
		"",
		"$$$$$",
	} {
		f.Add(s, "password")
	}
	h, err := New(WithParams(cheapParams()), WithMinLength(1))
	if err != nil {
		f.Fatal(err)
	}
	h.derive = fakeDerive
	f.Fuzz(func(t *testing.T, phc, pw string) {
		p, salt, key, err := decode(phc)
		if err == nil {
			if got := encode(p, salt, key); got != phc {
				t.Fatalf("decode accepted a non-canonical string: %q re-encodes as %q", phc, got)
			}
			if p.check() != "" {
				t.Fatalf("decode returned out-of-bounds params %+v", p)
			}
		} else if !errors.Is(err, ErrMalformedHash) && !errors.Is(err, ErrUnsupportedHash) {
			t.Fatalf("decode error %v is neither malformed nor unsupported", err)
		}

		ok, rehash, err := h.Verify(t.Context(), phc, pw)
		if err != nil {
			if ok || rehash {
				t.Fatalf("Verify = %v, %v with error %v", ok, rehash, err)
			}
			if len(phc) >= 16 && strings.Contains(err.Error(), phc) {
				t.Fatalf("error %q quotes the stored hash", err)
			}
			if len(pw) >= 16 && strings.Contains(err.Error(), pw) {
				t.Fatalf("error %q quotes the password", err)
			}
		}
		if rehash && !ok {
			t.Fatal("needsRehash without a match")
		}
	})
}

func FuzzNormalize(f *testing.F) {
	for _, s := range []string{"password", "cafe\u0301", "\ufdfa", "\x00", "\xff", "\uff50\uff57", ""} {
		f.Add(s)
	}
	h, err := New(WithMinLength(1), WithMaxBytes(64))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, pw string) {
		b, err := h.Normalize(pw)
		if err != nil {
			if b != nil {
				t.Fatalf("Normalize returned bytes with error %v", err)
			}
			if !errors.Is(err, ErrTooShort) && !errors.Is(err, ErrTooLong) && !errors.Is(err, ErrInvalidCharacters) {
				t.Fatalf("unexpected error %v", err)
			}
			return
		}
		if len(b) == 0 || len(b) > 64 || bytes.IndexByte(b, 0) >= 0 {
			t.Fatalf("Normalize(%q) = %q outside policy", pw, b)
		}
		again, err := h.Normalize(string(b))
		if err != nil || !bytes.Equal(again, b) {
			t.Fatalf("Normalize is not idempotent: %q -> %q (%v)", b, again, err)
		}
	})
}

// fakeClock advances only when the fake derivation runs.
type fakeClock struct {
	now     time.Time
	perPass time.Duration
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) derive(_, _ []byte, p Params) []byte {
	c.now = c.now.Add(c.perPass * time.Duration(p.Time))
	return nil
}

func TestCalibrate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		target   time.Duration
		base     Params
		perPass  time.Duration
		wantTime uint32
		wantErr  error
	}{
		{name: "scales passes", target: 100 * time.Millisecond, base: cheapParams(), perPass: 10 * time.Millisecond, wantTime: 10},
		{name: "rounds up", target: 95 * time.Millisecond, base: cheapParams(), perPass: 10 * time.Millisecond, wantTime: 10},
		{name: "base is a floor", target: time.Millisecond, base: DefaultParams(), perPass: 10 * time.Millisecond, wantTime: 3},
		{name: "capped", target: time.Hour, base: cheapParams(), perPass: time.Millisecond, wantTime: MaxTime},
		{name: "target near MaxInt64 does not overflow", target: time.Duration(math.MaxInt64), base: cheapParams(), perPass: 2 * time.Nanosecond, wantTime: MaxTime},
		{name: "instant hardware", target: time.Second, base: cheapParams(), perPass: 0, wantTime: MaxTime},
		{name: "invalid base", target: time.Second, base: Params{}, wantErr: ErrInvalidConfig},
		{name: "zero target", target: 0, base: cheapParams(), wantErr: ErrInvalidConfig},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := &fakeClock{now: time.Unix(0, 0), perPass: tt.perPass}
			got, err := calibrate(t.Context(), tt.target, tt.base, clock.Now, clock.derive)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("calibrate error = %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			want := tt.base
			want.Time = tt.wantTime
			if got != want {
				t.Errorf("calibrate = %+v, want %+v", got, want)
			}
		})
	}
}

func TestCalibrateCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	clock := &fakeClock{now: time.Unix(0, 0), perPass: time.Millisecond}
	if _, err := calibrate(ctx, time.Second, cheapParams(), clock.Now, clock.derive); !errors.Is(err, context.Canceled) {
		t.Errorf("calibrate error = %v, want context.Canceled", err)
	}
}
