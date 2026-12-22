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

// StoreSet is a selection of stores, for PurgeOptions.Stores. The zero value
// selects them all. Make other values with [NewStoreSet]. It is a plain
// value, safe to copy and compare.
type StoreSet uint

// invalidStoreSet marks a set that was made from no store or an unknown one.
// It is bit 0, which no StoreKind uses.
const invalidStoreSet StoreSet = 1

// NewStoreSet returns the set of the given stores; order and repetition do
// not matter. A set made from no store or from an unknown one is invalid:
// [Purge] returns an error wrapping [ErrInvalidOption] for it.
func NewStoreSet(stores ...StoreKind) StoreSet {
	var set StoreSet
	if len(stores) == 0 {
		set = invalidStoreSet
	}
	for _, k := range stores {
		if k < StoreSessions || k > StoreLoginThrottle {
			set |= invalidStoreSet
			continue
		}
		set |= 1 << k
	}
	return set
}

// has reports whether k is selected.
func (s StoreSet) has(k StoreKind) bool { return s == 0 || s&(1<<k) != 0 }

func (s StoreSet) check() error {
	if s&invalidStoreSet != 0 {
		return fmt.Errorf("sqlstore: no store or an unknown one selected: %w", ErrInvalidOption)
	}
	return nil
}

// WithStores limits [Install], [Verify] and [SchemaFor] to the tables of the
// given stores, for an application that does not use them all. Without it
// they cover all four. Several WithStores options add up, and the order and
// repetition of the stores do not matter. Those three functions return an
// error wrapping [ErrInvalidOption] when a WithStores option names no store
// or an unknown one. The store constructors and the OAuth functions ignore it.
// For [Purge], set PurgeOptions.Stores to the same stores with [NewStoreSet].
func WithStores(stores ...StoreKind) Option {
	set := NewStoreSet(stores...)
	return func(c *config) { c.stores |= set }
}

// resolveSpecs applies opts and returns the table names and the tables of the
// selected stores, in the order of [Schema]. The error wraps
// [ErrInvalidOption].
func resolveSpecs(opts []Option) (Tables, []tableSpec, error) {
	t, err := resolveTables(opts)
	if err != nil {
		return t, nil, err
	}
	set := applyOptions(opts).stores
	if err := set.check(); err != nil {
		return t, nil, err
	}
	var out []tableSpec
	for i, s := range specs(t) { // specs is in the order of the StoreKind values
		if set.has(StoreSessions + StoreKind(i)) {
			out = append(out, s)
		}
	}
	return t, out, nil
}
