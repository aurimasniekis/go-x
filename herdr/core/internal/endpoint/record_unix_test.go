//go:build unix

package endpoint_test

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core/internal/endpoint"
)

func writeRecord(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("hc-tcp1 4242 "+secretHex+"\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestClassify(t *testing.T) {
	t.Parallel()
	dir := shortDir(t)
	rec := writeRecord(t, dir, "rec", 0o600)
	sock := filepath.Join(dir, "s.sock")
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	sockLink := filepath.Join(dir, "sock-link")
	recLink := filepath.Join(dir, "rec-link")
	for old, link := range map[string]string{sock: sockLink, rec: recLink} {
		if err := os.Symlink(old, link); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		path    string
		want    endpoint.Kind
		wantErr error
	}{
		{filepath.Join(dir, "missing"), endpoint.Missing, nil},
		{rec, endpoint.TCP, nil},
		{sock, endpoint.Socket, nil},
		{sockLink, endpoint.Socket, nil},
		{recLink, endpoint.Missing, endpoint.ErrRecord},
		{dir, endpoint.Socket, nil},
	}
	for _, tt := range tests {
		got, err := endpoint.Classify(tt.path)
		if got != tt.want || !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
			t.Errorf("%s: %v %v", filepath.Base(tt.path), got, err)
		}
	}
}

// shortDir is a private temporary directory with a path short enough for
// a Unix socket (t.TempDir paths are too long on macOS).
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hc") //nolint:usetesting // t.TempDir and a long $TMPDIR make Unix socket paths too long
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestReadRecord(t *testing.T) {
	t.Parallel()
	dir := shortDir(t)
	good := writeRecord(t, dir, "good", 0o600)
	r, err := endpoint.ReadRecord(good)
	if err != nil || r.Port != 4242 {
		t.Fatalf("%+v %v", r, err)
	}

	groupReadable := writeRecord(t, dir, "group", 0o600)
	if err := os.Chmod(groupReadable, 0o640); err != nil { //nolint:gosec // the test needs a record others can read
		t.Fatal(err)
	}
	linked := writeRecord(t, dir, "linked", 0o600)
	if err := os.Link(linked, filepath.Join(dir, "linked2")); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(dir, "symlink")
	if err := os.Symlink(good, symlink); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, make([]byte, 200), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{groupReadable, linked, symlink, big, filepath.Join(dir, "missing"), dir} {
		if _, err := endpoint.ReadRecord(p); err == nil {
			t.Errorf("%s: accepted", filepath.Base(p))
		}
	}

	open := shortDir(t)
	inOpen := writeRecord(t, open, "rec", 0o600)
	if err := os.Chmod(open, 0o777); err != nil { //nolint:gosec // the test needs a world-writable folder
		t.Fatal(err)
	}
	if _, err := endpoint.ReadRecord(inOpen); !errors.Is(err, endpoint.ErrRecord) {
		t.Errorf("world-writable folder: %v", err)
	}
	parentLink := filepath.Join(dir, "plink")
	if err := os.Symlink(open, parentLink); err != nil {
		t.Fatal(err)
	}
	if _, err := endpoint.ReadRecord(filepath.Join(parentLink, "rec")); !errors.Is(err, endpoint.ErrRecord) {
		t.Errorf("linked folder: %v", err)
	}
	if _, err := endpoint.ReadRecord(filepath.Join(dir, "nodir", "rec")); err == nil {
		t.Error("missing folder accepted")
	}
}
