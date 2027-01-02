package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"strings"
	"testing"
	"unicode"
)

func FuzzDemux(f *testing.F) {
	f.Add([]byte{1, 0, 0, 0, 0, 0, 0, 2, 'h', 'i'})
	f.Add([]byte{3, 0, 0, 0, 255, 255, 255, 255})
	f.Fuzz(func(t *testing.T, stream []byte) {
		var out bytes.Buffer
		_ = demux(bytes.NewReader(stream), &out, &out, 1024)
		if out.Len() > 1024 {
			t.Errorf("%d bytes written past the limit", out.Len())
		}
	})
}

func FuzzMessages(f *testing.F) {
	f.Add(`{"status":"ok"}{"errorDetail":{"message":"a\nb"}}`)
	f.Fuzz(func(t *testing.T, stream string) {
		if err := messages(strings.NewReader(stream), "pull"); err != nil {
			if strings.ContainsFunc(err.Error(), unicode.IsControl) {
				t.Errorf("control characters in %q", err)
			}
		}
	})
}

func FuzzParseVersion(f *testing.F) {
	f.Add("29.8.0-rc.1+build")
	f.Add("..")
	f.Fuzz(func(t *testing.T, s string) {
		if v, ok := parseVersion(s); ok && !v.atLeast(v) {
			t.Errorf("%q is older than itself", s)
		}
	})
}

func FuzzEvents(f *testing.F) {
	f.Add(`{"Type":"network","Action":"connect","Actor":{"ID":"a","Attributes":{"container":"b"}}}`)
	f.Fuzz(func(t *testing.T, stream string) {
		out := make(chan event)
		go events(context.Background(), strings.NewReader(stream), out)
		n := 0
		for range out {
			n++
		}
		if n > len(stream) {
			t.Errorf("%d events from %d bytes", n, len(stream))
		}
	})
}

func BenchmarkDemux(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 16<<10)
	var stream []byte
	for range 64 {
		header := make([]byte, 8)
		header[0] = 1
		binary.BigEndian.PutUint32(header[4:], uint32(len(payload)))
		stream = append(append(stream, header...), payload...)
	}
	b.SetBytes(int64(len(stream)))
	for b.Loop() {
		if err := demux(bytes.NewReader(stream), io.Discard, io.Discard, 1<<30); err != nil {
			b.Fatal(err)
		}
	}
}
