package sqlstore

import "fmt"

// StoreKind names one of the stores whose table is covered by [Schema], for
// [WithStores]. The OAuth store is not one of them: its tables have their own
// functions ([InstallOAuth], [VerifyOAuth], [OAuthSchemaFor]).
type StoreKind int

// The stores that [WithStores] can select.
const (
	// StoreSessions is the store of [Sessions].
	StoreSessions StoreKind = iota + 1
	// StoreAPITokens is the store of [Tokens].
	StoreAPITokens
	// StoreOIDCStates is the store of [OIDCStates].
	StoreOIDCStates
	// StoreLoginThrottle is the store of [Backoff].
	StoreLoginThrottle
)

// WithStores limits [Install], [Verify] and [SchemaFor] to the tables of the
// given stores, for an application that does not use them all. Without it
// they cover all four. Several WithStores options add up, and the order and
// repetition of the stores do not matter. Those three functions return an
// error wrapping [ErrInvalidOption] when a WithStores option names no store
// or an unknown one. The store constructors, the OAuth functions and [Purge]
// ignore it.
//
// [Purge] works on the sessions, sign-in flow and backoff tables (and the API
// token table with PurgeOptions.TokenGrace), so with some of them left out,
// call the purge methods of the stores in use instead.
func WithStores(stores ...StoreKind) Option {
	return func(c *config) {
		if len(stores) == 0 {
			c.storeErr = "WithStores names no store"
		}
		for _, k := range stores {
			if k < StoreSessions || k > StoreLoginThrottle {
				c.storeErr = fmt.Sprintf("unknown store %d", int(k))
				continue
			}
			c.stores |= 1 << k
		}
	}
}

// resolveSpecs applies opts and returns the table names and the tables of the
// selected stores, in the order of [Schema]. The error wraps
// [ErrInvalidOption].
func resolveSpecs(opts []Option) (Tables, []tableSpec, error) {
	t, err := resolveTables(opts)
	if err != nil {
		return t, nil, err
	}
	c := applyOptions(opts)
	if c.storeErr != "" {
		return t, nil, fmt.Errorf("sqlstore: %s: %w", c.storeErr, ErrInvalidOption)
	}
	all := specs(t)
	if c.stores == 0 {
		return t, all, nil
	}
	var out []tableSpec
	for i, s := range all { // specs is in the order of the StoreKind values
		if c.stores&(1<<(StoreSessions+StoreKind(i))) != 0 {
			out = append(out, s)
		}
	}
	return t, out, nil
}
