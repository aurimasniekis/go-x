package dns

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
)

// Arrival answers every name that allow accepts with the address the query
// arrived at, so that the client connects back to the same gateway listener. It
// never looks anything up. A nil allow accepts every valid name. A name allow
// does not accept does not exist; an error from allow becomes SERVFAIL.
//
// The arrival address has one family: a query that arrived over IPv4 gets an A
// record and no AAAA data, and the other way round.
//
// A socket bound to an unspecified address (such as ":53") does not tell which
// address a UDP query was sent to. The handler then fails with
// [ErrNoArrivalAddress]: give every address its own socket.
func Arrival(allow func(ctx context.Context, q Query) (bool, error)) Handler {
	return HandlerFunc(func(ctx context.Context, q Query) (Answer, error) {
		if allow != nil {
			ok, err := allow(ctx, q)
			if err != nil {
				return Answer{}, fmt.Errorf("dns: allow: %w", err)
			}

			if !ok {
				return Answer{Kind: NameError}, nil
			}
		}

		addr := q.Local.Addr()
		if !addr.IsValid() || addr.Unmap().IsUnspecified() {
			return Answer{}, ErrNoArrivalAddress
		}

		return Answer{Kind: Addresses, Addrs: []netip.Addr{addr}}, nil
	})
}

// Zone answers names from a fixed table ("db.internal", "*.svc.internal") and
// passes the rest on to next. A nil next refuses them: they do not exist.
//
// Keys are compared without case and without a trailing dot. "*." stands for
// exactly one label: "*.svc.internal" matches "a.svc.internal", but neither
// "svc.internal" nor "a.b.svc.internal". An exact key wins over a wildcard. A
// listed name with no address of the asked family has no data and is not passed
// on. The table is copied.
//
// Zone panics if [CheckZone] rejects records, which is meant for tables written
// into the program; call CheckZone first for a table read from elsewhere.
func Zone(records map[string][]netip.Addr, next Handler) Handler {
	table, err := normalizeZone(records)
	if err != nil {
		panic(err)
	}

	return HandlerFunc(func(ctx context.Context, q Query) (Answer, error) {
		addrs, ok := table[q.Name]
		if !ok {
			if _, parent, cut := strings.Cut(q.Name, "."); cut {
				addrs, ok = table["*."+parent]
			}
		}

		switch {
		case ok:
			return Answer{Kind: Addresses, Addrs: slices.Clone(addrs)}, nil
		case next != nil:
			return next.Resolve(ctx, q)
		default:
			return Answer{Kind: NameError}, nil
		}
	})
}

// CheckZone reports whether records can be given to [Zone]. Every key must be a
// name the server passes to a handler (two or more labels of ASCII letters,
// digits, hyphens and underscores, not a reverse lookup), optionally with "*."
// as its first label, and no two keys may name the same thing. Errors wrap
// [ErrInvalidName].
func CheckZone(records map[string][]netip.Addr) error {
	_, err := normalizeZone(records)

	return err
}

func normalizeZone(records map[string][]netip.Addr) (map[string][]netip.Addr, error) {
	table := make(map[string][]netip.Addr, len(records))

	for _, key := range slices.Sorted(maps.Keys(records)) {
		rest, wildcard := strings.CutPrefix(strings.TrimSuffix(key, "."), "*.")

		name, ok := normalizeName(rest)
		if !ok || len(name) > maxNameLen || (!wildcard && !servedName(name)) || isReverse(name) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidName, key)
		}

		if wildcard {
			name = "*." + name
		}

		if _, dup := table[name]; dup {
			return nil, fmt.Errorf("%w: %q is listed twice", ErrInvalidName, name)
		}

		table[name] = slices.Clone(records[key])
	}

	return table, nil
}
