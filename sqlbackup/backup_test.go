package sqlbackup_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/sqlbackup"
)

type sourceFunc func(ctx context.Context, dst string) error

func (f sourceFunc) Snapshot(ctx context.Context, dst string) error { return f(ctx, dst) }

func TestCreate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := newNotes(t, filepath.Join(dir, "app.db"), "one", "two")
	m := newManager(t)
	dst := filepath.Join(dir, "backups", "copy.db")
	meta := map[string]string{"app_version": "1.4.0"}

	man, err := m.Create(t.Context(), db, dst, meta)
	if err != nil {
		t.Fatal(err)
	}
	data := read(t, dst)
	sum := sha256.Sum256(data)
	if man.FormatVersion != sqlbackup.FormatVersion || man.CreatedAt != start.UnixMilli() ||
		man.SchemaVersion != 2 || man.Size != int64(len(data)) || man.SHA256 != hex.EncodeToString(sum[:]) ||
		man.Metadata["app_version"] != "1.4.0" {
		t.Errorf("manifest = %+v", man)
	}
	stored, err := sqlbackup.ReadManifest(dst)
	if err != nil {
		t.Fatal(err)
	}
	if stored.SHA256 != man.SHA256 || stored.Metadata["app_version"] != "1.4.0" {
		t.Errorf("stored manifest = %+v", stored)
	}
	if got := notes(t, dst); !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("notes = %q", got)
	}
	if got, want := list(t, filepath.Dir(dst)), []string{"copy.db", "copy.db.manifest.json"}; !slices.Equal(got, want) {
		t.Errorf("directory = %q, want %q", got, want)
	}
	if _, err := m.Create(t.Context(), db, dst, nil); !errors.Is(err, sqlbackup.ErrExists) {
		t.Errorf("second Create = %v, want ErrExists", err)
	}
}

func TestCreateFailures(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	tests := []struct {
		name string
		src  sourceFunc
		meta map[string]string
		want error
	}{
		{name: "source fails", src: func(context.Context, string) error { return boom }, want: boom},
		{name: "not a database", src: func(_ context.Context, dst string) error {
			return os.WriteFile(dst, []byte("plain text, long enough to be read as a header"), 0o600)
		}, want: sqlbackup.ErrIntegrity},
		{name: "huge metadata", src: func(_ context.Context, dst string) error {
			return os.WriteFile(dst, nil, 0o600)
		}, meta: map[string]string{"k": string(make([]byte, 2<<20))}, want: sqlbackup.ErrInvalidOption},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			_, err := newManager(t).Create(t.Context(), tt.src, filepath.Join(dir, "copy.db"), tt.meta)
			if !errors.Is(err, tt.want) {
				t.Errorf("Create = %v, want %v", err, tt.want)
			}
			if got := list(t, dir); len(got) != 0 {
				t.Errorf("left behind %q", got)
			}
		})
	}
}

func TestSchemaVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup []string
		table string
		want  int64
	}{
		{name: "no table"},
		{name: "table without version", setup: []string{"CREATE TABLE schema_migrations (id INTEGER)"}},
		{name: "empty table", setup: []string{"CREATE TABLE schema_migrations (version INTEGER)"}},
		{name: "custom table", table: "app_versions", want: 7, setup: []string{
			"CREATE TABLE app_versions (version INTEGER)", "INSERT INTO app_versions VALUES (3), (7)",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			db := openDB(t, filepath.Join(dir, "app.db"))
			for _, q := range tt.setup {
				exec(t, db, q)
			}
			m := newManager(t, sqlbackup.WithMigrationsTable(tt.table))
			dst := filepath.Join(dir, "copy.db")
			man, err := m.Create(t.Context(), db, dst, nil)
			if err != nil {
				t.Fatal(err)
			}
			if man.SchemaVersion != tt.want {
				t.Errorf("schema version = %d, want %d", man.SchemaVersion, tt.want)
			}
			if _, err := m.Verify(t.Context(), dst); err != nil {
				t.Errorf("Verify = %v", err)
			}
		})
	}
}

func TestNewRejectsTableName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a b", "1abc", "x;drop", "main.table"} {
		if _, err := sqlbackup.New(sqlbackup.WithMigrationsTable(name)); !errors.Is(err, sqlbackup.ErrInvalidOption) {
			t.Errorf("New(%q) = %v, want ErrInvalidOption", name, err)
		}
	}
}

func TestZeroManager(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := newNotes(t, filepath.Join(dir, "app.db"))
	var m sqlbackup.Manager
	b, err := m.CreateIn(t.Context(), db, dir, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Verify(t.Context(), b.Path); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(sqlbackup.ManifestPath(b.Path))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != fs.FileMode(0o600) {
		t.Errorf("manifest mode = %v", fi.Mode())
	}
}

func TestCreateIn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := newNotes(t, filepath.Join(dir, "app.db"))
	m := newManager(t)
	backups := filepath.Join(dir, "backups")
	var got []string
	for range 3 {
		b, err := m.CreateIn(t.Context(), db, backups, "nightly", nil)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, filepath.Base(b.Path))
	}
	want := []string{
		"nightly-20260102T030405.006Z.db",
		"nightly-20260102T030405.006Z-2.db",
		"nightly-20260102T030405.006Z-3.db",
	}
	if !slices.Equal(got, want) {
		t.Errorf("names = %q, want %q", got, want)
	}
	if _, err := m.CreateIn(t.Context(), db, backups, "../x", nil); !errors.Is(err, sqlbackup.ErrInvalidOption) {
		t.Errorf("CreateIn = %v, want ErrInvalidOption", err)
	}
	exists := sourceFunc(func(context.Context, string) error { return fs.ErrExist })
	if _, err := m.CreateIn(t.Context(), exists, backups, "", nil); !errors.Is(err, fs.ErrExist) {
		t.Errorf("CreateIn = %v, want fs.ErrExist", err)
	}
}
