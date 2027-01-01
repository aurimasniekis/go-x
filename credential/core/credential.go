package credential

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/redact"
)

// Binding ties a symbolic reference to a provider and to the only hosts that may
// ever receive the secret. The broker enforces Hosts even if a policy would not.
type Binding struct {
	Tenant   string   // "" in single-tenant use; a lookup never crosses tenants
	Ref      string   // such as "github/readonly"; safe to log
	Hosts    []string // exact lowercase names, or "*.example.com" for one label; required
	Scheme   Scheme
	Provider Provider // exactly one of Provider and Pool is required
	Pool     *Pool    // several credentials with cooldown, see [Pool]
}

// Material is a secret and what is needed to use it. It formats as redacted:
// every fmt verb, slog and encoding/json write [redact.Redacted] for the whole
// value, Username included. In an unexported field of your own struct fmt
// cannot call these methods: %v, %+v and %#v then show the other fields but not
// the secret, and a verb that does not fit a field next to it, such as %s, %q
// or %t on a struct with numbers, prints the secret. Do not print such a struct
// with those verbs.
type Material struct {
	Secret    redact.Secret[string]
	Username  string    // for Basic
	ExpiresAt time.Time // zero: unknown
	Version   string    // not secret; changes when the secret changes
}

// Format implements [fmt.Formatter] and writes [redact.Redacted].
func (Material) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redact.Redacted) }

// MarshalJSON implements json.Marshaler and encodes the JSON string
// "[REDACTED]".
func (Material) MarshalJSON() ([]byte, error) { return []byte(`"` + redact.Redacted + `"`), nil }

// LogValue implements [slog.LogValuer] and logs [redact.Redacted].
func (Material) LogValue() slog.Value { return slog.StringValue(redact.Redacted) }

// Provider returns current material. stale is the Version an upstream has just
// refused, or "": a refreshable provider must then return a newer one or an error
// wrapping ErrUnavailable. Implementations must be safe for concurrent use.
//
// The broker calls Material with a context of its own, which ends after
// [WithTimeout]. It carries no value of any request and is not canceled with
// one: material depends only on the binding, never on who asked, because
// callers share one call. Use one binding for each account. Material must
// return when that context ends: until it does, its binding stays busy. The
// broker calls it again for every request that is not already waiting for a
// call, so a provider that fetches from a server must keep what it fetched.
//
// Keep Version the same until the secret is replaced. A 401 for a Version that
// a later call has already replaced does not mark it refused, and in a [Pool]
// one such 401 does not cool the member: it takes two with no success (a status
// below 400) between them. So a provider that returns a new Version on every
// call, such as a signer, cools more slowly when requests overlap, and is never
// passed a refused Version then. The same rule means that two or more late
// answers for a secret that really was replaced, with no success between, cool
// its member too.
type Provider interface {
	Material(ctx context.Context, stale string) (Material, error)
}

// Scheme puts material on a request. [Bearer], [Basic] and [Header] are
// provided; a request-signing scheme implements the same function. A Scheme
// may change headers, the query and the body, but not the scheme or host of
// the request. It is called with the request of the caller of
// [Broker.Attach]; if it fails, the broker restores the headers and the URL,
// but not a body the Scheme has read.
type Scheme func(out *http.Request, m Material) error
