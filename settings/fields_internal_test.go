package settings

import (
	"testing"
)

// A member that typeFields does not know of would be stored and never read
// back, so encode fails on it. Define refuses every shape known to cause one;
// this covers the guard behind it.
func TestEncodeRefusesUnknownMember(t *testing.T) {
	t.Parallel()
	s := &Section[struct{ A, B string }]{fields: []field{{name: "A"}}}
	if _, err := s.encode(struct{ A, B string }{}); err == nil {
		t.Fatal("want an error")
	}
}
