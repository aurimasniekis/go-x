package revisions_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/aurimasniekis/go-x/policy/revisions"
)

type followed struct {
	Allow []string `json:"allow"`
}

// parseFollowed is the parse function of docs/following.md.
func parseFollowed(content []byte) (followed, error) {
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.DisallowUnknownFields()
	var r *followed
	if err := dec.Decode(&r); err != nil {
		return followed{}, err
	}
	if r == nil {
		return followed{}, errors.New("rules: null")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return followed{}, errors.New("rules: data after the document")
	}
	return *r, nil
}

func TestFollowerParse(t *testing.T) {
	t.Parallel()
	for _, content := range []string{`null`, `{"alow":["x"]}`, `{"allow":[]} {}`, `{"allow":`, ``} {
		if _, err := parseFollowed([]byte(content)); err == nil {
			t.Errorf("%q was accepted", content)
		}
	}
}

var (
	errRegressed = errors.New("sequence went back")
	errConflict  = errors.New("another document at the same sequence")
)

// follower is the loader of docs/following.md together with the rule of
// policy/live for what it returns: a higher sequence is taken, a lower one and
// another document at the same one are refused.
type follower struct {
	s     *revisions.Store
	head  revisions.Head // the loader's memory
	value followed
	// live's state
	sequence uint64
	digest   string
}

func (f *follower) poll(ctx context.Context) error {
	var have revisions.Head
	if f.head.Sequence == f.sequence {
		have = f.head
	}
	r, head, err := f.s.Load(ctx, "rules", have)
	if err != nil {
		return err
	}
	value, err := parseFollowed(r.Content)
	if err != nil {
		return err
	}
	if head.Sequence > f.sequence {
		f.head = head
	}
	switch {
	case head.Sequence < f.sequence:
		return errRegressed
	case head.Sequence == f.sequence && r.Digest != f.digest:
		return errConflict
	}
	f.value, f.sequence, f.digest = value, head.Sequence, r.Digest
	return nil
}

// A follower of the shape docs/following.md builds, over a policy-like
// document.
func TestFollower(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	ctx := t.Context()
	validate := func(_ context.Context, _ string, content []byte) error {
		_, err := parseFollowed(content)
		return err
	}
	f := &follower{s: s}
	step := func(number, expect int64) {
		t.Helper()
		if _, err := s.Activate(ctx, revisions.Activation{Name: "rules", Number: number, ExpectActive: expect}, validate); err != nil {
			t.Fatal(err)
		}
	}
	// A second poll confirms what the first one took, and errors repeat.
	poll := func(want error, allow string, sequence uint64) {
		t.Helper()
		err := f.poll(ctx)
		if want == nil {
			if err != nil {
				t.Fatal(err)
			}
			want = revisions.ErrUnchanged
		} else if !errors.Is(err, want) {
			t.Fatalf("poll: %v, want %v", err, want)
		}
		if err := f.poll(ctx); !errors.Is(err, want) {
			t.Fatalf("second poll: %v, want %v", err, want)
		}
		if len(f.value.Allow) != 1 || f.value.Allow[0] != allow || f.sequence != sequence {
			t.Fatalf("follower has %v at %d, want %s at %d", f.value.Allow, f.sequence, allow, sequence)
		}
	}
	add(t, s, "rules", `{"allow":["read"]}`)
	add(t, s, "rules", `{"allow":["everything"]}`)
	add(t, s, "rules", `{"allow":["nothing"]}`)
	add(t, s, "rules", `{"alow":["x"]}`)
	step(1, 0)
	poll(nil, "read", 1)
	step(2, 1)
	poll(nil, "everything", 2)
	_, err := s.Activate(ctx, revisions.Activation{Name: "rules", Number: 4, ExpectActive: 2}, validate)
	if !errors.Is(err, revisions.ErrInvalidDocument) {
		t.Fatalf("invalid: %v", err)
	}
	poll(revisions.ErrUnchanged, "everything", 2)

	// The database goes back to a backup from sequence 1, and someone
	// activates without MinSequence.
	exec(t, db, "UPDATE revision_heads SET active = 1, sequence = 1")
	poll(errRegressed, "everything", 2)
	step(3, 1)
	poll(errConflict, "everything", 2)
	step(3, 3)
	poll(nil, "nothing", 3)
}
