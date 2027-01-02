package identity_test

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/workload/identity"
)

func TestNameString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   identity.Name
		want string
	}{
		{"workload", identity.Name{Tenant: "acme", WorkloadID: "job"}, "acme/job"},
		{"lease", identity.Name{Tenant: "acme", WorkloadID: "job", LeaseID: "tok_1"}, "acme/job@tok_1"},
		{"no tenant", identity.Name{WorkloadID: "job"}, "/job"},
		{"slash in tenant", identity.Name{Tenant: "a/b", WorkloadID: "c"}, "a%2Fb/c"},
		{"slash in workload", identity.Name{Tenant: "a", WorkloadID: "b/c"}, "a/b%2Fc"},
		{"at in workload", identity.Name{Tenant: "a", WorkloadID: "job@tok_1"}, "a/job%40tok_1"},
		{"at in tenant and lease", identity.Name{Tenant: "a@b", WorkloadID: "c", LeaseID: "d@/e"}, "a%40b/c@d%40%2Fe"},
		{"percent", identity.Name{Tenant: "%", WorkloadID: "%2F", LeaseID: "%40"}, "%25/%252F@%2540"},
		{"kept as is", identity.Name{Tenant: "Ämter", WorkloadID: "my job:1?+#"}, "Ämter/my job:1?+#"},
		{"empty", identity.Name{}, ""},
		{"no workload", identity.Name{Tenant: "a", LeaseID: "l"}, ""},
		{"control in tenant", identity.Name{Tenant: "a\n", WorkloadID: "b"}, ""},
		{"control in lease", identity.Name{WorkloadID: "b", LeaseID: "\x00"}, ""},
		{"not UTF-8", identity.Name{WorkloadID: "\xff"}, ""},
		{"long tenant", identity.Name{Tenant: strings.Repeat("a", identity.MaxIDLen+1), WorkloadID: "b"}, ""},
		{"long workload", identity.Name{WorkloadID: strings.Repeat("a", identity.MaxIDLen+1)}, ""},
		{"long lease", identity.Name{WorkloadID: "a", LeaseID: strings.Repeat("a", identity.MaxIDLen+1)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.in.String()
			if got != tc.want {
				t.Fatalf("String() = %q, want %q", got, tc.want)
			}
			if got == "" {
				return
			}
			back, err := identity.ParseName(got)
			if err != nil || back != tc.in {
				t.Fatalf("ParseName(%q) = %+v, %v", got, back, err)
			}
		})
	}
}

// Every triple built from parts that look like the syntax has its own string.
func TestNameInjective(t *testing.T) {
	t.Parallel()
	parts := []string{"", "a", "/", "@", "%", "a/", "/a", "a@", "@a", "%2F", "%40", "%25", "2F", "a/a", "a@a"}
	seen := map[string]identity.Name{}
	for _, tenant := range parts {
		for _, workload := range parts[1:] {
			for _, lease := range parts {
				n := identity.Name{Tenant: tenant, WorkloadID: workload, LeaseID: lease}
				s := n.String()
				if other, ok := seen[s]; ok {
					t.Fatalf("%#v and %#v are both %q", other, n, s)
				}
				seen[s] = n
				if back, err := identity.ParseName(s); err != nil || back != n {
					t.Fatalf("ParseName(%q) = %+v, %v, want %+v", s, back, err, n)
				}
			}
		}
	}
}

func TestParseNameRefuses(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", identity.MaxIDLen+1)
	for name, s := range map[string]string{
		"empty":               "",
		"no slash":            "job",
		"no workload":         "acme/",
		"only a lease":        "acme/@tok_1",
		"empty lease":         "acme/job@",
		"two slashes":         "a/b/c",
		"two ats":             "a/b@c@d",
		"at in tenant":        "a@b/c",
		"slash in lease":      "a/b@c/d",
		"lower-case escape":   "a%2fb/c",
		"needless escape":     "a/%41",
		"bare percent":        "a/100%",
		"short escape":        "a/%2",
		"control":             "a/b\n",
		"not UTF-8":           "a/\xff",
		"long tenant":         long + "/b",
		"long workload":       "a/" + long,
		"long lease":          "a/b@" + long,
		"longer than any one": strings.Repeat("a", identity.MaxNameLen+1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n, err := identity.ParseName(s)
			if !errors.Is(err, identity.ErrInvalidName) || n != (identity.Name{}) {
				t.Fatalf("ParseName(%q) = %+v, %v", s, n, err)
			}
			if len(s) > 4 && strings.Contains(err.Error(), s) {
				t.Errorf("error repeats the input: %v", err)
			}
		})
	}
}

func TestNameLength(t *testing.T) {
	t.Parallel()
	all := strings.Repeat("/", identity.MaxIDLen)
	longest := identity.Name{Tenant: all, WorkloadID: all, LeaseID: all}
	if got := len(longest.String()); got != identity.MaxNameLen {
		t.Fatalf("longest is %d bytes, MaxNameLen is %d", got, identity.MaxNameLen)
	}
	if back, err := identity.ParseName(longest.String()); err != nil || back != longest {
		t.Fatalf("longest does not round-trip: %v", err)
	}

	// The bound the guide gives for fields of 1 KiB: the longest tenant and
	// workload ID with a lease ID of the manager, 240 characters of them
	// escaped.
	e := newEnv(t)
	_, lease := e.lease(t, claims("", "job"))
	part := func(escaped int) string {
		return strings.Repeat("%", escaped) + strings.Repeat("a", identity.MaxIDLen-escaped)
	}
	n := identity.Name{Tenant: part(120), WorkloadID: part(120), LeaseID: lease.ID}
	if got := len(n.String()); got > audit.DefaultMaxFieldBytes {
		t.Errorf("240 escaped characters give %d bytes", got)
	}
	n.WorkloadID = part(121)
	if got := len(n.String()); got <= audit.DefaultMaxFieldBytes {
		t.Errorf("241 escaped characters give %d bytes: the guide's bound is not tight", got)
	}
}

// What a manager accepts and issues has a name that reads back.
func TestNameOfLease(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := claims("a/b@%", "c@d/%2F é")
	raw, lease := e.lease(t, c)
	n := lease.Name()
	if want := (identity.Name{Tenant: c.Tenant, WorkloadID: c.WorkloadID, LeaseID: lease.ID}); n != want {
		t.Fatalf("Name() = %+v, want %+v", n, want)
	}
	if want := "a%2Fb%40%25/c%40d%2F%252F é@" + lease.ID; n.String() != want {
		t.Fatalf("String() = %q, want %q", n.String(), want)
	}
	if back, err := identity.ParseName(n.String()); err != nil || back != n {
		t.Fatalf("ParseName = %+v, %v", back, err)
	}
	again, err := e.m.Authenticate(t.Context(), raw, netip.Addr{})
	if err != nil || again.Name() != n {
		t.Fatalf("Authenticate names %+v, %v", again.Name(), err)
	}
}
