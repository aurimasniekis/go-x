package revisions_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// rules is the document of the examples.
type rules struct {
	Allow []string `json:"allow"`
}

// validateRules accepts a JSON document that allows something.
func validateRules(_ context.Context, _ string, content []byte) error {
	var r rules
	if err := json.Unmarshal(content, &r); err != nil {
		return err
	}
	if len(r.Allow) == 0 {
		return errors.New("rules allow nothing")
	}
	return nil
}

// openStore returns a store in a new temporary database; the operating system
// cleans it up.
func openStore(ctx context.Context) (*revisions.Store, *sqlitedb.DB) {
	dir, err := os.MkdirTemp("", "revisions-example-")
	if err != nil {
		panic(err)
	}
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		panic(err)
	}
	if err := revisions.Install(ctx, db); err != nil {
		panic(err)
	}
	s, err := revisions.New(db)
	if err != nil {
		panic(err)
	}
	return s, db
}

// Append two versions, activate each and roll back.
func Example() {
	ctx := context.Background()
	s, db := openStore(ctx)
	defer func() { _ = db.Close() }()

	var latest int64
	for _, content := range []string{`{"allow":["read"]}`, `{"allow":["read","write"]}`} {
		r, err := s.Append(ctx, revisions.Draft{Name: "rules", Content: []byte(content), Author: "alice"}, latest)
		if err != nil {
			fmt.Println(err)
			return
		}
		latest = r.Number
	}

	var active int64
	for _, number := range []int64{1, 2, 1} { // the last one is a rollback
		h, err := s.Activate(ctx, revisions.Activation{Name: "rules", Number: number, ExpectActive: active}, validateRules)
		if err != nil {
			fmt.Println(err)
			return
		}
		active = h.Number
		fmt.Println("active:", h.Number, "sequence:", h.Sequence)
	}
	// Output:
	// active: 1 sequence: 1
	// active: 2 sequence: 2
	// active: 1 sequence: 3
}

// A document the validator refuses does not become active.
func ExampleStore_Activate() {
	ctx := context.Background()
	s, db := openStore(ctx)
	defer func() { _ = db.Close() }()

	_, err := s.Append(ctx, revisions.Draft{Name: "rules", Content: []byte(`{"allow":[]}`)}, 0)
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = s.Activate(ctx, revisions.Activation{Name: "rules", Number: 1}, validateRules)
	fmt.Println(errors.Is(err, revisions.ErrInvalidDocument))
	_, _, err = s.Active(ctx, "rules")
	fmt.Println(errors.Is(err, revisions.ErrNotActive))
	// Output:
	// true
	// true
}

// A writer that has not seen the latest number does not overwrite it.
func ExampleStore_Append() {
	ctx := context.Background()
	s, db := openStore(ctx)
	defer func() { _ = db.Close() }()

	for _, content := range []string{"first", "second"} {
		// Both writers believe that the name has no revision yet.
		r, err := s.Append(ctx, revisions.Draft{Name: "greeting", Content: []byte(content)}, 0)
		fmt.Println(r.Number, errors.Is(err, revisions.ErrConflict))
	}
	// Output:
	// 1 false
	// 0 true
}

// Several names are activated together, or none of them.
func ExampleStore_ActivateTx() {
	ctx := context.Background()
	s, db := openStore(ctx)
	defer func() { _ = db.Close() }()

	docs := map[string]string{"rules": `{"allow":["read"]}`, "limits": `{"allow":[]}`}
	for name, content := range docs {
		if _, err := s.Append(ctx, revisions.Draft{Name: name, Content: []byte(content)}, 0); err != nil {
			fmt.Println(err)
			return
		}
	}
	err := db.Tx(ctx, "rules.activate", func(tx *sqlitedb.Tx) error {
		for _, name := range []string{"rules", "limits"} {
			a := revisions.Activation{Name: name, Number: 1}
			if _, err := s.ActivateTx(ctx, tx, a, validateRules); err != nil {
				return err // rolls back both
			}
		}
		return nil
	})
	fmt.Println(errors.Is(err, revisions.ErrInvalidDocument))
	_, _, err = s.Active(ctx, "rules")
	fmt.Println(errors.Is(err, revisions.ErrNotActive))
	// Output:
	// true
	// true
}

// A follower reads the active revision only when it has changed.
func ExampleStore_Load() {
	ctx := context.Background()
	s, db := openStore(ctx)
	defer func() { _ = db.Close() }()

	var have revisions.Head // of the document held
	follow := func() {
		r, h, err := s.Load(ctx, "rules", have)
		switch {
		case errors.Is(err, revisions.ErrUnchanged):
			fmt.Println("unchanged")
		case errors.Is(err, revisions.ErrNotActive):
			fmt.Println("nothing active")
		case err != nil:
			fmt.Println(err)
		default:
			have = h
			fmt.Println(string(r.Content))
		}
	}

	follow()
	_, _ = s.Append(ctx, revisions.Draft{Name: "rules", Content: []byte(`{"allow":["read"]}`)}, 0)
	_, _ = s.Activate(ctx, revisions.Activation{Name: "rules", Number: 1}, validateRules)
	follow()
	follow()
	// Output:
	// nothing active
	// {"allow":["read"]}
	// unchanged
}

// Old versions are deleted; the active one stays.
func ExampleStore_Prune() {
	ctx := context.Background()
	s, db := openStore(ctx)
	defer func() { _ = db.Close() }()

	for latest := range int64(5) {
		_, _ = s.Append(ctx, revisions.Draft{Name: "greeting", Content: []byte("hello")}, latest)
	}
	_, _ = s.Activate(ctx, revisions.Activation{Name: "greeting", Number: 1},
		func(context.Context, string, []byte) error { return nil })

	n, err := s.Prune(ctx, "greeting", 2)
	fmt.Println(n, err)
	left, _ := s.List(ctx, "greeting", revisions.ListOptions{})
	for _, r := range left {
		fmt.Print(r.Number, " ")
	}
	// Output:
	// 2 <nil>
	// 5 4 1
}
