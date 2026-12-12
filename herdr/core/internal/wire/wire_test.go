package wire_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		channel uint32
		kind    byte
		payload []byte
	}{
		{name: "empty", channel: 0, kind: wire.Close, payload: nil},
		{name: "json", channel: 0, kind: wire.Data, payload: []byte(`{"id":1}`)},
		{name: "stream", channel: 7, kind: wire.Data, payload: []byte("hi")},
		{name: "credit", channel: 3, kind: wire.Credit, payload: wire.U32(4096)},
		{name: "max channel", channel: ^uint32(0), kind: wire.SizeControl, payload: []byte{80, 0, 24, 0, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, err := wire.Append(nil, tt.channel, tt.kind, tt.payload)
			if err != nil {
				t.Fatal(err)
			}
			if len(b) != wire.HeaderSize+len(tt.payload) {
				t.Fatalf("len = %d", len(b))
			}
			f, err := wire.Read(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			if f.Channel != tt.channel || f.Kind != tt.kind || !bytes.Equal(f.Payload, tt.payload) {
				t.Fatalf("got %+v", f)
			}
		})
	}
}

func TestAppendTooLarge(t *testing.T) {
	t.Parallel()
	_, err := wire.Append(nil, 1, wire.Data, make([]byte, wire.MaxPayload+1))
	if !errors.Is(err, wire.ErrFrame) {
		t.Fatalf("err = %v", err)
	}
}

func TestReadErrors(t *testing.T) {
	t.Parallel()
	huge := []byte{1, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}
	cut, _ := wire.Append(nil, 1, wire.Data, []byte("hello"))
	tests := []struct {
		name string
		in   []byte
		want error
	}{
		{name: "clean end", in: nil, want: io.EOF},
		{name: "short header", in: []byte{1, 2}, want: io.ErrUnexpectedEOF},
		{name: "oversized", in: huge, want: wire.ErrFrame},
		{name: "short payload", in: cut[:len(cut)-2], want: io.ErrUnexpectedEOF},
		{name: "header only", in: cut[:wire.HeaderSize], want: io.ErrUnexpectedEOF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := wire.Read(bytes.NewReader(tt.in))
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
	if _, _, err := wire.DecodeHeader([]byte{1}); !errors.Is(err, wire.ErrFrame) {
		t.Fatalf("short DecodeHeader: %v", err)
	}
}

func TestSize(t *testing.T) {
	t.Parallel()
	cols, rows, flags, err := wire.ParseSize(wire.Size(300, 70))
	if err != nil || cols != 300 || rows != 70 || flags != 0 {
		t.Fatalf("got %d %d %d %v", cols, rows, flags, err)
	}
	cols, rows, flags, err = wire.ParseSize([]byte{80, 0, 24, 0, 1})
	if err != nil || cols != 80 || rows != 24 || flags != 1 {
		t.Fatalf("got %d %d %d %v", cols, rows, flags, err)
	}
	if _, _, _, err := wire.ParseSize([]byte{1, 2, 3}); !errors.Is(err, wire.ErrFrame) {
		t.Fatalf("err = %v", err)
	}
}

func TestLines(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		chunks []string
		want   []string
		rest   int
	}{
		{name: "whole", chunks: []string{"a\nb\n"}, want: []string{"a", "b"}},
		{name: "split", chunks: []string{"ab", "c\nd", "e\n"}, want: []string{"abc", "de"}},
		{name: "blank lines skipped", chunks: []string{"\n\na\n\n"}, want: []string{"a"}},
		{name: "unfinished", chunks: []string{"a\nbc"}, want: []string{"a"}, rest: 2},
		{name: "byte at a time", chunks: strings.Split("xy\nz\n", ""), want: []string{"xy", "z"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var l wire.Lines
			var got []string
			for _, c := range tt.chunks {
				if err := l.Write([]byte(c)); err != nil {
					t.Fatal(err)
				}
				for {
					line, ok := l.Next()
					if !ok {
						break
					}
					got = append(got, string(line))
				}
			}
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
			if l.Pending() != tt.rest {
				t.Fatalf("pending = %d, want %d", l.Pending(), tt.rest)
			}
		})
	}
}

func TestLinesMax(t *testing.T) {
	t.Parallel()
	l := wire.Lines{Max: 4}
	if err := l.Write([]byte("abcd")); err != nil {
		t.Fatal(err)
	}
	if err := l.Write([]byte("\nabcde")); !errors.Is(err, wire.ErrLineTooLong) {
		t.Fatalf("err = %v", err)
	}
	if l.Pending() != 0 {
		t.Fatal("not reset")
	}
}

func FuzzRead(f *testing.F) {
	seed, _ := wire.Append(nil, 3, wire.Data, []byte("hello"))
	f.Add(seed)
	f.Add([]byte{0, 0, 0, 0, 2, 0, 0, 0, 0})
	f.Add([]byte{1, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, in []byte) {
		r := bytes.NewReader(in)
		for {
			fr, err := wire.Read(r)
			if err != nil {
				return
			}
			out, err := wire.Append(nil, fr.Channel, fr.Kind, fr.Payload)
			if err != nil {
				t.Fatal(err)
			}
			again, err := wire.Read(bytes.NewReader(out))
			if err != nil || again.Channel != fr.Channel || again.Kind != fr.Kind || !bytes.Equal(again.Payload, fr.Payload) {
				t.Fatalf("round trip: %+v vs %+v (%v)", again, fr, err)
			}
		}
	})
}

func FuzzLines(f *testing.F) {
	f.Add([]byte("a\nb"), []byte("c\n"))
	f.Add([]byte("\n\n"), []byte(""))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		var l wire.Lines
		var got []byte
		for _, c := range [][]byte{a, b} {
			if err := l.Write(c); err != nil {
				t.Fatal(err)
			}
			for {
				line, ok := l.Next()
				if !ok {
					break
				}
				if bytes.IndexByte(line, '\n') >= 0 || len(line) == 0 {
					t.Fatalf("bad line %q", line)
				}
				got = append(got, line...)
			}
		}
		all := append(append([]byte{}, a...), b...)
		end := bytes.LastIndexByte(all, '\n')
		want := bytes.ReplaceAll(all[:end+1], []byte("\n"), nil)
		if !bytes.Equal(got, want) {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}
