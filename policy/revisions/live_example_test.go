package revisions_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/policy/revisions"
)

// compileRules turns a document into what the program reads.
func compileRules(ctx context.Context, name string, content []byte) (rules, error) {
	if err := validateRules(ctx, name, content); err != nil {
		return rules{}, err
	}
	var r rules
	err := json.Unmarshal(content, &r)
	return r, err
}

// Keep a document loaded in the process that has the database, and ask who
// serves it. In another process, pass a Client instead of the Store and leave
// WithFollowerID out.
func ExampleNewLive() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, db := openStore(ctx)
	defer func() { _ = db.Close() }()
	if err := revisions.InstallFollowers(ctx, db); err != nil {
		fmt.Println(err)
		return
	}

	doc, err := revisions.NewLive(s, "rules", compileRules, revisions.WithFollowerID("gateway-1"))
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err = s.Append(ctx, revisions.Draft{Name: "rules", Content: []byte(`{"allow":["read"]}`)}, 0); err != nil {
		fmt.Println(err)
		return
	}
	// The activation is checked as a load is.
	head, err := s.Activate(ctx, revisions.Activation{Name: "rules", Number: 1}, doc.Validate)
	if err != nil {
		fmt.Println(err)
		return
	}

	// Load once before serving.
	snapshot, err := doc.Value().GetFresh(ctx, 0)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("serving:", snapshot.Value.Allow)

	done := make(chan error, 1)
	go func() {
		done <- doc.Run(ctx, revisions.Target{
			Invalidate: func() {},               // decide again what was decided before
			Pending:    func() int { return 0 }, // nothing outlives a decision here
		})
	}()

	for {
		c, err := s.Converged(ctx, "rules", head.Sequence)
		if err != nil {
			fmt.Println(err)
			return
		}
		if c.Done() && len(c.Missing("gateway-1")) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Println("applied:", doc.Applied().Sequence)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		fmt.Println(err)
	}
	// Output:
	// serving: [read]
	// applied: 1
}
