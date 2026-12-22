package session_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/session/sessiontest"
)

func TestPurgeRetention(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	const retention = 30 * day
	// Each case ends a session at end after its creation; the purge must
	// keep it until retention after that.
	tests := []struct {
		name     string
		idle     time.Duration
		absolute time.Duration
		revoke   bool // revoke at once
		end      time.Duration
	}{
		{name: "revoked", idle: time.Hour, absolute: 12 * time.Hour, revoke: true},
		{name: "idle", idle: time.Hour, absolute: 12 * time.Hour, end: time.Hour},
		{name: "expired", idle: 12 * time.Hour, absolute: 12 * time.Hour, end: 12 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, session.WithRetention(retention), session.WithIdle(tt.idle), session.WithAbsolute(tt.absolute))
			token, _ := e.create(t, session.CreateInput{})
			if tt.revoke {
				if err := e.m.Revoke(t.Context(), token, ""); err != nil {
					t.Fatalf("Revoke: %v", err)
				}
			}
			purge := func(want int64) {
				t.Helper()
				n, err := e.m.Purge(t.Context())
				if err != nil || n != want {
					t.Fatalf("Purge = %d, %v; want %d", n, err, want)
				}
			}
			e.clock.Advance(tt.end + retention - time.Second)
			purge(0)
			if _, err := e.m.Validate(t.Context(), token); !errors.Is(err, session.ErrUnauthorized) {
				t.Errorf("a retained session = %v, want ErrUnauthorized", err)
			}
			e.clock.Advance(time.Second)
			purge(1)
			if e.st.Len() != 0 {
				t.Errorf("Len = %d, want 0", e.st.Len())
			}
		})
	}
}

// The memory store keeps the contract of every optional interface; run
// the suite here too so that its coverage counts for this package.
func TestMemoryStoreContract(t *testing.T) {
	t.Parallel()
	sessiontest.Run(t, func(*testing.T) session.Store { return session.NewMemoryStore() })
}

func TestRetentionOption(t *testing.T) {
	t.Parallel()
	plain := bareStore{session.NewMemoryStore()}
	tests := []struct {
		name  string
		store session.Store
		d     time.Duration
		want  error
	}{
		{"none on a plain store", plain, 0, nil},
		{"plain store", plain, time.Hour, session.ErrInvalidOption},
		{"negative", session.NewMemoryStore(), -time.Hour, session.ErrInvalidOption},
		{"supported", session.NewMemoryStore(), time.Hour, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := session.NewManager(tt.store, session.WithRetention(tt.d)); !errors.Is(err, tt.want) {
				t.Errorf("NewManager = %v, want %v", err, tt.want)
			}
		})
	}
}
