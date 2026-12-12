package script_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/aurimasniekis/go-x/hostexec/internal/script"
)

func TestSkipToMarker(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		in    string
		want  string
		found bool
	}{
		{"marker first", marker + "\npayload", "payload", true},
		{"noise lines", "motd\nmore\n" + marker + "\npayload\n", "payload\n", true},
		{"noise without newline", "noise" + marker + "\nx", "x", true},
		{"second marker kept", marker + "\n" + marker + "\n", marker + "\n", true},
		{"marker without newline", marker + "payload", "", false},
		{"no marker", "just noise\n", "", false},
		{"empty", "", "", false},
	}
	for _, tt := range tests {
		for _, oneByte := range []bool{false, true} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				var src io.Reader = strings.NewReader(tt.in)
				if oneByte {
					src = iotest.OneByteReader(src)
				}
				var out bytes.Buffer
				found, err := script.SkipToMarker(&out, src, marker)
				if err != nil || found != tt.found || out.String() != tt.want {
					t.Errorf("got %q, %v, %v; want %q, %v", out.String(), found, err, tt.want, tt.found)
				}
			})
		}
	}
}

func TestReadStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		in     string
		status string
		pre    string
		rest   string
	}{
		{"status only", marker + " pid 42\n", "pid 42", "", ""},
		{"noise and rest", "warn\n" + marker + " pid 7\nprogram err", "pid 7", "warn\n", "program err"},
		{"noise without newline", "warn" + marker + " notfound\n", "notfound", "warn", ""},
		{"no status", "ssh: connect refused\n", "", "ssh: connect refused\n", ""},
		{"truncated status", "x" + marker + " pid", "", "x" + marker + " pid", ""},
	}
	for _, tt := range tests {
		for _, oneByte := range []bool{false, true} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				var src io.Reader = strings.NewReader(tt.in)
				if oneByte {
					src = iotest.OneByteReader(src)
				}
				var pre bytes.Buffer
				status, rest, err := script.ReadStatus(src, marker, &pre)
				if err != nil || status != tt.status || pre.String() != tt.pre {
					t.Errorf("got %q pre %q err %v; want %q pre %q", status, pre.String(), err, tt.status, tt.pre)
				}
				// With one-byte reads nothing is read past the line.
				if !oneByte && string(rest) != tt.rest {
					t.Errorf("rest %q, want %q", rest, tt.rest)
				}
			})
		}
	}
}

type failWriter struct{ n int }

func (w *failWriter) Write(p []byte) (int, error) {
	w.n += len(p)
	return 0, errors.New("closed")
}

func TestForwardDrainsAfterWriteError(t *testing.T) {
	t.Parallel()
	src := strings.NewReader(strings.Repeat("x", 100_000))
	w := &failWriter{}
	err := script.Forward(w, []byte("head"), src)
	if err == nil || src.Len() != 0 {
		t.Errorf("err %v, %d bytes left", err, src.Len())
	}
}

func TestForwardReadError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	if err := script.Forward(io.Discard, nil, iotest.ErrReader(boom)); !errors.Is(err, boom) {
		t.Errorf("err = %v", err)
	}
	if _, err := script.SkipToMarker(io.Discard, iotest.ErrReader(boom), marker); !errors.Is(err, boom) {
		t.Errorf("SkipToMarker err = %v", err)
	}
	if _, _, err := script.ReadStatus(iotest.ErrReader(boom), marker, io.Discard); !errors.Is(err, boom) {
		t.Errorf("ReadStatus err = %v", err)
	}
}
