package wire_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/aurimasniekis/go-x/claude/headless/internal/wire"
)

// readAll returns every line of r, and the error that ended them.
func readAll(r *wire.Reader) ([]string, error) {
	var lines []string
	for {
		line, err := r.Next()
		if err != nil {
			return lines, err
		}
		lines = append(lines, string(line))
	}
}

func TestReader(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		in    string
		max   int
		lines []string
		err   error
	}{
		{"empty", "", 10, nil, io.EOF},
		{"one", "abc\n", 10, []string{"abc"}, io.EOF},
		{"unterminated", "abc\ndef", 10, []string{"abc", "def"}, io.EOF},
		{"blank lines", "\n\nx\n", 10, []string{"", "", "x"}, io.EOF},
		{"carriage return kept", "a\r\n", 10, []string{"a\r"}, io.EOF},
		{"exact limit", "12345\n", 5, []string{"12345"}, io.EOF},
		{"too long", "ok\n123456\nlater\n", 5, []string{"ok"}, wire.ErrTooLong},
		{"too long unterminated", "123456", 5, nil, wire.ErrTooLong},
		{"long line spans buffers", strings.Repeat("x", 200<<10) + "\n", 300 << 10, []string{strings.Repeat("x", 200<<10)}, io.EOF},
		{"long line over limit", strings.Repeat("x", 200<<10) + "\n", 100 << 10, nil, wire.ErrTooLong},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := wire.NewReader(iotest.HalfReader(strings.NewReader(tt.in)), tt.max)
			lines, err := readAll(r)
			if !errors.Is(err, tt.err) {
				t.Fatalf("error = %v, want %v", err, tt.err)
			}
			if strings.Join(lines, "|") != strings.Join(tt.lines, "|") || len(lines) != len(tt.lines) {
				t.Fatalf("lines = %q, want %q", lines, tt.lines)
			}
			if _, again := r.Next(); !errors.Is(again, tt.err) {
				t.Fatalf("second error = %v, want %v", again, tt.err)
			}
		})
	}
}

func TestReaderReadError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	r := wire.NewReader(io.MultiReader(strings.NewReader("a\nb"), iotest.ErrReader(boom)), 10)
	lines, err := readAll(r)
	if !errors.Is(err, boom) || len(lines) != 2 || lines[1] != "b" {
		t.Fatalf("lines = %q, err = %v", lines, err)
	}
}

// chunked yields data in pieces whose sizes come from sizes, cycling.
type chunked struct {
	data  []byte
	sizes []byte
	i     int
}

func (c *chunked) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := 1
	if len(c.sizes) > 0 {
		n = int(c.sizes[c.i%len(c.sizes)]) + 1
		c.i++
	}
	n = min(n, len(p), len(c.data))
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

func FuzzReader(f *testing.F) {
	f.Add([]byte("{\"type\":\"user\"}\n{\"a\":1}\n"), []byte{0, 3, 7}, 16)
	f.Add([]byte("no newline"), []byte{1}, 4)
	f.Add([]byte("\n\n\r\n"), []byte{}, 1)
	f.Fuzz(func(t *testing.T, data, sizes []byte, maxLen int) {
		maxLen = 1 + abs(maxLen)%64
		r := wire.NewReader(&chunked{data: data, sizes: sizes}, maxLen)
		got, err := readAll(r)

		// The reference: split on newlines; a trailing empty piece is not
		// a line.
		want := strings.Split(string(data), "\n")
		if want[len(want)-1] == "" {
			want = want[:len(want)-1]
		}
		for i, line := range want {
			if len(line) > maxLen {
				if !errors.Is(err, wire.ErrTooLong) {
					t.Fatalf("line %d is %d bytes over limit %d, error = %v", i, len(line), maxLen, err)
				}
				want = want[:i]
				break
			}
		}
		if !errors.Is(err, wire.ErrTooLong) && !errors.Is(err, io.EOF) {
			t.Fatalf("unexpected error %v", err)
		}
		if len(got) != len(want) {
			t.Fatalf("got %d lines, want %d: %q vs %q", len(got), len(want), got, want)
		}
		for i := range got {
			if !bytes.Equal([]byte(got[i]), []byte(want[i])) {
				t.Fatalf("line %d = %q, want %q", i, got[i], want[i])
			}
		}
	})
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
