package revisions_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/policy/revisions"
)

// A follower of the shape docs/following.md builds, over a policy-like
// document.
func TestFollower(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	type rules struct {
		Allow []string `json:"allow"`
	}
	validate := func(_ context.Context, _ string, content []byte) error {
		return json.Unmarshal(content, &rules{})
	}
	var (
		current rules
		have    uint64
	)
	load := func() error {
		r, head, err := s.Load(ctx, "rules", have)
		if err != nil {
			return err
		}
		var next rules
		if err := json.Unmarshal(r.Content, &next); err != nil {
			return err
		}
		current, have = next, head.Sequence
		return nil
	}
	step := func(number, expect int64) {
		t.Helper()
		if _, err := s.Activate(ctx, revisions.Activation{Name: "rules", Number: number, ExpectActive: expect}, validate); err != nil {
			t.Fatal(err)
		}
	}
	check := func(allow string, sequence uint64) {
		t.Helper()
		if err := load(); err != nil {
			t.Fatal(err)
		}
		if len(current.Allow) != 1 || current.Allow[0] != allow || have != sequence {
			t.Fatalf("follower has %v at %d, want %s at %d", current.Allow, have, allow, sequence)
		}
		if err := load(); !errors.Is(err, revisions.ErrUnchanged) {
			t.Fatalf("second load: %v", err)
		}
	}
	add(t, s, "rules", `{"allow":["read"]}`)
	add(t, s, "rules", `{"allow":["write"]}`)
	add(t, s, "rules", `{"allow":`)
	step(1, 0)
	check("read", 1)
	step(2, 1)
	check("write", 2)
	_, err := s.Activate(ctx, revisions.Activation{Name: "rules", Number: 3, ExpectActive: 2}, validate)
	if !errors.Is(err, revisions.ErrInvalidDocument) {
		t.Fatalf("invalid: %v", err)
	}
	if err := load(); !errors.Is(err, revisions.ErrUnchanged) {
		t.Fatalf("after a refused activation: %v", err)
	}
	step(1, 2)
	check("read", 3)
}
