package auditchain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// errNoSealer says why sealed details were not compared.
var errNoSealer = errors.New("auditchain: stored details are sealed and the Store has no sealer")

// insertError wraps the error of a refused insert of r, whose details are doc
// before sealing. SQLite names the violated constraint only in the message, so
// a constraint error is explained by reading the event stored under r's ID.
func (s *Store) insertError(ctx context.Context, q audit.Querier, r *row, doc []byte, err error) error {
	if !sqlitedb.IsConstraint(err) {
		return fmt.Errorf("auditchain: insert event: %w", err)
	}
	var stored row
	switch lookup := q.QueryRowContext(ctx, "SELECT "+columns+" FROM "+s.tables.Events+" WHERE id = ?", r.id).Scan(stored.dest()...); {
	case errors.Is(lookup, sql.ErrNoRows):
		return fmt.Errorf("auditchain: insert event: %w", err)
	case lookup != nil:
		return fmt.Errorf("auditchain: insert event: %w (look up its id: %w)", err, lookup)
	}
	same, cmpErr := s.sameEvent(&stored, r, doc)
	switch {
	case cmpErr != nil:
		return fmt.Errorf("auditchain: insert event: %w (compare with the stored event: %w)", err, cmpErr)
	case same:
		return fmt.Errorf("auditchain: insert event: %w: %w", ErrDuplicate, err)
	}
	return fmt.Errorf("auditchain: insert event: %w: %w", ErrIDReused, err)
}

// sameEvent reports whether the stored row holds the event of r, whose
// details are doc. It compares everything the chain hashes for an event and
// not for its place in the chain. An error means that it cannot tell.
func (s *Store) sameEvent(stored, r *row, doc []byte) (bool, error) {
	if stored.at != r.at || !slices.Equal(stored.text(), r.text()) {
		return false, nil
	}
	if doc == nil {
		// Details are sealed only when there are some.
		return len(stored.sealed) == 0 && stored.details == "{}", nil
	}
	had := []byte(stored.details)
	if len(stored.sealed) > 0 {
		if s.sealer == nil {
			return false, errNoSealer
		}
		var err error
		if had, err = s.sealer.Open(detailsAAD(stored.id, stored.seq), stored.sealed); err != nil {
			return false, fmt.Errorf("auditchain: open stored details: %w", err)
		}
	}
	return sameJSON(had, doc), nil
}

// sameJSON reports whether a and b are the same JSON document apart from the
// order of object keys, white space and string escapes. Numbers are compared
// by their text. A document with a repeated object key equals only itself,
// byte for byte.
func sameJSON(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	ca, okA := canonicalJSON(a)
	cb, okB := canonicalJSON(b)
	return okA && okB && bytes.Equal(ca, cb)
}

// canonicalJSON re-encodes doc with sorted object keys. ok is false when doc
// is not one JSON value or an object in it repeats a key.
func canonicalJSON(doc []byte) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	v, ok := decodeUnique(dec)
	if !ok {
		return nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	out, err := json.Marshal(v)
	return out, err == nil
}

// decodeUnique reads the next value of dec. ok is false on invalid JSON and
// on a repeated object key, which a plain decode would silently drop.
func decodeUnique(dec *json.Decoder) (any, bool) {
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	switch tok {
	case json.Delim('{'):
		m := map[string]any{}
		for dec.More() {
			key, err := dec.Token()
			name, isName := key.(string)
			if _, seen := m[name]; err != nil || !isName || seen {
				return nil, false
			}
			v, ok := decodeUnique(dec)
			if !ok {
				return nil, false
			}
			m[name] = v
		}
		_, err = dec.Token()
		return m, err == nil
	case json.Delim('['):
		a := []any{}
		for dec.More() {
			v, ok := decodeUnique(dec)
			if !ok {
				return nil, false
			}
			a = append(a, v)
		}
		_, err = dec.Token()
		return a, err == nil
	}
	return tok, true
}
