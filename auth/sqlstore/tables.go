package sqlstore

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/ulid"
)

// Default table names. They are the names of [Schema].
const (
	// DefaultSessionsTable is the default table of [Sessions].
	DefaultSessionsTable = "auth_sessions"
	// DefaultAPITokensTable is the default table of [Tokens].
	DefaultAPITokensTable = "auth_api_tokens" //nolint:gosec // a table name, not a credential
	// DefaultOIDCStatesTable is the default table of [OIDCStates].
	DefaultOIDCStatesTable = "auth_oidc_states"
	// DefaultLoginThrottleTable is the default table of [Backoff].
	DefaultLoginThrottleTable = "auth_login_throttle"
)

// Tables names the tables of the stores. An empty field means the default
// (see the Default...Table constants), so a Tables value only needs the names
// that differ. Names must be plain identifiers (letters, digits and
// underscores, not starting with a digit), at most 64 bytes, and must differ
// from each other.
type Tables struct {
	// Sessions is the table of [Sessions].
	Sessions string
	// APITokens is the table of [Tokens].
	APITokens string
	// OIDCStates is the table of [OIDCStates].
	OIDCStates string
	// LoginThrottle is the table of [Backoff].
	LoginThrottle string
}

// DefaultTables returns the names used when none are set.
func DefaultTables() Tables {
	return Tables{
		Sessions:      DefaultSessionsTable,
		APITokens:     DefaultAPITokensTable,
		OIDCStates:    DefaultOIDCStatesTable,
		LoginThrottle: DefaultLoginThrottleTable,
	}
}

// Option configures [Install], [Verify], [SchemaFor] and the store
// constructors.
type Option func(*config)

type config struct{ tables Tables }

// WithTables sets the table names; empty fields keep the defaults. Every
// call that touches the tables (the constructors, [Install], [Verify]) must
// be given the same names. Several WithTables options are merged, a later
// non-empty field winning.
func WithTables(t Tables) Option {
	return func(c *config) {
		c.tables.Sessions = firstNonEmpty(t.Sessions, c.tables.Sessions)
		c.tables.APITokens = firstNonEmpty(t.APITokens, c.tables.APITokens)
		c.tables.OIDCStates = firstNonEmpty(t.OIDCStates, c.tables.OIDCStates)
		c.tables.LoginThrottle = firstNonEmpty(t.LoginThrottle, c.tables.LoginThrottle)
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// resolveTables applies opts to the defaults and validates the result. The
// error wraps [ErrInvalidOption].
func resolveTables(opts []Option) (Tables, error) {
	c := config{tables: DefaultTables()}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	t := c.tables
	seen := map[string]string{}
	for _, f := range []struct{ field, name string }{
		{"Sessions", t.Sessions}, {"APITokens", t.APITokens}, {"OIDCStates", t.OIDCStates}, {"LoginThrottle", t.LoginThrottle},
	} {
		if !identRE.MatchString(f.name) {
			return t, fmt.Errorf("sqlstore: table name %s %q is not a plain identifier: %w", f.field, f.name, ErrInvalidOption)
		}
		key := strings.ToLower(f.name)
		if other, dup := seen[key]; dup {
			return t, fmt.Errorf("sqlstore: tables %s and %s are both named %q: %w", other, f.field, f.name, ErrInvalidOption)
		}
		seen[key] = f.field
	}
	return t, nil
}

// mustTables is resolveTables for the constructors, which panic.
func mustTables(fn string, opts []Option) Tables {
	t, err := resolveTables(opts)
	if err != nil {
		panic(fmt.Sprintf("%s: %v", fn, err))
	}
	return t
}

// ids is the one monotonic generator behind [NewSessionID] and
// [NewTokenID].
//
//nolint:gochecknoglobals // one shared monotonic generator is the point
var ids = ulid.NewGenerator()

// ID prefixes of the generated IDs.
const (
	sessionIDPrefix = "ses_"
	tokenIDPrefix   = "tok_"
)

// NewSessionID returns a new session ID: "ses_" followed by a lowercase
// ULID, from a generator shared with [NewTokenID] so that IDs made in one
// process sort by creation time. Pass it to the session manager with
// session.WithIDFunc(sqlstore.NewSessionID). It is safe for concurrent use.
func NewSessionID() string { return sessionIDPrefix + strings.ToLower(ids.New().String()) }

// NewTokenID returns a new API token record ID: "tok_" followed by a
// lowercase ULID. Pass it to the token manager with
// token.WithIDFunc(sqlstore.NewTokenID). It is safe for concurrent use.
func NewTokenID() string { return tokenIDPrefix + strings.ToLower(ids.New().String()) }
