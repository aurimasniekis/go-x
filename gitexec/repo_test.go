package gitexec_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/gitexec"
)

func TestRevParseIsAncestorCount(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := newRepo(t, g)
	first, err := g.RevParse(t.Context(), dir, "HEAD")
	if err != nil || len(first) < 40 {
		t.Fatalf("RevParse(HEAD) = %q, %v", first, err)
	}
	commitFile(t, g, dir, "b.txt", "two\n", "second")
	commitFile(t, g, dir, "c.txt", "three\n", "third")
	head, _ := g.RevParse(t.Context(), dir, "HEAD")

	if _, err := g.RevParse(t.Context(), dir, "nonexistent-branch"); !errors.Is(err, gitexec.ErrRefNotFound) {
		t.Errorf("RevParse(missing) = %v, want ErrRefNotFound", err)
	}
	for _, bad := range []string{"", "--all", "a b"} {
		if _, err := g.RevParse(t.Context(), dir, bad); !errors.Is(err, gitexec.ErrInvalidArgument) {
			t.Errorf("RevParse(%q) = %v, want ErrInvalidArgument", bad, err)
		}
	}

	ancestors := []struct {
		name, a, b string
		want       bool
		wantErr    bool
	}{
		{"older of newer", first, head, true, false},
		{"same", head, head, true, false},
		{"newer of older", head, first, false, false},
		{"unknown commit", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", head, false, true},
		{"option-like", "--all", head, false, true},
	}
	for _, tt := range ancestors {
		got, err := g.IsAncestor(t.Context(), dir, tt.a, tt.b)
		if got != tt.want || (err != nil) != tt.wantErr {
			t.Errorf("%s: IsAncestor = %v, %v; want %v, error %v", tt.name, got, err, tt.want, tt.wantErr)
		}
	}

	counts := []struct {
		name, a, b string
		want       int
		wantErr    bool
	}{
		{"since first", first, head, 2, false},
		{"all", "", head, 3, false},
		{"none", head, head, 0, false},
		{"unknown", "", "nonexistent-branch", 0, true},
		{"option-like", "", "--all", 0, true},
	}
	for _, tt := range counts {
		got, err := g.Count(t.Context(), dir, tt.a, tt.b)
		if got != tt.want || (err != nil) != tt.wantErr {
			t.Errorf("%s: Count = %d, %v; want %d, error %v", tt.name, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestBundleRoundTrip(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	src := newRepo(t, g)
	first, _ := g.RevParse(t.Context(), src, "HEAD")
	commitFile(t, g, src, "b.txt", "two\n", "second")
	head, _ := g.RevParse(t.Context(), src, "HEAD")

	full, err := g.Bundle(t.Context(), src, "", "HEAD", 0)
	if err != nil || len(full) == 0 {
		t.Fatalf("Bundle = %d bytes, %v", len(full), err)
	}
	dst := t.TempDir()
	must(t, g, dst, "init", "--quiet")
	got, err := g.Unbundle(t.Context(), dst, full, "HEAD", "refs/heads/copy")
	if err != nil || got != head {
		t.Fatalf("Unbundle = %q, %v; want %q", got, err, head)
	}
	if n, err := g.Count(t.Context(), dst, "", "refs/heads/copy"); err != nil || n != 2 {
		t.Errorf("Count in the copy = %d, %v", n, err)
	}

	t.Run("too large", func(t *testing.T) {
		t.Parallel()
		if _, err := g.Bundle(t.Context(), src, "", "HEAD", 10); !errors.Is(err, gitexec.ErrTooLarge) {
			t.Fatalf("error = %v, want ErrTooLarge", err)
		}
	})
	t.Run("incremental needs its base", func(t *testing.T) {
		t.Parallel()
		inc, err := g.Bundle(t.Context(), src, first, "HEAD", 0)
		if err != nil {
			t.Fatal(err)
		}
		empty := t.TempDir()
		must(t, g, empty, "init", "--quiet")
		if _, err := g.Unbundle(t.Context(), empty, inc, "HEAD", "refs/heads/x"); !errors.Is(err, gitexec.ErrMissingBase) {
			t.Fatalf("error = %v, want ErrMissingBase", err)
		}
		if got, err := g.Unbundle(t.Context(), dst, inc, "HEAD", "refs/heads/inc"); err != nil || got != head {
			t.Fatalf("Unbundle with its base = %q, %v", got, err)
		}
	})
	t.Run("garbage", func(t *testing.T) {
		t.Parallel()
		_, err := g.Unbundle(t.Context(), dst, []byte("not a bundle"), "HEAD", "refs/heads/y")
		var ge *gitexec.Error
		if !errors.As(err, &ge) || !strings.Contains(err.Error(), "invalid bundle") {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("bad arguments", func(t *testing.T) {
		t.Parallel()
		if _, err := g.Bundle(t.Context(), src, "--x", "HEAD", 0); !errors.Is(err, gitexec.ErrInvalidArgument) {
			t.Errorf("Bundle bad base = %v", err)
		}
		if _, err := g.Unbundle(t.Context(), dst, full, "HEAD", "--force"); !errors.Is(err, gitexec.ErrInvalidArgument) {
			t.Errorf("Unbundle bad target = %v", err)
		}
	})
}
