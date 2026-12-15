package sqlmigrate_test

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/sqlmigrate"
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func TestLoad(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"0002_create_notes.sql":         file("CREATE TABLE notes (id INTEGER);\n"),
		"0001_create_users.sql":         file("CREATE TABLE users (id INTEGER);\n"),
		"10_add_index.up.sql":           file("CREATE INDEX notes_id ON notes (id);\n"),
		"10_add_index.down.sql":         file("DROP INDEX notes_id;\n"),
		"README.md":                     file("# migrations\n"),
		".0003_hidden.sql":              file("garbage"),
		"old/0004_in_subdir.sql":        file("garbage"),
		"0011_goose.sql":                file("-- +goose Up\nCREATE TABLE g (id INTEGER);\n-- +goose Down\nDROP TABLE g;\n"),
		"0012_multi_part_name.sql":      file("SELECT 1;"),
		"0013_add_col_up.sql":           file("SELECT 13;"),
		"0013_add_col_down.sql":         file("SELECT -13;"),
		"20260115123045123_ms_up.sql":   file("SELECT 17;"),
		"20260115123045123_ms_down.sql": file("SELECT -17;"),
	}
	migs, err := sqlmigrate.Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		version int64
		name    string
		sql     string
	}{
		{1, "create_users", "CREATE TABLE users (id INTEGER);\n"},
		{2, "create_notes", "CREATE TABLE notes (id INTEGER);\n"},
		{10, "add_index", "CREATE INDEX notes_id ON notes (id);\n"},
		{11, "goose", "CREATE TABLE g (id INTEGER);\n"},
		{12, "multi_part_name", "SELECT 1;"},
		{13, "add_col", "SELECT 13;"},
		{20260115123045123, "ms", "SELECT 17;"},
	}
	if len(migs) != len(want) {
		t.Fatalf("got %d migrations, want %d: %+v", len(migs), len(want), migs)
	}
	for i, w := range want {
		m := migs[i]
		if m.Version != w.version || m.Name != w.name || m.SQL != w.sql || m.Func != nil {
			t.Errorf("migs[%d] = %+v, want %+v", i, m, w)
		}
	}

	db := openDB(t)
	if res := mustUp(t, db, migs); res.To != 20260115123045123 || !tableExists(t, db, "g") {
		t.Fatalf("res = %+v", res)
	}
}

func TestLoadInvalid(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fsys fstest.MapFS
	}{
		{"no underscore", fstest.MapFS{"0001.sql": file("SELECT 1")}},
		{"empty name", fstest.MapFS{"0001_.sql": file("SELECT 1")}},
		{"no version", fstest.MapFS{"_init.sql": file("SELECT 1")}},
		{"letters in version", fstest.MapFS{"v1_init.sql": file("SELECT 1")}},
		{"signed version", fstest.MapFS{"+1_init.sql": file("SELECT 1")}},
		{"zero version", fstest.MapFS{"0000_init.sql": file("SELECT 1")}},
		{"overflow", fstest.MapFS{"99999999999999999999_init.sql": file("SELECT 1")}},
		{"duplicate", fstest.MapFS{"1_a.sql": file("SELECT 1"), "0001_b.sql": file("SELECT 2")}},
		{"empty file", fstest.MapFS{"1_a.sql": file("")}},
		{"comment only", fstest.MapFS{"1_a.sql": file("-- nothing yet\n")}},
		{"goose down only", fstest.MapFS{"1_a.sql": file("-- +goose Down\nDROP TABLE x;\n")}},
		{"sqlmigrate unknown annotation", fstest.MapFS{"1_a.sql": file("-- +sqlmigrate Up\nSELECT 1;\n")}},
		{"goose envsub", fstest.MapFS{"1_a.sql": file("-- +goose Up\n-- +goose ENVSUB ON\nSELECT 1;\n")}},
		{"goose two ups", fstest.MapFS{"1_a.sql": file("-- +goose Up\nSELECT 1;\n-- +goose Up\nSELECT 2;\n")}},
		{"sql before goose up", fstest.MapFS{"1_a.sql": file("SELECT 0;\n-- +goose Up\nSELECT 1;\n")}},
		{"goose two downs", fstest.MapFS{"1_a.sql": file("-- +goose Up\nSELECT 1;\n-- +goose Down\n-- +goose Down\n")}},
		{"goose up after down", fstest.MapFS{"1_a.sql": file("-- +goose Up\nSELECT 1;\n-- +goose Down\n-- +goose Up\n")}},
		{"empty goose up", fstest.MapFS{"1_a.sql": file("-- +goose Up\n-- +goose Down\nDROP TABLE x;\n")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := sqlmigrate.Load(tt.fsys); !errors.Is(err, sqlmigrate.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

// brokenFS lists a migration it cannot open. It only has Open, so
// fs.ReadDir and fs.ReadFile cannot bypass it.
type brokenFS struct{ m fstest.MapFS }

func (b brokenFS) Open(name string) (fs.File, error) {
	if name == "." {
		return b.m.Open(name)
	}
	return nil, fs.ErrPermission
}

func TestLoadReadErrors(t *testing.T) {
	t.Parallel()
	if _, err := sqlmigrate.Load(brokenFS{fstest.MapFS{"1_a.sql": file("SELECT 1")}}); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("read file: err = %v", err)
	}
	if _, err := sqlmigrate.Load(brokenFS{fstest.MapFS{}}); err != nil {
		t.Fatalf("empty dir: %v", err)
	}
	sub, _ := fs.Sub(fstest.MapFS{"x": file("")}, "missing")
	if _, err := sqlmigrate.Load(sub); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing dir: err = %v", err)
	}
}

func TestChecksum(t *testing.T) {
	t.Parallel()
	const sum = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" // SHA-256 of ""
	if got := sqlmigrate.Checksum(""); got != sum {
		t.Errorf("Checksum(\"\") = %s", got)
	}
	if sqlmigrate.Checksum("a\r\nb\r\n") != sqlmigrate.Checksum("a\nb\n") {
		t.Error("CRLF changes the checksum")
	}
	if sqlmigrate.Checksum("a\nb") == sqlmigrate.Checksum("a\nb ") {
		t.Error("trailing space does not change the checksum")
	}
}
