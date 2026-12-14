package sqlitedb_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// fakeClock is a settable clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newClock() *fakeClock { return &fakeClock{now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)} }

var (
	errFull    = codeError{13, "database or disk is full"}
	errIO      = codeError{10, "disk I/O error"}
	errBusy    = codeError{5, "database is locked"}
	errCorrupt = codeError{11, "database disk image is malformed"}
)

func TestHealthObserve(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		steps  func(h *sqlitedb.Health, c *fakeClock)
		want   sqlitedb.HealthState
		reason string
	}{
		{"fresh is ok", func(*sqlitedb.Health, *fakeClock) {}, sqlitedb.HealthOK, ""},
		{"full degrades", func(h *sqlitedb.Health, _ *fakeClock) { h.Observe(errFull) }, sqlitedb.HealthDegraded, "database disk full"},
		{"io degrades", func(h *sqlitedb.Health, _ *fakeClock) { h.Observe(errIO) }, sqlitedb.HealthDegraded, "database I/O error"},
		{"io clears on success", func(h *sqlitedb.Health, _ *fakeClock) { h.Observe(errIO); h.Observe(nil) }, sqlitedb.HealthOK, ""},
		{"repeated io fails", func(h *sqlitedb.Health, _ *fakeClock) {
			for range sqlitedb.IOFailThreshold {
				h.Observe(errIO)
			}
		}, sqlitedb.HealthFailed, "repeated database I/O errors"},
		{"io streak is broken by success", func(h *sqlitedb.Health, _ *fakeClock) {
			for range sqlitedb.IOFailThreshold - 1 {
				h.Observe(errIO)
			}
			h.Observe(nil)
			h.Observe(errIO)
		}, sqlitedb.HealthDegraded, "database I/O error"},
		{"corruption fails", func(h *sqlitedb.Health, _ *fakeClock) { h.Observe(errCorrupt) }, sqlitedb.HealthFailed, "database corruption detected"},
		{
			"failed is sticky", func(h *sqlitedb.Health, _ *fakeClock) {
				h.Observe(errCorrupt)
				h.Observe(nil)
				h.Degrade("x")
				h.Recover("x")
			},
			sqlitedb.HealthFailed, "database corruption detected",
		},
		{"short busy is ok", func(h *sqlitedb.Health, c *fakeClock) {
			h.Observe(errBusy)
			c.Advance(sqlitedb.BusyDegradeAfter)
			h.Observe(errBusy)
		}, sqlitedb.HealthOK, ""},
		{"long busy degrades", func(h *sqlitedb.Health, c *fakeClock) {
			h.Observe(errBusy)
			c.Advance(sqlitedb.BusyDegradeAfter + time.Second)
			h.Observe(errBusy)
		}, sqlitedb.HealthDegraded, "database writer busy for more than 30s"},
		{"busy clears on success", func(h *sqlitedb.Health, c *fakeClock) {
			h.Observe(errBusy)
			c.Advance(time.Minute)
			h.Observe(errBusy)
			h.Observe(nil)
		}, sqlitedb.HealthOK, ""},
		{"busy does not hide full", func(h *sqlitedb.Health, c *fakeClock) {
			h.Observe(errFull)
			h.Observe(errBusy)
			c.Advance(time.Minute)
			h.Observe(errBusy)
			h.Observe(errIO)
		}, sqlitedb.HealthDegraded, "database disk full"},
		{
			"success does not clear full", func(h *sqlitedb.Health, _ *fakeClock) { h.Observe(errFull); h.Observe(nil) },
			sqlitedb.HealthDegraded, "database disk full",
		},
		{"unrelated errors are ignored", func(h *sqlitedb.Health, _ *fakeClock) { h.Observe(errors.New("no such table")) }, sqlitedb.HealthOK, ""},
		{"degrade and recover", func(h *sqlitedb.Health, _ *fakeClock) { h.Degrade("low space"); h.Recover("low space") }, sqlitedb.HealthOK, ""},
		{
			"recover needs the same reason", func(h *sqlitedb.Health, _ *fakeClock) { h.Degrade("low space"); h.Recover("other") },
			sqlitedb.HealthDegraded, "low space",
		},
		{
			"success does not clear external", func(h *sqlitedb.Health, _ *fakeClock) { h.Degrade("low space"); h.Observe(nil) },
			sqlitedb.HealthDegraded, "low space",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newClock()
			h := sqlitedb.NewHealth(sqlitedb.WithHealthClock(c.Now), nil)
			tt.steps(h, c)
			got := h.Status()
			if got.State != tt.want || got.Reason != tt.reason {
				t.Errorf("status = %+v, want state %q reason %q", got, tt.want, tt.reason)
			}
		})
	}
}

func TestHealthSince(t *testing.T) {
	t.Parallel()
	c := newClock()
	h := sqlitedb.NewHealth(sqlitedb.WithHealthClock(c.Now))
	start := c.Now()
	if got := h.Status().Since; !got.Equal(start) {
		t.Fatalf("initial Since = %v, want %v", got, start)
	}
	c.Advance(time.Hour)
	h.Observe(errFull)
	changed := c.Now()
	c.Advance(time.Hour)
	h.Observe(errFull) // same state and reason: Since stays
	if got := h.Status().Since; !got.Equal(changed) {
		t.Errorf("Since = %v, want %v", got, changed)
	}
}

// A full database accepts writes again only once the probe succeeds.
func TestHealthSpaceProbe(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		probeErr   error
		observe    error
		wantWrites bool
		wantProbes int
	}{
		{"probe succeeds", nil, errFull, true, 1},
		{"probe fails", errFull, errFull, false, 1},
		{"not full: no probe", nil, errIO, false, 0},
		{"healthy: no probe", nil, nil, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			probes := 0
			h := sqlitedb.NewHealth(sqlitedb.WithSpaceProbe(func(context.Context) error {
				probes++
				return tt.probeErr
			}))
			if tt.observe != nil {
				h.Observe(tt.observe)
			}
			if got := h.AcceptsWrites(t.Context()); got != tt.wantWrites {
				t.Errorf("AcceptsWrites = %v, want %v", got, tt.wantWrites)
			}
			if probes != tt.wantProbes {
				t.Errorf("probes = %d, want %d", probes, tt.wantProbes)
			}
		})
	}
}

func TestHealthNoProbeNeverClearsFull(t *testing.T) {
	t.Parallel()
	h := sqlitedb.NewHealth()
	h.Observe(errFull)
	if h.AcceptsWrites(t.Context()) {
		t.Error("AcceptsWrites = true without a probe")
	}
}

// Only one probe runs at a time.
func TestHealthProbeOneAtATime(t *testing.T) {
	t.Parallel()
	started, release := make(chan struct{}), make(chan struct{})
	probes := 0
	h := sqlitedb.NewHealth(sqlitedb.WithSpaceProbe(func(context.Context) error {
		probes++
		close(started)
		<-release
		return nil
	}))
	h.Observe(errFull)
	done := make(chan struct{})
	go func() { h.ProbeSpace(t.Context()); close(done) }()
	<-started
	h.ProbeSpace(t.Context()) // returns at once: a probe is running
	if h.Status().State != sqlitedb.HealthDegraded {
		t.Error("state changed before the probe finished")
	}
	close(release)
	<-done
	if probes != 1 || h.Status().State != sqlitedb.HealthOK {
		t.Errorf("probes = %d, state = %q", probes, h.Status().State)
	}
}

// The DB feeds its tracker with write transactions and recovers with its own
// space probe.
func TestDBHealth(t *testing.T) {
	t.Parallel()
	c := newClock()
	db := openDB(t, sqlitedb.WithClock(c.Now))
	ctx := t.Context()
	h := db.Health()
	if !h.AcceptsWrites(ctx) {
		t.Fatal("new DB does not accept writes")
	}
	if got := h.Status().Since; !got.Equal(c.Now()) {
		t.Errorf("Since = %v, want the DB clock %v", got, c.Now())
	}
	err := db.Tx(ctx, "full", func(*sqlitedb.Tx) error { return errFull })
	if !sqlitedb.IsFull(err) {
		t.Fatalf("Tx = %v", err)
	}
	if h.Status().State != sqlitedb.HealthDegraded {
		t.Fatalf("state after a full error = %q", h.Status().State)
	}
	// A reader's success does not clear it, a successful write transaction
	// does not either, but the probe (a real committed write) does.
	if err := db.ReadTx(ctx, "read", func(*sqlitedb.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := db.Tx(ctx, "ok", func(*sqlitedb.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if h.Status().State != sqlitedb.HealthDegraded {
		t.Fatal("a small transaction cleared the full state")
	}
	if !h.AcceptsWrites(ctx) {
		t.Fatalf("AcceptsWrites false after the probe: %+v", h.Status())
	}
	// The probe leaves nothing in the schema.
	var n int
	if err := db.Read().QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name LIKE '%probe%'").Scan(&n); err != nil || n != 0 {
		t.Errorf("probe tables = %d, err %v", n, err)
	}
}

func TestDBHealthReadsAreNotObserved(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	_ = db.ReadTx(t.Context(), "read", func(*sqlitedb.Tx) error { return errCorrupt })
	if got := db.Health().Status().State; got != sqlitedb.HealthOK {
		t.Errorf("state = %q, want ok: read errors are not observed", got)
	}
}
