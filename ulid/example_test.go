package ulid_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/ulid"
)

// Kinds are declared once per entity: an empty struct whose Prefix method
// returns a constant.
type (
	User  struct{}
	Order struct{}
	Event struct{} // typed, but without a prefix

	// Invoice is a mistake on purpose: "_" is the separator, so it cannot
	// appear in a prefix. ExampleValidateKind catches it.
	Invoice struct{}
)

func (User) Prefix() ulid.Prefix    { return "usr" }
func (Order) Prefix() ulid.Prefix   { return "ord" }
func (Event) Prefix() ulid.Prefix   { return "" }
func (Invoice) Prefix() ulid.Prefix { return "inv_" }

type (
	UserID  = ulid.ID[User]
	OrderID = ulid.ID[Order]
	EventID = ulid.ID[Event]
)

// This example shows the typical use: typed IDs whose prefix is checked
// when they are parsed.
//
// The examples in this package share three kinds, declared at the top of
// the example file as empty structs: User with the prefix "usr", Order
// with "ord" and Event with none, plus the aliases UserID, OrderID and
// EventID (for example type UserID = ulid.ID[User]). Aliases keep the
// methods of [ID]; a defined type would lose them. See
// https://github.com/aurimasniekis/go-x/blob/main/ulid/example_test.go.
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

// A kind whose Prefix returns "" gives typed IDs that render as bare,
// lowercase ULIDs. The compiler still keeps them apart from other kinds,
// and [ParseID] accepts only a bare ULID for them.
func Example_withoutPrefix() {
	id := ulid.MustParseID[Event]("01HF7YAT0004HMASW9NF6YY093")
	fmt.Println(id)
	fmt.Println(id.ULID()) // the underlying ULID in canonical form

	_, err := ulid.ParseID[Event]("usr_01hf7yat0004hmasw9nf6yy093")
	fmt.Println(err)
	// Output:
	// 01hf7yat0004hmasw9nf6yy093
	// 01HF7YAT0004HMASW9NF6YY093
	// ulid: prefix mismatch: got "usr", want ""
}

// New returns a ULID for the current time with fresh randomness. Its value
// differs on every run, so this example prints only properties that do
// not change.
func ExampleNew() {
	u := ulid.New()
	fmt.Println(len(u.String()), u.IsZero())
	fmt.Println(u == ulid.New()) // 80 random bits: never equal in practice
	// Output:
	// 26 false
	// false
}

// Parse reads the canonical 26-character form in either case. Its errors
// wrap sentinels such as [ErrInvalidCharacters], so compare them with
// [errors.Is].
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

// ParseID checks the whole text form: the prefix syntax, the ULID and
// finally that the prefix is the one the kind requires. Each failure
// wraps a different sentinel error.
func ExampleParseID() {
	for _, s := range []string{
		"usr_01HF7YAT0004HMASW9NF6YY093", // the ULID part may be upper case
		"ord_01hf7yat0004hmasw9nf6yy093", // another kind
		"01hf7yat0004hmasw9nf6yy093",     // no prefix
		"USR_01hf7yat0004hmasw9nf6yy093", // the prefix must be lower case
		"usr_01hf7yat0004hmasw9nf6yy09",  // one character short
		"usr-01hf7yat0004hmasw9nf6yy093", // the separator must be "_"
	} {
		id, err := ulid.ParseID[User](s)
		switch {
		case err == nil:
			fmt.Println("ok:", id)
		case errors.Is(err, ulid.ErrPrefixMismatch):
			fmt.Println("mismatch:", err)
		case errors.Is(err, ulid.ErrInvalidPrefix):
			fmt.Println("bad prefix:", err)
		default:
			fmt.Println("bad ULID:", err)
		}
	}
	// Output:
	// ok: usr_01hf7yat0004hmasw9nf6yy093
	// mismatch: ulid: prefix mismatch: got "ord", want "usr"
	// mismatch: ulid: prefix mismatch: got "", want "usr"
	// bad prefix: ulid: invalid prefix: "USR" must start with a lowercase letter
	// bad ULID: ulid: invalid length: got 25 characters, want 26
	// bad ULID: ulid: invalid length: got 30 characters with no '_' separator, want a 26-character ULID or prefix_ULID
}

// IDFrom gives a ULID a kind, for example one read from a binary column
// or from an untyped API. [ID.ULID] goes the other way. The zero ULID
// becomes the zero ID, the "no ID" value.
func ExampleIDFrom() {
	u := ulid.MustParse("01HF7YAT0004HMASW9NF6YY093")

	id := ulid.IDFrom[Order](u)
	fmt.Println(id)
	fmt.Println(id.ULID() == u)

	fmt.Println(ulid.IDFrom[Order](ulid.ULID{}).IsZero())
	// Output:
	// ord_01hf7yat0004hmasw9nf6yy093
	// true
	// true
}

// NewIDAt creates IDs whose time component comes from the data, for
// example when importing records with their original creation times. The
// generator keeps IDs of the same millisecond in creation order. The
// injected entropy only makes the output repeatable.
func ExampleNewIDAt() {
	g := ulid.NewGenerator(ulid.WithEntropy(func(b []byte) { clear(b) }))

	created := time.Date(2024, 3, 1, 12, 0, 0, 0, time.UTC)
	first := ulid.NewIDAt[Order](g, created)
	second := ulid.NewIDAt[Order](g, created)

	fmt.Println(first)
	fmt.Println(second)
	fmt.Println(second.Time().UTC())
	// Output:
	// ord_01hqwy5cg00000000000000000
	// ord_01hqwy5cg00000000000000001
	// 2024-03-01 12:00:00 +0000 UTC
}

// A Generator with an injected clock and entropy produces the same IDs on
// every run, which keeps tests deterministic. Production code uses the
// zero Generator or [NewGenerator] without options.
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

// NewAt tracks each millisecond separately, so ULIDs stay in creation
// order within a millisecond even when callers interleave times. Here the
// entropy is all zeros: each millisecond starts at zero randomness and
// every later ULID in it steps by one.
func ExampleGenerator_NewAt() {
	g := ulid.NewGenerator(ulid.WithEntropy(func(b []byte) { clear(b) }))
	a := time.UnixMilli(1700000000000)
	b := a.Add(time.Millisecond)

	fmt.Println(g.NewAt(a))
	fmt.Println(g.NewAt(b))
	fmt.Println(g.NewAt(a)) // back to a: still after the first ULID of a
	fmt.Println(g.NewAt(b))
	// Output:
	// 01HF7YAT000000000000000000
	// 01HF7YAT010000000000000000
	// 01HF7YAT000000000000000001
	// 01HF7YAT010000000000000001
}

// WithClock replaces the generator's time source. A clock that advances
// by a fixed step makes the time component of every ULID predictable.
// The generator calls the clock without holding its lock, so a clock
// shared between goroutines must be safe for concurrent use.
func ExampleWithClock() {
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		t := now
		now = now.Add(time.Second)
		return t
	}
	g := ulid.NewGenerator(ulid.WithClock(clock))

	for range 3 {
		fmt.Println(g.New().Time().UTC().Format(time.TimeOnly))
	}
	// Output:
	// 00:00:00
	// 00:00:01
	// 00:00:02
}

// WithEntropy replaces crypto/rand. Filling with zeros gives readable
// values: the first ULID of a millisecond has an all-zero random part and
// each later one in that millisecond adds the step, here 1. Use this only
// in tests: predictable ULIDs are guessable.
func ExampleWithEntropy() {
	g := ulid.NewGenerator(
		ulid.WithClock(func() time.Time { return time.UnixMilli(1700000000000) }),
		ulid.WithEntropy(func(b []byte) { clear(b) }),
	)
	fmt.Println(g.New())
	fmt.Println(g.New())
	fmt.Println(ulid.NewIDWith[User](g))
	// Output:
	// 01HF7YAT000000000000000000
	// 01HF7YAT000000000000000001
	// usr_01hf7yat000000000000000002
}

// ValidateKind checks a kind's prefix without creating an ID. Call it in
// a test for every kind: [NewID] panics on an invalid prefix, and
// [ParseID] can never succeed for one.
func ExampleValidateKind() {
	fmt.Println(ulid.ValidateKind[User]())
	fmt.Println(ulid.ValidateKind[Event]()) // no prefix is valid too
	fmt.Println(ulid.ValidateKind[Invoice]())
	// Output:
	// <nil>
	// <nil>
	// ulid: invalid prefix: "inv_" may contain only lowercase letters and digits
}

// Prefix.Validate checks a prefix that is only known at run time, such
// as one read from configuration.
func ExamplePrefix_Validate() {
	for _, p := range []ulid.Prefix{"usr", "v2key", "Usr", "2fa", "user_account", ""} {
		fmt.Printf("%q: %v\n", p, p.Validate())
	}
	// Output:
	// "usr": <nil>
	// "v2key": <nil>
	// "Usr": ulid: invalid prefix: "Usr" must start with a lowercase letter
	// "2fa": ulid: invalid prefix: "2fa" must start with a lowercase letter
	// "user_account": ulid: invalid prefix: "user_account" may contain only lowercase letters and digits
	// "": ulid: invalid prefix: "" must be 1 to 63 characters
}

// SplitID parses an ID of any kind, for example to route by prefix. Text
// without a separator is a bare ULID with an empty prefix.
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

// ULIDs sort by time first, so sorting with [ULID.Compare] orders them by
// creation time. The order matches the order of their text forms.
func ExampleULID_Compare() {
	us := []ulid.ULID{
		ulid.MustParse("01HF7YAT0104HMASW9NF6YY093"),
		ulid.MustParse("01ARZ3NDEKTSV4RRFFQ69G5FAV"),
		ulid.MustParse("01HF7YAT0004HMASW9NF6YY093"),
	}
	slices.SortFunc(us, ulid.ULID.Compare)
	for _, u := range us {
		fmt.Println(u)
	}
	// Output:
	// 01ARZ3NDEKTSV4RRFFQ69G5FAV
	// 01HF7YAT0004HMASW9NF6YY093
	// 01HF7YAT0104HMASW9NF6YY093
}

// A ULID can be stored as 16 raw bytes, for example in a BINARY(16) or
// bytea column. Scan accepts both the raw bytes and the text form.
func ExampleULID_Scan() {
	u := ulid.MustParse("01HF7YAT0004HMASW9NF6YY093")
	raw, _ := u.MarshalBinary() // what to write to a binary column

	var fromBinary, fromText ulid.ULID
	if err := fromBinary.Scan(raw); err != nil {
		fmt.Println(err)
	}
	if err := fromText.Scan("01hf7yat0004hmasw9nf6yy093"); err != nil {
		fmt.Println(err)
	}
	fmt.Println(len(raw), fromBinary == u, fromText == u)

	err := fromText.Scan(int64(42))
	fmt.Println(errors.Is(err, ulid.ErrScanType))
	// Output:
	// 16 true true
	// true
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

// Decoding JSON checks the prefix like [ParseID], and the error wraps the
// same sentinels. An empty string decodes to the zero ID.
func ExampleID_UnmarshalText() {
	var acct struct {
		ID        UserID  `json:"id"`
		LastOrder OrderID `json:"last_order"`
	}
	err := json.Unmarshal([]byte(`{"id":"usr_01hf7yat0004hmasw9nf6yy093","last_order":""}`), &acct)
	fmt.Println(acct.ID, acct.LastOrder.IsZero(), err)

	err = json.Unmarshal([]byte(`{"id":"ord_01hf7yat0004hmasw9nf6yy093"}`), &acct)
	fmt.Println(errors.Is(err, ulid.ErrPrefixMismatch))
	// Output:
	// usr_01hf7yat0004hmasw9nf6yy093 true <nil>
	// true
}

// In a database, an ID is stored as its text form and the zero ID as
// NULL, so a nullable column needs no [database/sql.Null] wrapper. This
// example calls Value and Scan directly, as database/sql does.
func ExampleID_Value() {
	ids := []OrderID{ulid.MustParseID[Order]("ord_01hf7yat0004hmasw9nf6yy093"), {}}
	for _, id := range ids {
		v, err := id.Value()
		if err != nil {
			fmt.Println(err)
			continue
		}
		fmt.Printf("%#v\n", v)

		var back OrderID
		if err := back.Scan(v); err != nil {
			fmt.Println(err)
		}
		fmt.Println(back == id)
	}
	// Output:
	// "ord_01hf7yat0004hmasw9nf6yy093"
	// true
	// <nil>
	// true
}

// IDs of one kind sort by creation time, both with [ID.Compare] and as
// strings.
func ExampleID_Compare() {
	ids := []UserID{
		ulid.MustParseID[User]("usr_01hf7yat0104hmasw9nf6yy093"),
		ulid.MustParseID[User]("usr_01hf7yat0004hmasw9nf6yy093"),
	}
	slices.SortFunc(ids, UserID.Compare)
	fmt.Println(ids[0])
	fmt.Println(ids[0].String() < ids[1].String())
	// Output:
	// usr_01hf7yat0004hmasw9nf6yy093
	// true
}

// NewPrefixed creates an ID whose prefix is known only at run time, such
// as a name read from configuration. ValidPrefixed checks text against the
// same prefix. Use a generator with a fixed clock and entropy for
// deterministic output.
func ExampleNewPrefixed() {
	g := ulid.NewGenerator(
		ulid.WithClock(func() time.Time { return time.UnixMilli(1_700_000_000_000) }),
		ulid.WithEntropy(func(b []byte) { clear(b) }),
	)
	id, err := g.NewPrefixed("job")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(id, ulid.ValidPrefixed("job", id), ulid.ValidPrefixed("usr", id))

	_, err = ulid.NewPrefixed("Job")
	fmt.Println(errors.Is(err, ulid.ErrInvalidPrefix))
	// Output:
	// job_01hf7yat000000000000000000 true false
	// true
}

// ValidPrefixed reports whether text is an ID with exactly the given
// prefix, the check [ParseID] makes for a typed kind.
func ExampleValidPrefixed() {
	fmt.Println(ulid.ValidPrefixed("usr", "usr_01hf7yat0004hmasw9nf6yy093"))
	fmt.Println(ulid.ValidPrefixed("ord", "usr_01hf7yat0004hmasw9nf6yy093"))
	fmt.Println(ulid.ValidPrefixed("usr", "01hf7yat0004hmasw9nf6yy093"))
	// Output:
	// true
	// false
	// false
}
