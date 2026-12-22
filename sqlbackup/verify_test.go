package sqlbackup_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/sqlbackup"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// rewrite changes the manifest of the backup at path.
func rewrite(tb testing.TB, path string, change func(*sqlbackup.Manifest)) {
	tb.Helper()
	man, err := sqlbackup.ReadManifest(path)
	if err != nil {
		tb.Fatal(err)
	}
	change(&man)
	data, err := json.Marshal(man)
	if err != nil {
		tb.Fatal(err)
	}
	put(tb, sqlbackup.ManifestPath(path), data)
}

// restamp makes the manifest of path match the file again, as if the damage
// happened before the backup was taken.
func restamp(tb testing.TB, path string) {
	tb.Helper()
	data := read(tb, path)
	rewrite(tb, path, func(m *sqlbackup.Manifest) {
		m.Size = int64(len(data))
		m.SHA256 = sum(data)
	})
}

func TestVerify(t *testing.T) {
	t.Parallel()
	flip := func(tb testing.TB, path string) {
		tb.Helper()
		data := read(tb, path)
		data[len(data)/2] ^= 0xff
		put(tb, path, data)
	}
	// scramble overwrites every page after the first, keeping the header.
	scramble := func(tb testing.TB, path string) {
		tb.Helper()
		data := read(tb, path)
		for i := 4096; i < len(data); i++ {
			data[i] = 0xa5
		}
		put(tb, path, data)
		restamp(tb, path)
	}
	tests := []struct {
		name   string
		quick  bool
		damage func(tb testing.TB, path string)
		want   []error
	}{
		{name: "intact"},
		{name: "intact quick", quick: true},
		{name: "flipped byte", damage: flip, want: []error{sqlbackup.ErrMismatch}},
		{name: "truncated", damage: func(tb testing.TB, path string) {
			tb.Helper()
			put(tb, path, read(tb, path)[:100])
		}, want: []error{sqlbackup.ErrMismatch}},
		{name: "wrong checksum in manifest", damage: func(tb testing.TB, path string) {
			tb.Helper()
			rewrite(tb, path, func(m *sqlbackup.Manifest) { m.SHA256 = sum(nil) })
		}, want: []error{sqlbackup.ErrMismatch}},
		{name: "wrong schema version in manifest", damage: func(tb testing.TB, path string) {
			tb.Helper()
			rewrite(tb, path, func(m *sqlbackup.Manifest) { m.SchemaVersion = 9 })
		}, want: []error{sqlbackup.ErrMismatch}},
		{name: "wal file", damage: func(tb testing.TB, path string) {
			tb.Helper()
			put(tb, path+"-wal", []byte("x"))
		}, want: []error{sqlbackup.ErrMismatch}},
		{name: "damaged pages", damage: scramble, want: []error{sqlbackup.ErrIntegrity, sqlitedb.ErrCorrupt}},
		{name: "damaged pages quick", quick: true, damage: scramble, want: []error{sqlbackup.ErrIntegrity}},
		{name: "not a database", damage: func(tb testing.TB, path string) {
			tb.Helper()
			put(tb, path, []byte("plain text, long enough to be read as a header"))
			restamp(tb, path)
		}, want: []error{sqlbackup.ErrIntegrity}},
		{name: "manifest not json", damage: func(tb testing.TB, path string) {
			tb.Helper()
			put(tb, sqlbackup.ManifestPath(path), []byte("{"))
		}, want: []error{sqlbackup.ErrManifest}},
		{name: "unknown format", damage: func(tb testing.TB, path string) {
			tb.Helper()
			rewrite(tb, path, func(m *sqlbackup.Manifest) { m.FormatVersion = 99 })
		}, want: []error{sqlbackup.ErrManifest}},
		{name: "no size", damage: func(tb testing.TB, path string) {
			tb.Helper()
			rewrite(tb, path, func(m *sqlbackup.Manifest) { m.Size = 0 })
		}, want: []error{sqlbackup.ErrManifest}},
		{name: "short checksum", damage: func(tb testing.TB, path string) {
			tb.Helper()
			rewrite(tb, path, func(m *sqlbackup.Manifest) { m.SHA256 = "ab" })
		}, want: []error{sqlbackup.ErrManifest}},
		{name: "oversized manifest", damage: func(tb testing.TB, path string) {
			tb.Helper()
			put(tb, sqlbackup.ManifestPath(path), make([]byte, 2<<20))
		}, want: []error{sqlbackup.ErrManifest}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var opts []sqlbackup.Option
			if tt.quick {
				opts = append(opts, sqlbackup.WithQuickCheck())
			}
			m := newManager(t, opts...)
			path := backupOf(t, m, "a note that fills a page")
			if tt.damage != nil {
				tt.damage(t, path)
			}
			_, err := m.Verify(t.Context(), path)
			if tt.want == nil && err != nil {
				t.Errorf("Verify = %v", err)
			}
			for _, want := range tt.want {
				if !errors.Is(err, want) {
					t.Errorf("Verify = %v, want %v", err, want)
				}
			}
		})
	}
}

func TestVerifyMissing(t *testing.T) {
	t.Parallel()
	_, err := newManager(t).Verify(t.Context(), filepath.Join(t.TempDir(), "none.db"))
	if !errors.Is(err, sqlbackup.ErrManifest) {
		t.Errorf("Verify = %v, want ErrManifest", err)
	}
}

func TestVerifyCanceled(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	path := backupOf(t, m)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.Verify(ctx, path); !errors.Is(err, context.Canceled) {
		t.Errorf("Verify = %v, want context.Canceled", err)
	}
}
