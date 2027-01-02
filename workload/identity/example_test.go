package identity_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/workload/identity"
)

func newManager(opts ...identity.Option) *identity.Manager {
	store := token.NewMemoryStore[identity.Claims]() // use a database in production
	m, err := identity.New(store, store, opts...)
	if err != nil {
		panic(err)
	}
	return m
}

func enroll(ctx context.Context, m *identity.Manager, workloadID string) (string, identity.Lease) {
	secret, _, err := m.CreateEnrollment(ctx, identity.EnrollmentInput{
		Claims: identity.Claims{WorkloadID: workloadID},
	})
	if err != nil {
		panic(err)
	}
	lease, l, err := m.Enroll(ctx, secret, netip.Addr{})
	if err != nil {
		panic(err)
	}
	return lease, l
}

// An orchestrator creates an enrollment; the workload exchanges it, once, for a
// lease and presents the lease token from then on.
func Example() {
	ctx := context.Background()
	m := newManager()

	// Orchestrator: decide what is true about the workload.
	enrollment, _, err := m.CreateEnrollment(ctx, identity.EnrollmentInput{
		Claims: identity.Claims{
			WorkloadID: "build-42",
			Attributes: map[string]string{"project": "website"},
		},
	})
	if err != nil {
		panic(err)
	}

	// Workload: exchange the enrollment token it was given.
	leaseToken, _, err := m.Enroll(ctx, enrollment, netip.Addr{})
	if err != nil {
		panic(err)
	}
	_, _, err = m.Enroll(ctx, enrollment, netip.Addr{})
	fmt.Println("second use:", err)

	// Server: learn who is calling.
	lease, err := m.Authenticate(ctx, leaseToken, netip.Addr{})
	if err != nil {
		panic(err)
	}
	fmt.Println(lease.Claims.WorkloadID, lease.Claims.Attributes["project"])
	// Output:
	// second use: identity: invalid credential
	// build-42 website
}

// A proxy authenticates each request from its Proxy-Authorization header. A
// refused token and a broken store get different answers.
func ExampleManager_Authenticate() {
	ctx := context.Background()
	m := newManager()
	leaseToken, _ := enroll(ctx, m, "build-42")

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, value, _ := strings.Cut(r.Header.Get("Proxy-Authorization"), " ")
		var secret string
		if user, err := base64.StdEncoding.DecodeString(value); err == nil && strings.EqualFold(scheme, "Basic") {
			_, secret, _ = strings.Cut(string(user), ":")
		}
		// RemoteAddr is the peer: right only without a proxy in between.
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		lease, err := m.Authenticate(r.Context(), secret, peer.Addr())
		switch {
		case errors.Is(err, identity.ErrInvalid):
			w.WriteHeader(http.StatusProxyAuthRequired)
		case err != nil:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			_, _ = fmt.Fprint(w, "hello, ", lease.Claims.WorkloadID)
		}
	})

	for _, secret := range []string{leaseToken, "wrong"} {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
		req.Header.Set("Proxy-Authorization",
			"Basic "+base64.StdEncoding.EncodeToString([]byte("workload:"+secret)))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		fmt.Println(rec.Code, rec.Body.String())
	}
	// Output:
	// 200 hello, build-42
	// 407
}

// The name of a lease is one string that no other workload or lease has: one
// form with the lease, for an audit log, and one without, for a rule about the
// workload.
func ExampleName() {
	lease := identity.Lease{
		ID:     "tok_01j9zyx",
		Claims: identity.Claims{Tenant: "acme", WorkloadID: "build-42"},
	}
	name := lease.Name()
	fmt.Println(name)
	name.LeaseID = ""
	fmt.Println(name)

	// Separators inside a part are escaped, so these two stay apart.
	fmt.Println(identity.Name{Tenant: "acme/build", WorkloadID: "42"})
	fmt.Println(identity.Name{Tenant: "acme", WorkloadID: "build/42"})
	// Output:
	// acme/build-42@tok_01j9zyx
	// acme/build-42
	// acme%2Fbuild/42
	// acme/build%2F42
}

// ParseName reads a name back, for example from an audit record, and refuses
// any other spelling of it.
func ExampleParseName() {
	name, err := identity.ParseName("acme/build%2F42@tok_01j9zyx")
	if err != nil {
		panic(err)
	}
	fmt.Println(name.Tenant, name.WorkloadID, name.LeaseID)

	_, err = identity.ParseName("acme/build%2f42")
	fmt.Println(errors.Is(err, identity.ErrInvalidName))
	// Output:
	// acme build/42 tok_01j9zyx
	// true
}

// A workload renews its lease well before it ends.
func ExampleManager_Renew() {
	ctx := context.Background()
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	m := newManager(identity.WithClock(func() time.Time { return now }))
	leaseToken, lease := enroll(ctx, m, "agent-1")
	fmt.Println("ends", lease.ExpiresAt.Format(time.TimeOnly))

	now = now.Add(10 * time.Minute)
	lease, err := m.Renew(ctx, leaseToken, netip.Addr{})
	if err != nil {
		panic(err)
	}
	fmt.Println("ends", lease.ExpiresAt.Format(time.TimeOnly))
	// Output:
	// ends 12:15:00
	// ends 12:25:00
}

// Revoking a workload ends its leases and unused enrollments, and tells the
// server which connections to close.
func ExampleManager_Revoke() {
	ctx := context.Background()
	m := newManager(identity.WithOnRevoke(func(_ context.Context, r identity.Revocation) {
		if r.Err != nil {
			fmt.Println("disconnect everything of", r.WorkloadID)
			return
		}
		fmt.Println("disconnect", len(r.LeaseIDs), "lease of", r.WorkloadID)
	}))
	leaseToken, _ := enroll(ctx, m, "build-42")

	if _, err := m.Revoke(ctx, "", "build-42"); err != nil {
		panic(err)
	}
	_, err := m.Authenticate(ctx, leaseToken, netip.Addr{})
	fmt.Println(err)
	// Output:
	// disconnect 1 lease of build-42
	// identity: invalid credential
}

// A server rechecks the leases behind its open connections, which also catches
// expiry and revocations made by other processes.
func ExampleManager_Validate() {
	ctx := context.Background()
	m := newManager()
	_, lease := enroll(ctx, m, "build-42")
	open := []string{lease.ID} // what the server keeps per connection

	check := func() {
		for _, id := range open {
			_, err := m.Validate(ctx, id)
			fmt.Println("still valid:", err == nil)
		}
	}
	check()
	if err := m.RevokeLease(ctx, "", lease.ID); err != nil {
		panic(err)
	}
	check()
	// Output:
	// still valid: true
	// still valid: false
}

// An administrator sees the leases of one tenant.
func ExampleManager_List() {
	ctx := context.Background()
	m := newManager()
	enroll(ctx, m, "build-42")

	leases, err := m.List(ctx, "", "")
	if err != nil {
		panic(err)
	}
	for _, l := range leases {
		fmt.Println(l.Claims.WorkloadID)
	}
	// Output: build-42
}
