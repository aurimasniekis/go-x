package sse_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core/sse"
)

func readAll(t *testing.T, in string, limit int) ([]sse.Event, error) {
	t.Helper()
	var out []sse.Event
	for ev, err := range sse.Events(strings.NewReader(in), limit) {
		if err != nil {
			return out, err
		}
		out = append(out, ev)
	}
	return out, nil
}

func TestReader(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want []sse.Event
	}{
		{"simple", "data: hello\n\n", []sse.Event{{Data: "hello"}}},
		{"named crlf", "event: ping\r\ndata: x\r\n\r\n", []sse.Event{{Name: "ping", Data: "x"}}},
		{"multi data", "data: a\ndata: b\n\n", []sse.Event{{Data: "a\nb"}}},
		{"no space after colon", "data:x\n\n", []sse.Event{{Data: "x"}}},
		{"only one space stripped", "data:  x\n\n", []sse.Event{{Data: " x"}}},
		{"comment and unknown field", ": keepalive\nfoo: bar\ndata: 1\n\n", []sse.Event{{Data: "1"}}},
		{"id persists", "id: 7\ndata: a\n\ndata: b\n\n", []sse.Event{{Data: "a", ID: "7"}, {Data: "b", ID: "7"}}},
		{"retry", "retry: 1500\ndata: a\n\n", []sse.Event{{Data: "a", Retry: 1500}}},
		{"bad retry ignored", "retry: soon\ndata: a\n\n", []sse.Event{{Data: "a"}}},
		{"bom", "\xef\xbb\xbfdata: a\n\n", []sse.Event{{Data: "a"}}},
		{"blank lines between", "\n\ndata: a\n\n\n", []sse.Event{{Data: "a"}}},
		{"empty data", "data\n\n", []sse.Event{{Data: ""}}},
		{"truncated event discarded", "data: a\n\ndata: b", []sse.Event{{Data: "a"}}},
		{"event name only is not dispatched", "event: done\n\n", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := readAll(t, tt.in, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("event %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestReaderLimits(t *testing.T) {
	t.Parallel()
	big := "data: " + strings.Repeat("x", 100) + "\n\n"
	if _, err := readAll(t, big, 50); !errors.Is(err, sse.ErrEventTooLarge) {
		t.Errorf("single long line: %v", err)
	}
	many := strings.Repeat("data: xxxxxxxxxx\n", 20) + "\n"
	if _, err := readAll(t, many, 100); !errors.Is(err, sse.ErrEventTooLarge) {
		t.Errorf("many lines: %v", err)
	}
	long := "data: " + strings.Repeat("y", 200_000) + "\n\n" // longer than the buffer
	got, err := readAll(t, long, 1<<20)
	if err != nil || len(got) != 1 || len(got[0].Data) != 200_000 {
		t.Errorf("long line under the limit: %v", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestReaderLimitIsPerEvent(t *testing.T) {
	t.Parallel()
	for name, filler := range map[string]string{
		"comments":    ": keepalive\n\n",
		"id only":     "id: 1\n\n",
		"event only":  "event: ping\n\n",
		"retry only":  "retry: 5\n\n",
		"blank lines": "\n\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := strings.Repeat(filler, 300) + "data: real\n\n"
			got, err := readAll(t, in, 1024)
			if err != nil || len(got) != 1 || got[0].Data != "real" || got[0].Name != "" || got[0].Retry != 0 {
				t.Errorf("got %+v, %v; want one event with data real", got, err)
			}
		})
	}
	if _, err := readAll(t, "data: "+strings.Repeat("x", 2000)+"\n\n", 1024); !errors.Is(err, sse.ErrEventTooLarge) {
		t.Errorf("oversize event error = %v, want ErrEventTooLarge", err)
	}
}

func TestReaderReadError(t *testing.T) {
	t.Parallel()
	r := sse.NewReader(errReader{}, 0)
	if _, err := r.Next(); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("err = %v, want a wrapped read error", err)
	}
}

func FuzzReader(f *testing.F) {
	for _, s := range []string{"data: a\n\n", "event: x\r\ndata: y\r\n\r\n", ":c\nid: 1\nretry: 5\n\n", "data", "\n\n\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		r := sse.NewReader(strings.NewReader(in), 1<<10)
		for range len(in) + 2 {
			if _, err := r.Next(); err != nil {
				return
			}
		}
		t.Fatal("reader did not finish")
	})
}

func BenchmarkReader(b *testing.B) {
	in := strings.Repeat("event: delta\ndata: {\"text\":\"hello world\"}\n\n", 1000)
	b.SetBytes(int64(len(in)))
	for b.Loop() {
		r := sse.NewReader(strings.NewReader(in), 0)
		for {
			if _, err := r.Next(); err != nil {
				break
			}
		}
	}
}
