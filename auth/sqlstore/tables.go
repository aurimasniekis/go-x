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
	// DefaultOAuthClientsTable is the default client table of [OAuth].
	DefaultOAuthClientsTable = "auth_oauth_clients"
	// DefaultOAuthRequestsTable is the default pending request table of
	// [OAuth].
	DefaultOAuthRequestsTable = "auth_oauth_requests"
	// DefaultOAuthCodesTable is the default authorization code table of
	// [OAuth].
	DefaultOAuthCodesTable = "auth_oauth_codes"
	// DefaultOAuthGrantsTable is the default grant table of [OAuth].
	DefaultOAuthGrantsTable = "auth_oauth_grants"
	// DefaultOAuthTokensTable is the default token table of [OAuth].
	DefaultOAuthTokensTable = "auth_oauth_tokens" //nolint:gosec // a table name, not a credential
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
	// OAuthClients is the client table of [OAuth].
	OAuthClients string
	// OAuthRequests is the pending request table of [OAuth].
	OAuthRequests string
	// OAuthCodes is the authorization code table of [OAuth].
	OAuthCodes string
	// OAuthGrants is the grant table of [OAuth].
	OAuthGrants string
	// OAuthTokens is the token table of [OAuth].
	OAuthTokens string
}

// DefaultTables returns the names used when none are set.
func DefaultTables() Tables {
	return Tables{
		Sessions:      DefaultSessionsTable,
		APITokens:     DefaultAPITokensTable,
		OIDCStates:    DefaultOIDCStatesTable,
		LoginThrottle: DefaultLoginThrottleTable,
		OAuthClients:  DefaultOAuthClientsTable,
		OAuthRequests: DefaultOAuthRequestsTable,
		OAuthCodes:    DefaultOAuthCodesTable,
		OAuthGrants:   DefaultOAuthGrantsTable,
		OAuthTokens:   DefaultOAuthTokensTable,
	}
}

// Option configures [Install], [Verify], [SchemaFor], their OAuth
// counterparts and the store constructors.
type Option func(*config)

type config struct {
	tables   Tables
	stores   uint   // bit k set: WithStores named StoreKind k; 0 means all
	storeErr string // what is wrong with a WithStores option, if anything
}

func applyOptions(opts []Option) config {
	c := config{tables: DefaultTables()}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	return c
}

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
		c.tables.OAuthClients = firstNonEmpty(t.OAuthClients, c.tables.OAuthClients)
		c.tables.OAuthRequests = firstNonEmpty(t.OAuthRequests, c.tables.OAuthRequests)
		c.tables.OAuthCodes = firstNonEmpty(t.OAuthCodes, c.tables.OAuthCodes)
		c.tables.OAuthGrants = firstNonEmpty(t.OAuthGrants, c.tables.OAuthGrants)
		c.tables.OAuthTokens = firstNonEmpty(t.OAuthTokens, c.tables.OAuthTokens)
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
	t := applyOptions(opts).tables
	seen := map[string]string{}
	for _, f := range []struct{ field, name string }{
		{"Sessions", t.Sessions},
		{"APITokens", t.APITokens},
		{"OIDCStates", t.OIDCStates},
		{"LoginThrottle", t.LoginThrottle},
		{"OAuthClients", t.OAuthClients},
		{"OAuthRequests", t.OAuthRequests},
		{"OAuthCodes", t.OAuthCodes},
		{"OAuthGrants", t.OAuthGrants},
		{"OAuthTokens", t.OAuthTokens},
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
