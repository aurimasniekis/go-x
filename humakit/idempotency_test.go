package humakit_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
)

type created struct {
	ID int `json:"id"`
}

func newIdem(t *testing.T, opts ...humakit.MemoryIdempotencyStoreOption) *humakit.Idempotency {
	t.Helper()
	s, err := humakit.NewMemoryIdempotencyStore(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return &humakit.Idempotency{Store: s}
}

func TestIdempotentReplay(t *testing.T) {
	t.Parallel()
	ix := newIdem(t)
	var runs atomic.Int32
	fn := func() (created, error) { return created{ID: int(runs.Add(1))}, nil }
	ctx := context.Background()
	const key = "key-12345678"

	first, replayed, err := humakit.Idempotent(ctx, ix, "u1:create", key, map[string]string{"n": "a"}, fn)
	if err != nil || replayed || first.ID != 1 {
		t.Fatalf("first = (%+v, %v, %v)", first, replayed, err)
	}
	again, replayed, err := humakit.Idempotent(ctx, ix, "u1:create", key, map[string]string{"n": "a"}, fn)
	if err != nil || !replayed || again.ID != 1 || runs.Load() != 1 {
		t.Fatalf("replay = (%+v, %v, %v), runs=%d", again, replayed, err, runs.Load())
	}
	// Another scope is another key.
	other, replayed, err := humakit.Idempotent(ctx, ix, "u2:create", key, map[string]string{"n": "a"}, fn)
	if err != nil || replayed || other.ID != 2 {
		t.Fatalf("other scope = (%+v, %v, %v)", other, replayed, err)
	}
	// Same key, different request.
	_, _, err = humakit.Idempotent(ctx, ix, "u1:create", key, map[string]string{"n": "b"}, fn)
	if !errors.Is(err, apperr.ErrConflict) || runs.Load() != 2 {
		t.Fatalf("different request err = %v, runs=%d", err, runs.Load())
	}
}

func TestIdempotentKeyValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		key  string
		bad  bool
	}{
		{"empty runs without storing", "", false},
		{"short", "abc", true},
		{"long", strings.Repeat("a", 129), true},
		{"space", "has space 123", true},
		{"non ascii", "kľúč-12345678", true},
		{"ok", strings.Repeat("a", 128), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ix := newIdem(t)
			ran := false
			_, replayed, err := humakit.Idempotent(t.Context(), ix, "s", tc.key, nil, func() (int, error) { ran = true; return 1, nil })
			if tc.bad {
				if !errors.Is(err, apperr.ErrInvalid) || ran {
					t.Fatalf("err = %v, ran = %v", err, ran)
				}
				return
			}
			if err != nil || !ran || replayed {
				t.Fatalf("err = %v, ran = %v, replayed = %v", err, ran, replayed)
			}
		})
	}
}

func TestIdempotentNoKeyNeverStores(t *testing.T) {
	t.Parallel()
	ix := newIdem(t)
	var runs int
	for range 2 {
		if _, _, err := humakit.Idempotent(t.Context(), ix, "s", "", nil, func() (int, error) { runs++; return runs, nil }); err != nil {
			t.Fatal(err)
		}
	}
	if runs != 2 {
		t.Errorf("runs = %d, want 2", runs)
	}
}

func TestIdempotentErrorsAreNotStored(t *testing.T) {
	t.Parallel()
	ix := newIdem(t)
	boom := errors.New("boom")
	const key = "key-12345678"
	if _, _, err := humakit.Idempotent(t.Context(), ix, "s", key, nil, func() (int, error) { return 0, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	v, replayed, err := humakit.Idempotent(t.Context(), ix, "s", key, nil, func() (int, error) { return 7, nil })
	if err != nil || replayed || v != 7 {
		t.Fatalf("retry = (%d, %v, %v)", v, replayed, err)
	}
}

func TestIdempotentUnencodable(t *testing.T) {
	t.Parallel()
	ix := newIdem(t)
	const key = "key-12345678"
	if _, _, err := humakit.Idempotent(t.Context(), ix, "s", key, make(chan int), func() (int, error) { return 1, nil }); err == nil {
		t.Error("unencodable request: want error")
	}
	if _, _, err := humakit.Idempotent(t.Context(), ix, "s", key, nil, func() (chan int, error) { return make(chan int), nil }); err == nil {
		t.Error("unencodable result: want error")
	}
}

type brokenStore struct {
	getErr, putErr error
	rec            humakit.IdempotencyRecord
	found          bool
}

func (b *brokenStore) Get(context.Context, string) (humakit.IdempotencyRecord, bool, error) {
	return b.rec, b.found, b.getErr
}

func (b *brokenStore) Put(context.Context, string, humakit.IdempotencyRecord) error { return b.putErr }

func TestIdempotentStoreFailures(t *testing.T) {
	t.Parallel()
	const key = "key-12345678"
	boom := errors.New("store down")
	run := func(s humakit.IdempotencyStore) (int, bool, error) {
		return humakit.Idempotent(t.Context(), &humakit.Idempotency{Store: s}, "s", key, nil, func() (int, error) { return 5, nil })
	}
	if _, _, err := run(&brokenStore{getErr: boom}); !errors.Is(err, boom) {
		t.Errorf("get failure err = %v", err)
	}
	if v, replayed, err := run(&brokenStore{putErr: boom}); err != nil || replayed || v != 5 {
		t.Errorf("put failure = (%d, %v, %v), want the result anyway", v, replayed, err)
	}
	// A stored body that does not decode into the result type is an error.
	hash := humakit.IdempotencyRecord{Body: []byte("not json")}
	s := &brokenStore{found: true, rec: hash}
	if _, _, err := run(s); err == nil {
		t.Error("undecodable stored body: want error")
	}
}

func TestIdempotentConcurrentSameKeyRunsOnce(t *testing.T) {
	t.Parallel()
	ix := newIdem(t)
	var runs atomic.Int32
	var wg sync.WaitGroup
	results := make([]created, 8)
	for i := range results {
		wg.Go(func() {
			v, _, err := humakit.Idempotent(context.Background(), ix, "s", "key-12345678", "same", func() (created, error) {
				return created{ID: int(runs.Add(1))}, nil
			})
			if err != nil {
				t.Error(err)
			}
			results[i] = v
		})
	}
	wg.Wait()
	if runs.Load() != 1 {
		t.Fatalf("fn ran %d times", runs.Load())
	}
	for _, v := range results {
		if v.ID != 1 {
			t.Fatalf("results = %v", results)
		}
	}
}

func TestMemoryStoreExpiry(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	ix := newIdem(t, humakit.WithClock(clock), humakit.WithIdempotencyTTL(time.Hour))
	var runs int
	do := func(key string) (int, bool) {
		v, replayed, err := humakit.Idempotent(t.Context(), ix, "s", key, nil, func() (int, error) { runs++; return runs, nil })
		if err != nil {
			t.Fatal(err)
		}
		return v, replayed
	}
	do("key-aaaaaaaa")
	advance(59 * time.Minute)
	if v, replayed := do("key-aaaaaaaa"); !replayed || v != 1 {
		t.Fatalf("before expiry = (%d, %v)", v, replayed)
	}
	do("key-bbbbbbbb") // sweeps nothing yet
	advance(2 * time.Minute)
	if v, replayed := do("key-aaaaaaaa"); replayed || v != 3 {
		t.Fatalf("after expiry = (%d, %v)", v, replayed)
	}
	advance(2 * time.Hour)
	do("key-cccccccc") // Put drops the expired records
}

func TestMemoryStoreOptions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opt  humakit.MemoryIdempotencyStoreOption
	}{
		{"zero ttl", humakit.WithIdempotencyTTL(0)},
		{"negative ttl", humakit.WithIdempotencyTTL(-time.Second)},
		{"nil clock", humakit.WithClock(nil)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := humakit.NewMemoryIdempotencyStore(tc.opt); !errors.Is(err, humakit.ErrInvalidOption) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
