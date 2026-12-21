package outbox_test

import (
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/outbox"
)

func TestListDead(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.fail = func(outbox.Message) error { return errors.New("down") }
	r := e.relay(t, outbox.WithMaxAttempts(1))

	p, err := r.ListDead(t.Context(), outbox.ListDeadOptions{})
	if err != nil || len(p.Messages) != 0 || p.NextCursor != "" {
		t.Fatalf("empty ListDead = %+v, %v", p, err)
	}

	created := e.clk.Now()
	// a dies first; "b.1" and c die in the same millisecond, later.
	for i, batch := range [][]string{{"a"}, {"b.1", "c"}} {
		for _, id := range batch {
			e.enqueue(t, msg(id))
		}
		if i > 0 {
			e.clk.Advance(time.Minute)
		}
		for range batch {
			if _, _, err := r.Once(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.enqueue(t, msg("pending"))

	for _, tc := range []struct {
		name  string
		limit int
		pages [][]string
	}{
		{"one per page", 1, [][]string{{"c"}, {"b.1"}, {"a"}}},
		{"last page partial", 2, [][]string{{"c", "b.1"}, {"a"}}},
		{"exact fit", 3, [][]string{{"c", "b.1", "a"}}},
		{"default limit", 0, [][]string{{"c", "b.1", "a"}}},
		{"negative limit", -1, [][]string{{"c", "b.1", "a"}}},
		{"above the maximum", outbox.MaxDeadLimit + 1, [][]string{{"c", "b.1", "a"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var (
				got    [][]string
				cursor string
			)
			for {
				p, err := r.ListDead(t.Context(), outbox.ListDeadOptions{Limit: tc.limit, Cursor: cursor})
				if err != nil {
					t.Fatal(err)
				}
				var ids []string
				for _, m := range p.Messages {
					ids = append(ids, m.ID)
				}
				got = append(got, ids)
				if cursor = p.NextCursor; cursor == "" || len(got) > len(tc.pages) {
					break
				}
			}
			if !slices.EqualFunc(got, tc.pages, slices.Equal[[]string]) {
				t.Fatalf("pages = %v, want %v", got, tc.pages)
			}
		})
	}

	p, err = r.ListDead(t.Context(), outbox.ListDeadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	m := p.Messages[2]
	if m.ID != "a" || m.Subject == "" || m.Attempts != 1 || m.LastError != "down" ||
		!m.CreatedAt.Equal(created) || !m.DeadAt.Equal(created) {
		t.Fatalf("message = %+v", m)
	}
}

func TestListDeadCursorSurvivesChanges(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.pub.fail = func(outbox.Message) error { return errors.New("down") }
	r := e.relay(t, outbox.WithMaxAttempts(1))
	for _, id := range []string{"a", "b", "c"} {
		e.enqueue(t, msg(id))
		e.clk.Advance(time.Second)
		if _, _, err := r.Once(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	first, err := r.ListDead(t.Context(), outbox.ListDeadOptions{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Requeueing the row the cursor points at must not skip b.
	if err := r.Requeue(t.Context(), "c"); err != nil {
		t.Fatal(err)
	}
	next, err := r.ListDead(t.Context(), outbox.ListDeadOptions{Limit: 1, Cursor: first.NextCursor})
	if err != nil || len(next.Messages) != 1 || next.Messages[0].ID != "b" {
		t.Fatalf("second page = %+v, %v; want b", next, err)
	}
}

func TestListDeadInvalidCursor(t *testing.T) {
	t.Parallel()
	r := newEnv(t).relay(t)
	enc := base64.RawURLEncoding.EncodeToString
	for name, cursor := range map[string]string{
		"not base64":      "!!",
		"too few parts":   enc([]byte("v1.5")),
		"unknown version": enc([]byte("v2.5.a")),
		"bad time":        enc([]byte("v1.x.a")),
		"garbage":         enc([]byte(strings.Repeat("z", 8))),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := r.ListDead(t.Context(), outbox.ListDeadOptions{Cursor: cursor})
			if !errors.Is(err, outbox.ErrInvalidCursor) {
				t.Fatalf("ListDead(%q) = %v, want ErrInvalidCursor", cursor, err)
			}
		})
	}
}
