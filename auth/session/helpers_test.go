package session_test

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

// t0 is the start time of every fake clock.
var t0 = time.Date(2030, 5, 6, 7, 0, 0, 0, time.UTC)

// fakeClock is a settable clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *fakeClock { return &fakeClock{now: t0} }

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

// auditLog records audit events.
type auditLog struct {
	mu     sync.Mutex
	events []session.Event
}

func (a *auditLog) hook(_ context.Context, e session.Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

// last returns the last event, or the zero Event.
func (a *auditLog) last() session.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.events) == 0 {
		return session.Event{}
	}
	return a.events[len(a.events)-1]
}

// env is a manager over a memory store with a fake clock and audit log.
type env struct {
	m     *session.Manager
	st    *session.MemoryStore
	clock *fakeClock
	audit *auditLog
}

func newEnv(tb testing.TB, opts ...session.Option) *env {
	tb.Helper()
	e := &env{st: session.NewMemoryStore(), clock: newClock(), audit: &auditLog{}}
	opts = append([]session.Option{session.WithClock(e.clock.Now), session.WithAudit(e.audit.hook)}, opts...)
	m, err := session.NewManager(e.st, opts...)
	if err != nil {
		tb.Fatalf("NewManager: %v", err)
	}
	e.m = m
	return e
}

// create starts a session for alice, failing the test on error.
func (e *env) create(tb testing.TB, in session.CreateInput) (string, session.Session) {
	tb.Helper()
	if in.UserID == "" {
		in.UserID = "alice"
	}
	tok, s, err := e.m.Create(tb.Context(), in)
	if err != nil {
		tb.Fatalf("Create: %v", err)
	}
	return tok, s
}

// sameSession reports whether a and b have equal exported fields.
func sameSession(a, b session.Session) bool {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	for i := range va.NumField() {
		if !va.Type().Field(i).IsExported() {
			continue
		}
		if !reflect.DeepEqual(va.Field(i).Interface(), vb.Field(i).Interface()) {
			return false
		}
	}
	return true
}
