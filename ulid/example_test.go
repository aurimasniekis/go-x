package ulid_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/aurimasniekis/go-x/ulid"
)

// Kinds are declared once per entity: an empty struct whose Prefix method
// returns a constant.
type (
	User  struct{}
	Order struct{}
	Event struct{} // typed, but without a prefix
)

func (User) Prefix() ulid.Prefix  { return "usr" }
func (Order) Prefix() ulid.Prefix { return "ord" }
func (Event) Prefix() ulid.Prefix { return "" }

type (
	UserID  = ulid.ID[User]
	OrderID = ulid.ID[Order]
	EventID = ulid.ID[Event]
)

// This example shows the typical use: typed IDs whose prefix is checked.
func Example() {
	id := ulid.NewID[User]() // e.g. usr_01hf7yat0004hmasw9nf6yy093

	parsed, err := ulid.ParseID[User](id.String())
	fmt.Println(err == nil, parsed == id)

	_, err = ulid.ParseID[Order](id.String())
	fmt.Println(errors.Is(err, ulid.ErrPrefixMismatch))
	// Output:
	// true true
	// true
}

// A kind without a prefix gives typed IDs that render as bare ULIDs.
func Example_withoutPrefix() {
	id := ulid.MustParseID[Event]("01HF7YAT0004HMASW9NF6YY093")
	fmt.Println(id)
	fmt.Println(id.ULID()) // the underlying ULID in canonical form
	// Output:
	// 01hf7yat0004hmasw9nf6yy093
	// 01HF7YAT0004HMASW9NF6YY093
}

func ExampleParse() {
	u, err := ulid.Parse("01ARZ3NDEKTSV4RRFFQ69G5FAV")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(u.Timestamp())
	fmt.Println(u.Time().UTC().Format(time.RFC3339Nano))

	_, err = ulid.Parse("01ARZ3NDEKTSV4RRFFQ69G5FAI")
	fmt.Println(errors.Is(err, ulid.ErrInvalidCharacters))
	// Output:
	// 1469922850259
	// 2016-07-30T23:54:10.259Z
	// true
}

// A Generator with an injected clock and entropy produces the same IDs on
// every run, which keeps tests deterministic. Production code uses the
// zero Generator or NewGenerator without options.
func ExampleGenerator() {
	clock := func() time.Time { return time.UnixMilli(1700000000000) }
	var n byte
	entropy := func(b []byte) {
		for i := range b {
			b[i] = n
			n++
		}
	}
	g := ulid.NewGenerator(ulid.WithClock(clock), ulid.WithEntropy(entropy))

	fmt.Println(g.New())
	fmt.Println(g.New()) // same millisecond: strictly greater
	fmt.Println(ulid.NewIDWith[User](g))
	// Output:
	// 01HF7YAT00000G40R40M30E209
	// 01HF7YAT00000G40R40M30E20M
	// usr_01hf7yat00000g40r40m30e210
}

func ExampleValidateKind() {
	fmt.Println(ulid.ValidateKind[User]() == nil)
	fmt.Println(ulid.ValidateKind[Event]() == nil)
	// Output:
	// true
	// true
}

// SplitID parses an ID of any kind, for example to route by prefix.
func ExampleSplitID() {
	for _, s := range []string{"ord_01HF7YAT0004HMASW9NF6YY093", "01hf7yat0004hmasw9nf6yy093"} {
		prefix, u, err := ulid.SplitID(s)
		if err != nil {
			fmt.Println(err)
			continue
		}
		fmt.Printf("%q %s\n", prefix, u)
	}
	// Output:
	// "ord" 01HF7YAT0004HMASW9NF6YY093
	// "" 01HF7YAT0004HMASW9NF6YY093
}

// IDs marshal to JSON strings; the zero ID works with omitzero.
func ExampleID_MarshalText() {
	type Account struct {
		ID        UserID  `json:"id"`
		LastOrder OrderID `json:"last_order,omitzero"`
	}
	acct := Account{ID: ulid.MustParseID[User]("usr_01hf7yat0004hmasw9nf6yy093")}
	if err := json.NewEncoder(os.Stdout).Encode(acct); err != nil {
		fmt.Println(err)
	}
	// Output:
	// {"id":"usr_01hf7yat0004hmasw9nf6yy093"}
}
