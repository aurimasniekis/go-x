package identity_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/workload/identity"
)

// stuckStore never finishes revoking the records named in stuck.
type stuckStore struct {
	*hooked
	stuck map[string]bool
}

func (s stuckStore) Revoke(ctx context.Context, id string, at time.Time) error {
	if s.stuck[id] {
		<-ctx.Done()
		// Time passes between two writes, which a fake clock does not do by
		// itself: without it the fifth write's deadline is the step's.
		time.Sleep(time.Nanosecond)
		return ctx.Err()
	}
	return s.hooked.Revoke(ctx, id, at)
}

// A write that hangs costs its own 2 seconds, not the others' revocation.
func TestRevokeWithHungRecords(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		leases, stuck int // the oldest ones are stuck
		took          time.Duration
		alive         int    // leases that still work afterwards
		left          string // what the error says about those not written
	}{
		{"the oldest of three", 3, 1, 2 * time.Second, 1, ""},
		{"four of six", 6, 4, 8 * time.Second, 4, ""},
		{"five use up the step", 7, 5, 10 * time.Second, 7, "2 records not revoked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				store := stuckStore{hooked: newStore(), stuck: map[string]bool{}}
				m, err := identity.New(newStore(), store)
				if err != nil {
					t.Fatal(err)
				}
				var raws, ids []string
				for i := range tt.leases {
					enroll, _, err := m.CreateEnrollment(t.Context(), identity.EnrollmentInput{Claims: claims("", "job")})
					if err != nil {
						t.Fatal(err)
					}
					raw, l, err := m.Enroll(t.Context(), enroll, noAddr)
					if err != nil {
						t.Fatal(err)
					}
					raws, ids = append(raws, raw), append(ids, l.ID)
					store.stuck[l.ID] = i < tt.stuck
					time.Sleep(time.Second)
				}

				// A second call meets the same records in the same order.
				for range 2 {
					began := time.Now()
					got, err := m.Revoke(t.Context(), "", "job")
					wantErr(t, err, context.DeadlineExceeded)
					if took := time.Since(began).Truncate(time.Millisecond); took != tt.took {
						t.Errorf("took %s, want %s", took, tt.took)
					}
					if tt.left != "" && !strings.Contains(err.Error(), tt.left) {
						t.Errorf("error = %v, want %q", err, tt.left)
					}
					// One line for each hung write and one for all the rest.
					if n := strings.Count(err.Error(), "\n") + 1; n > min(tt.stuck, 5)+1 {
						t.Errorf("error has %d lines: %v", n, err)
					}
					if !slices.Equal(got.LeaseIDs, ids) {
						t.Errorf("LeaseIDs = %v, want %v", got.LeaseIDs, ids)
					}
					alive := 0
					for _, raw := range raws {
						if _, err := m.Authenticate(t.Context(), raw, noAddr); err == nil {
							alive++
						}
					}
					if alive != tt.alive {
						t.Errorf("%d leases work, want %d", alive, tt.alive)
					}
					ids, got.LeaseIDs = ids[:0:0], nil
					left, err := m.List(t.Context(), "", "job")
					if err != nil {
						t.Fatal(err)
					}
					for _, l := range left {
						ids = append(ids, l.ID)
					}
				}
			})
		})
	}
}

// oneBadReading is a clock that returns the zero time on one reading only.
type oneBadReading struct {
	mu    sync.Mutex
	reads int
	bad   int // 0: none
}

func (c *oneBadReading) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	if c.reads == c.bad {
		return time.Time{}
	}
	return start
}

// arm makes the n-th reading from now on the bad one.
func (c *oneBadReading) arm(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads, c.bad = 0, n
}

// disarm reports whether the bad reading was taken and makes the clock good.
func (c *oneBadReading) disarm() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	hit := c.bad != 0 && c.reads >= c.bad
	c.bad = 0
	return hit
}

// auth/token reads the clock itself. Whichever single reading of a call is the
// bad one, the call fails and leaves nothing that works twice or survives a
// revocation that reported success.
func TestOneBadClockReading(t *testing.T) {
	t.Parallel()
	type fixture struct {
		m                  *identity.Manager
		enroll, raw, lease string
	}
	tests := []struct {
		name string
		call func(ctx context.Context, f fixture) error
	}{
		{"CreateEnrollment", func(ctx context.Context, f fixture) error {
			_, _, err := f.m.CreateEnrollment(ctx, identity.EnrollmentInput{Claims: claims("", "job")})
			return err
		}},
		{"Enroll", func(ctx context.Context, f fixture) error {
			_, _, err := f.m.Enroll(ctx, f.enroll, noAddr)
			return err
		}},
		{"Authenticate", func(ctx context.Context, f fixture) error {
			_, err := f.m.Authenticate(ctx, f.raw, noAddr)
			return err
		}},
		{"Renew", func(ctx context.Context, f fixture) error {
			_, err := f.m.Renew(ctx, f.raw, noAddr)
			return err
		}},
		{"Validate", func(ctx context.Context, f fixture) error {
			_, err := f.m.Validate(ctx, f.lease)
			return err
		}},
		{"List", func(ctx context.Context, f fixture) error {
			_, err := f.m.List(ctx, "", "")
			return err
		}},
		{"Revoke", func(ctx context.Context, f fixture) error {
			_, err := f.m.Revoke(ctx, "", "job")
			return err
		}},
		{"RevokeLease", func(ctx context.Context, f fixture) error {
			return f.m.RevokeLease(ctx, "", f.lease)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			n := 1
			for ; ; n++ {
				ctx := t.Context()
				clock := &oneBadReading{}
				store := token.NewMemoryStore[identity.Claims]()
				m, err := identity.New(store, store, identity.WithClock(clock.Now))
				if err != nil {
					t.Fatal(err)
				}
				newEnrollment := func() string {
					raw, _, err := m.CreateEnrollment(ctx, identity.EnrollmentInput{Claims: claims("", "job")})
					if err != nil {
						t.Fatal(err)
					}
					return raw
				}
				raw, l, err := m.Enroll(ctx, newEnrollment(), noAddr)
				if err != nil {
					t.Fatal(err)
				}
				f := fixture{m: m, enroll: newEnrollment(), raw: raw, lease: l.ID}

				clock.arm(n)
				err = tt.call(ctx, f)
				if !clock.disarm() {
					if err != nil {
						t.Fatalf("with a good clock: %v", err)
					}
					break
				}
				if err == nil || !strings.Contains(err.Error(), "Unix epoch") {
					t.Fatalf("reading %d: error = %v, want a clock failure", n, err)
				}
				used := 0
				for range 2 {
					if _, _, err := m.Enroll(ctx, f.enroll, noAddr); err == nil {
						used++
					}
				}
				if used > 1 {
					t.Fatalf("reading %d: the enrollment worked %d times", n, used)
				}
				if _, err := m.Revoke(ctx, "", "job"); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Authenticate(ctx, f.raw, noAddr); err == nil {
					t.Fatalf("reading %d: the lease survived", n)
				}
			}
			if n == 1 {
				t.Fatal("the call did not read the clock")
			}
		})
	}
}
