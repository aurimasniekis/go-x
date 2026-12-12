package script_test

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/aurimasniekis/go-x/hostexec/internal/script"
)

// chunked returns a reader that yields data in pieces whose sizes come
// from sizes, so marker boundaries fall anywhere.
func chunked(data, sizes []byte) io.Reader {
	var parts []io.Reader
	for i := 0; len(data) > 0; i++ {
		n := 1
		if len(sizes) > 0 {
			n = int(sizes[i%len(sizes)])%64 + 1
		}
		n = min(n, len(data))
		parts = append(parts, iotest.OneByteReader(bytes.NewReader(nil)), bytes.NewReader(data[:n]))
		data = data[n:]
	}
	return io.MultiReader(parts...)
}

// FuzzMarker checks that the demuxers never panic, forward exactly the
// bytes after the first marker line, and report the first status line.
func FuzzMarker(f *testing.F) {
	f.Add([]byte("noise\n"), []byte("payload"), []byte{1, 2, 3})
	f.Add([]byte(""), []byte(marker+"\n"), []byte{0})
	f.Add([]byte(marker[:10]), []byte("x"), []byte{7})
	f.Fuzz(func(t *testing.T, noise, payload, sizes []byte) {
		if bytes.Contains(noise, []byte(marker)) {
			t.Skip()
		}
		in := slices.Concat(noise, []byte(marker+"\n"), payload)
		var out bytes.Buffer
		found, err := script.SkipToMarker(&out, chunked(in, sizes), marker)
		if err != nil || !found || !bytes.Equal(out.Bytes(), payload) {
			t.Fatalf("SkipToMarker: %v %v %q, want %q", found, err, out.Bytes(), payload)
		}
		out.Reset()
		if found, _ := script.SkipToMarker(&out, chunked(noise, sizes), marker); found || out.Len() > 0 {
			t.Fatalf("SkipToMarker forwarded %q without a marker", out.Bytes())
		}

		in = slices.Concat(noise, []byte(marker+" pid 1\n"), payload)
		var pre bytes.Buffer
		status, rest, err := script.ReadStatus(chunked(in, sizes), marker, &pre)
		if err != nil || status != "pid 1" || !bytes.Equal(pre.Bytes(), noise) || !bytes.HasPrefix(payload, rest) {
			t.Fatalf("ReadStatus: %q %q %v, pre %q", status, rest, err, pre.Bytes())
		}
	})
}

// FuzzScript checks that arbitrary arguments, environment values and
// directory names reach the program unchanged through the bootstrap.
func FuzzScript(f *testing.F) {
	f.Add("a b", "it's\n$x", "`id`")
	f.Add("", "", "\xff")
	f.Fuzz(func(t *testing.T, a, b, value string) {
		if strings.ContainsRune(a+b+value, 0) {
			t.Skip("NUL cannot cross a command line")
		}
		spec := script.Spec{
			Marker: marker,
			Env:    []string{"X=" + value},
			Args:   []string{"/bin/sh", "-c", dumpArgs, "sh", a, b},
		}
		r := run(t, script.Bootstrap, spec, "")
		fields := strings.Split(r.stdout, "\x00")
		if r.code != 0 || len(fields) < 4 || fields[0] != a || fields[1] != b || fields[3] != "X="+value {
			t.Fatalf("code %d, fields %q", r.code, fields)
		}
	})
}
