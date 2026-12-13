package recording_test

import (
	"bytes"
	"testing"

	"github.com/aurimasniekis/go-x/term/recording"
)

func BenchmarkWriterAdd(b *testing.B) {
	for name, c := range map[string]recording.Codec{"gzip": recording.Gzip(), "none": recording.None()} {
		b.Run(name, func(b *testing.B) {
			w, err := recording.Open(b.TempDir(), recording.WithCodec(c))
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = w.Close() }()
			r := out(string(bytes.Repeat([]byte("output \x1b[1mline\x1b[0m\r\n"), 8)))
			b.SetBytes(int64(len(r.Data)))
			for b.Loop() {
				if _, err := w.Add(r); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkModeTracker(b *testing.B) {
	data := bytes.Repeat([]byte("text \x1b[1;31mred\x1b[0m \x1b[?25l\x1b]0;title\x07\x1b[?25h\r\n"), 64)
	var m recording.ModeTracker
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		_, _ = m.Write(data)
	}
}

func BenchmarkHubPublish(b *testing.B) {
	var h recording.Hub
	for range 8 {
		_ = h.Subscribe("run", 1)
	}
	defer h.End("run")
	r := rec(1)
	for b.Loop() {
		h.Publish("run", r)
	}
}
