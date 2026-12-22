package sqlbackup_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/sqlbackup"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// bundleOf packs a backup holding the note "old" with two extra files.
func bundleOf(tb testing.TB, m *sqlbackup.Manager) string {
	tb.Helper()
	backup := backupOf(tb, m, "old")
	dir := tb.TempDir()
	put(tb, filepath.Join(dir, "config"), []byte("config from the backup"))
	put(tb, filepath.Join(dir, "key"), []byte("key from the backup"))
	bundle := filepath.Join(dir, "app.bundle")
	_, err := m.Bundle(tb.Context(), backup, bundle,
		sqlbackup.File{Name: "config.toml", Path: filepath.Join(dir, "config")},
		sqlbackup.File{Name: "keys/master", Path: filepath.Join(dir, "key")})
	if err != nil {
		tb.Fatal(err)
	}
	return bundle
}

func TestBundleRoundTrip(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	bundle := bundleOf(t, m)
	dir := filepath.Join(t.TempDir(), "data")
	path := filepath.Join(dir, "app.db")

	res, err := m.RestoreBundle(t.Context(), bundle, path)
	if err != nil {
		t.Fatal(err)
	}
	if res.SafetyCopy != "" || res.Manifest.SchemaVersion != 2 || len(res.Files) != 2 || res.Files[0].SafetyCopy != "" {
		t.Errorf("result = %+v", res)
	}
	if got := list(t, dir); !slices.Equal(got, []string{"app.db", "app.db.lock", "config.toml", "keys"}) {
		t.Errorf("data directory = %q", got)
	}
	if got := string(read(t, filepath.Join(dir, "keys", "master"))); got != "key from the backup" {
		t.Errorf("key = %q", got)
	}
	if got := notes(t, path); !slices.Equal(got, []string{"old"}) {
		t.Errorf("notes = %q", got)
	}
}

func TestRestoreKeepsSafetyCopies(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	bundle := bundleOf(t, m)
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	db := newNotes(t, path, "current")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "config.toml"), []byte("current config"))

	res, err := m.RestoreBundle(t.Context(), bundle, path)
	if err != nil {
		t.Fatal(err)
	}
	if want := path + ".pre-restore-20260102T030405.006Z"; res.SafetyCopy != want {
		t.Errorf("safety copy = %q, want %q", res.SafetyCopy, want)
	}
	if got := notes(t, res.SafetyCopy); !slices.Equal(got, []string{"current"}) {
		t.Errorf("safety notes = %q", got)
	}
	if got := notes(t, path); !slices.Equal(got, []string{"old"}) {
		t.Errorf("notes = %q", got)
	}
	if got := string(read(t, res.Files[0].SafetyCopy)); got != "current config" {
		t.Errorf("safety config = %q", got)
	}

	// The same instant again must not overwrite the first safety copy.
	again, err := m.RestoreBundle(t.Context(), bundle, path)
	if err != nil {
		t.Fatal(err)
	}
	if again.SafetyCopy != res.SafetyCopy+"-2" {
		t.Errorf("second safety copy = %q", again.SafetyCopy)
	}
	if got := notes(t, res.SafetyCopy); !slices.Equal(got, []string{"current"}) {
		t.Errorf("first safety copy changed: %q", got)
	}
}

// TestRestoreAfterCrash restores over a database whose last writes are only
// in the WAL, as a killed application leaves it.
func TestRestoreAfterCrash(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	backup := backupOf(t, m, "old")

	live := filepath.Join(t.TempDir(), "app.db")
	db := newNotes(t, live, "in the wal")
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		put(t, path+suffix, read(t, live+suffix))
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	res, err := m.RestoreBackup(t.Context(), backup, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := notes(t, res.SafetyCopy); !slices.Equal(got, []string{"in the wal"}) {
		t.Errorf("safety notes = %q", got)
	}
	if got := notes(t, path); !slices.Equal(got, []string{"old"}) {
		t.Errorf("notes = %q", got)
	}
	if _, err := m.Verify(t.Context(), backup); err != nil {
		t.Errorf("backup changed: %v", err)
	}
}

func TestRestoreOverDamagedDatabase(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	backup := backupOf(t, m, "old")
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	garbage := []byte("this is not a database, but it is what we have")
	put(t, path, garbage)
	put(t, path+"-wal", []byte("stale wal"))
	put(t, path+"-journal", []byte("stale journal"))

	res, err := m.RestoreBackup(t.Context(), backup, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, res.SafetyCopy); !bytes.Equal(got, garbage) {
		t.Errorf("safety copy = %q", got)
	}
	for _, suffix := range []string{"-wal", "-journal"} {
		if _, err := os.Stat(path + suffix); err == nil {
			t.Errorf("%s left next to the restored database", suffix)
		}
	}
	if got := notes(t, path); !slices.Equal(got, []string{"old"}) {
		t.Errorf("notes = %q", got)
	}
}

func TestRestoreThroughSymlink(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	backup := backupOf(t, m, "old")
	dir := t.TempDir()
	target := filepath.Join(dir, "real.db")
	put(t, target, nil)
	link := filepath.Join(dir, "app.db")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symlinks:", err)
	}
	if _, err := m.RestoreBackup(t.Context(), backup, link); err != nil {
		t.Fatal(err)
	}
	if got := notes(t, target); !slices.Equal(got, []string{"old"}) {
		t.Errorf("notes = %q", got)
	}
}

func TestRestoreRefusesLiveDatabase(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		open func(t *testing.T, path string)
	}{
		{name: "lock held", open: func(t *testing.T, path string) {
			t.Helper()
			openDB(t, path, sqlitedb.WithLock())
		}},
		{name: "open in WAL mode", open: func(t *testing.T, path string) {
			t.Helper()
			openDB(t, path)
		}},
		{name: "in a transaction", open: func(t *testing.T, path string) {
			t.Helper()
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			c, err := db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			for _, q := range []string{"PRAGMA journal_mode = DELETE", "BEGIN IMMEDIATE"} {
				if _, err := c.ExecContext(t.Context(), q); err != nil {
					t.Fatal(err)
				}
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newManager(t)
			backup := backupOf(t, m, "old")
			dir := t.TempDir()
			path := filepath.Join(dir, "app.db")
			db := newNotes(t, path, "current")
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			tt.open(t, path)
			_, err := m.RestoreBackup(t.Context(), backup, path)
			if !errors.Is(err, sqlbackup.ErrLive) {
				t.Fatalf("RestoreBackup = %v, want ErrLive", err)
			}
			for _, name := range list(t, dir) {
				if strings.Contains(name, "restore") {
					t.Errorf("left behind %q", name)
				}
			}
		})
	}
}

type entry struct {
	name string
	data []byte
}

func pack(tb testing.TB, entries []entry) []byte {
	tb.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: e.name, Size: int64(len(e.data)), Mode: 0o600}); err != nil {
			tb.Fatal(err)
		}
		if _, err := tw.Write(e.data); err != nil {
			tb.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

func unpack(tb testing.TB, data []byte) []entry {
	tb.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		tb.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var out []entry
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			tb.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			tb.Fatal(err)
		}
		out = append(out, entry{name: hdr.Name, data: body})
	}
}

// withExtra replaces the extra files of a bundle's entries by one file.
func withExtra(tb testing.TB, entries []entry, name string) []entry {
	tb.Helper()
	body := []byte("planted")
	index, err := json.Marshal([]map[string]any{{"name": name, "size": len(body), "sha256": sum(body)}})
	if err != nil {
		tb.Fatal(err)
	}
	return []entry{entries[0], {"files.json", index}, entries[2], {"files/" + name, body}}
}

func TestRestoreRejectsBadBundles(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	good := read(t, bundleOf(t, m))
	edit := func(change func(t *testing.T, e []entry) []entry) func(*testing.T) []byte {
		return func(t *testing.T) []byte {
			t.Helper()
			return pack(t, change(t, unpack(t, good)))
		}
	}
	planted := func(name string) func(*testing.T) []byte {
		return edit(func(t *testing.T, e []entry) []entry {
			t.Helper()
			return withExtra(t, e, name)
		})
	}
	tests := []struct {
		name string
		data func(t *testing.T) []byte
		want error
	}{
		{name: "not gzip", data: func(*testing.T) []byte { return []byte("hello") }, want: sqlbackup.ErrBundle},
		{name: "truncated", data: func(*testing.T) []byte { return good[:len(good)/2] }, want: sqlbackup.ErrBundle},
		{name: "bad gzip checksum", data: func(*testing.T) []byte {
			d := slices.Clone(good)
			d[len(d)-6] ^= 0xff
			return d
		}, want: sqlbackup.ErrBundle},
		{name: "empty archive", data: edit(func(*testing.T, []entry) []entry { return nil }), want: sqlbackup.ErrBundle},
		{name: "wrong order", data: edit(func(_ *testing.T, e []entry) []entry {
			e[0], e[1] = e[1], e[0]
			return e
		}), want: sqlbackup.ErrBundle},
		{name: "extra entry", data: edit(func(_ *testing.T, e []entry) []entry {
			return append(e, entry{"files/more", nil})
		}), want: sqlbackup.ErrBundle},
		{name: "bad index", data: edit(func(_ *testing.T, e []entry) []entry {
			e[1].data = []byte("{")
			return e
		}), want: sqlbackup.ErrBundle},
		{name: "huge index", data: edit(func(_ *testing.T, e []entry) []entry {
			e[1].data = make([]byte, 2<<20)
			return e
		}), want: sqlbackup.ErrBundle},
		{name: "bad manifest", data: edit(func(_ *testing.T, e []entry) []entry {
			e[0].data = []byte("{}")
			return e
		}), want: sqlbackup.ErrManifest},
		{name: "changed database", data: edit(func(_ *testing.T, e []entry) []entry {
			e[2].data[200] ^= 0xff
			return e
		}), want: sqlbackup.ErrMismatch},
		{name: "database of another size", data: edit(func(_ *testing.T, e []entry) []entry {
			e[2].data = e[2].data[:100]
			return e
		}), want: sqlbackup.ErrMismatch},
		{name: "changed extra file", data: edit(func(_ *testing.T, e []entry) []entry {
			e[3].data[0] ^= 0xff
			return e
		}), want: sqlbackup.ErrMismatch},
		{name: "path escape", data: planted("../evil"), want: sqlbackup.ErrBundle},
		{name: "absolute path", data: planted("/evil"), want: sqlbackup.ErrBundle},
		{name: "replaces database", data: planted("app.db"), want: sqlbackup.ErrBundle},
		{name: "replaces wal", data: planted("app.db-wal"), want: sqlbackup.ErrBundle},
		{name: "replaces lock", data: planted("app.db.lock"), want: sqlbackup.ErrBundle},
		{name: "safety copy name", data: planted("x.pre-restore-1"), want: sqlbackup.ErrBundle},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "app.db")
			put(t, path, []byte("untouched"))
			bundle := filepath.Join(t.TempDir(), "bad.bundle")
			put(t, bundle, tt.data(t))
			_, err := m.RestoreBundle(t.Context(), bundle, path)
			if !errors.Is(err, tt.want) {
				t.Errorf("RestoreBundle = %v, want %v", err, tt.want)
			}
			if got := list(t, dir); !slices.Equal(got, []string{"app.db", "app.db.lock"}) {
				t.Errorf("data directory = %q", got)
			}
			if got := string(read(t, path)); got != "untouched" {
				t.Errorf("database = %q", got)
			}
		})
	}
}

func TestRestoreRefusesBadTargets(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	bundle := bundleOf(t, m)
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	if err := os.Mkdir(filepath.Join(dir, "config.toml"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RestoreBundle(t.Context(), bundle, path); err == nil {
		t.Error("restored over a directory")
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	backup := backupOf(t, m)
	if _, err := m.RestoreBackup(t.Context(), backup, path); err == nil {
		t.Error("restored a database over a directory")
	}
	if _, err := m.RestoreBackup(t.Context(), backup, ""); !errors.Is(err, sqlbackup.ErrInvalidOption) {
		t.Errorf("empty path = %v, want ErrInvalidOption", err)
	}
}

func TestRestoreFailures(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	if _, err := m.RestoreBundle(t.Context(), filepath.Join(dir, "none"), path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing bundle = %v", err)
	}
	if _, err := m.RestoreBackup(t.Context(), filepath.Join(dir, "none"), path); !errors.Is(err, sqlbackup.ErrManifest) {
		t.Errorf("missing backup = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.RestoreBackup(ctx, backupOf(t, m), path); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled = %v", err)
	}
	if got := list(t, dir); !slices.Equal(got, []string{"app.db.lock"}) {
		t.Errorf("data directory = %q", got)
	}
}

func TestBundleErrors(t *testing.T) {
	t.Parallel()
	m := newManager(t)
	backup := backupOf(t, m)
	dir := t.TempDir()
	other := filepath.Join(dir, "file")
	put(t, other, []byte("x"))
	taken := filepath.Join(dir, "taken")
	put(t, taken, []byte("x"))
	tests := []struct {
		name   string
		backup string
		dst    string
		extra  []sqlbackup.File
		want   error
	}{
		{name: "no backup", backup: other, want: sqlbackup.ErrManifest},
		{name: "exists", dst: taken, want: sqlbackup.ErrExists},
		{name: "bad name", extra: []sqlbackup.File{{Name: "../x", Path: other}}, want: sqlbackup.ErrInvalidOption},
		{name: "repeated name", extra: []sqlbackup.File{{Name: "x", Path: other}, {Name: "x", Path: other}}, want: sqlbackup.ErrInvalidOption},
		{name: "file and directory", extra: []sqlbackup.File{{Name: "x/y", Path: other}, {Name: "x", Path: other}}, want: sqlbackup.ErrInvalidOption},
		{name: "missing file", extra: []sqlbackup.File{{Name: "x", Path: filepath.Join(dir, "none")}}, want: os.ErrNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			src, dst := tt.backup, tt.dst
			if src == "" {
				src = backup
			}
			if dst == "" {
				dst = filepath.Join(t.TempDir(), "out")
			}
			if _, err := m.Bundle(t.Context(), src, dst, tt.extra...); !errors.Is(err, tt.want) {
				t.Errorf("Bundle = %v, want %v", err, tt.want)
			}
		})
	}
}
