package identity_test

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/workload/identity"
)

// plainStore hides the optional interfaces of MemoryStore.
type plainStore struct{ token.Store[identity.Claims] }

func TestNew(t *testing.T) {
	t.Parallel()
	ok := token.NewMemoryStore[identity.Claims]()
	opt := func(o ...identity.Option) []identity.Option { return o }
	tests := []struct {
		name                string
		enrollments, leases token.Store[identity.Claims]
		opts                []identity.Option
		want                error
	}{
		{"nil enrollment store", nil, ok, nil, nil},
		{"nil lease store", ok, nil, nil, nil},
		{"no revoke reports", plainStore{ok}, ok, nil, token.ErrRevokeReportUnsupported},
		{"no updates", ok, plainStore{ok}, nil, token.ErrUpdateUnsupported},
		{"nil option", ok, ok, opt(nil), nil},
		{"enrollment lifetime too short", ok, ok, opt(identity.WithEnrollmentTTL(identity.MinTTL - 1)), nil},
		{"enrollment lifetime too long", ok, ok, opt(identity.WithEnrollmentTTL(identity.MaxTTL + 1)), nil},
		{"lease lifetime too short", ok, ok, opt(identity.WithLeaseTTL(0)), nil},
		{"lease lifetime too long", ok, ok, opt(identity.WithLeaseTTL(identity.MaxTTL + 1)), nil},
		{"lease longer than the maximum", ok, ok, opt(identity.WithMaxLifetime(identity.DefaultLeaseTTL - 1)), nil},
		{"maximum too short", ok, ok, opt(identity.WithLeaseTTL(identity.MinTTL), identity.WithMaxLifetime(identity.MinTTL-1)), nil},
		{"bad prefix", ok, ok, opt(identity.WithTokenPrefix("no spaces")), token.ErrInvalidFormat},
		{"nil hasher", ok, ok, opt(identity.WithHasher(nil)), nil},
		{"nil clock", ok, ok, opt(identity.WithClock(nil)), nil},
		{"nil recorder", ok, ok, opt(identity.WithAudit(nil)), nil},
		{"nil hook", ok, ok, opt(identity.WithOnRevoke(nil)), nil},
		{"nil logger", ok, ok, opt(identity.WithLogger(nil)), nil},
		{"unknown action", ok, ok, opt(identity.WithBestEffortAudit("workload.revoke")), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := identity.New(tt.enrollments, tt.leases, tt.opts...)
			wantErr(t, err, identity.ErrInvalidOption)
			if tt.want != nil {
				wantErr(t, err, tt.want)
			}
		})
	}
}

func TestPrefixHasherAndBounds(t *testing.T) {
	t.Parallel()
	h, err := token.NewHMAC("workloads", token.HMACKey{Version: 1, Secret: []byte(strings.Repeat("k", 32))})
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, identity.WithTokenPrefix("acme"), identity.WithHasher(h),
		identity.WithEnrollmentTTL(time.Hour), identity.WithLeaseTTL(time.Hour), identity.WithMaxLifetime(time.Hour))
	enroll, en := e.enrollment(t, claims("", "job"))
	raw, l, err := e.m.Enroll(t.Context(), enroll, noAddr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enroll, "acme_enroll_") || !strings.HasPrefix(raw, "acme_lease_") ||
		en.ExpiresAt != start.Add(time.Hour) || l.ExpiresAt != start.Add(time.Hour) {
		t.Fatalf("%+v %+v", en, l)
	}
	// Another hasher does not find the token.
	_, err = e.manager(t, identity.WithTokenPrefix("acme")).Authenticate(t.Context(), raw, noAddr)
	wantRefused(t, err)
	if _, err := e.m.Authenticate(t.Context(), raw, noAddr); err != nil {
		t.Fatal(err)
	}
}
