package recording_test

import (
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/term/recording"
)

// tick returns a clock that starts at 2026-01-01T00:00:00Z and moves one
// second each time it is read, so the examples print the same times on
// every run.
func tick() func() time.Time {
	now := time.Unix(1767225600, 0).UTC()
	return func() time.Time {
		now = now.Add(time.Second)
		return now
	}
}

// This example records a short session into a directory and reads it
// back. A recorder adds an open record with the terminal size, the
// program's output as it arrives, and a close record with the exit code;
// Close flushes the rest to disk.
func Example() {
	dir, err := os.MkdirTemp("", "recording")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	w, err := recording.Open(dir, recording.WithClock(tick()))
	if err != nil {
		panic(err)
	}
	for _, r := range []*recording.Record{
		{Kind: recording.KindOpen, Cols: 80, Rows: 24},
		{Kind: recording.KindOutput, Data: []byte("$ make\r\n")},
		{Kind: recording.KindOutput, Data: []byte("ok\r\n")},
		{Kind: recording.KindClose, ExitCode: new(0), Reason: "exited"},
	} {
		if _, err := w.Add(*r); err != nil {
			panic(err)
		}
	}
	if err := w.Close(); err != nil {
		panic(err)
	}

	res, err := recording.Read(os.DirFS(dir), 0)
	if err != nil {
		panic(err)
	}
	segs, _ := recording.Segments(os.DirFS(dir))
	fmt.Println(segs)
	for i := range res.Records {
		r := &res.Records[i]
		fmt.Printf("%d %s %s %q\n", r.Seq, r.Time().Format(time.TimeOnly), r.Kind, r.Data)
	}
	// Output:
	// [seg-000001.jsonl.zst]
	// 1 00:00:01 open ""
	// 2 00:00:02 o "$ make\r\n"
	// 3 00:00:03 o "ok\r\n"
	// 4 00:00:04 close ""
}

// A late viewer of a long recording asks Tail for the end that fits its
// budget. The prelude restores the modes the skipped output set (here the
// alternate screen and a hidden cursor), so the tail draws as it did live.
func ExampleTail() {
	dir, err := os.MkdirTemp("", "recording")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	w, err := recording.Open(dir, recording.WithClock(tick()))
	if err != nil {
		panic(err)
	}
	for _, r := range []*recording.Record{
		{Kind: recording.KindOpen, Cols: 120, Rows: 40},
		{Kind: recording.KindOutput, Data: []byte("\x1b[?1049h\x1b[?25l")},
		{Kind: recording.KindOutput, Data: []byte("a lot of earlier output")},
		{Kind: recording.KindOutput, Data: []byte("\x1b[Hlatest screen")},
	} {
		if _, err := w.Add(*r); err != nil {
			panic(err)
		}
	}
	if err := w.Close(); err != nil {
		panic(err)
	}

	tail, err := recording.Tail(os.DirFS(dir), 20)
	if err != nil {
		panic(err)
	}
	fmt.Printf("size %dx%d, skipped %d bytes\n", tail.Cols, tail.Rows, tail.Skipped)
	fmt.Printf("prelude %q\n", tail.Prelude())
	for i := range tail.Records {
		fmt.Printf("%d %q\n", tail.Records[i].Seq, tail.Records[i].Data)
	}
	// Output:
	// size 120x40, skipped 37 bytes
	// prelude "\x1b[?1049h\x1b[?25l"
	// 4 "\x1b[Hlatest screen"
}

// A Hub hands each record to every viewer of the recording without
// waiting. A viewer whose queue is full misses records and is marked
// lagged; it then reads the stored records after the last one it showed
// (from Read or Scan) and continues from its channel, skipping records it
// already has.
func ExampleHub() {
	var hub recording.Hub
	fast := hub.Subscribe("run-1", 8)
	slow := hub.Subscribe("run-1", 1)
	defer fast.Close()
	defer slow.Close()

	for seq := range uint64(3) {
		hub.Publish("run-1", recording.Record{Seq: seq + 1, Kind: recording.KindOutput, Data: []byte("x")})
	}

	fmt.Println("fast:", (<-fast.C).Seq, (<-fast.C).Seq, (<-fast.C).Seq, fast.Lagged())
	fmt.Println("slow:", (<-slow.C).Seq, slow.TakeLagged())
	// Output:
	// fast: 1 2 3 false
	// slow: 1 true
}

// A receiver keeps the sender's sequence numbers with Append. Records it
// already has are skipped, so the sender can ship everything above the
// last acknowledgement again after a reconnect; Stored is the value to
// acknowledge, once a flush made the records durable.
func ExampleWriter_Append() {
	dir, err := os.MkdirTemp("", "recording")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	w, err := recording.Open(dir)
	if err != nil {
		panic(err)
	}
	defer func() { _ = w.Close() }()
	for _, seq := range []uint64{1, 2, 2, 3} {
		ok, err := w.Append(recording.Record{Seq: seq, T: 1767225600000000, Kind: recording.KindOutput})
		if err != nil {
			panic(err)
		}
		fmt.Println(seq, ok)
	}
	fmt.Println("stored before flush:", w.Stored())
	if err := w.Flush(); err != nil {
		panic(err)
	}
	fmt.Println("stored after flush:", w.Stored())
	// Output:
	// 1 true
	// 2 true
	// 2 false
	// 3 true
	// stored before flush: 0
	// stored after flush: 3
}

// ExportAsciicast turns records into a file asciinema can play. Version 3
// event times are intervals; a close record with an exit code becomes an
// exit event.
func ExampleExportAsciicast() {
	recs := []recording.Record{
		{Seq: 1, T: 1767225600000000, Kind: recording.KindOpen, Cols: 80, Rows: 24},
		{Seq: 2, T: 1767225600250000, Kind: recording.KindOutput, Data: []byte("hello\r\n")},
		{Seq: 3, T: 1767225601000000, Kind: recording.KindSize, Cols: 100, Rows: 30},
		{Seq: 4, T: 1767225601500000, Kind: recording.KindClose, ExitCode: new(0)},
	}
	err := recording.ExportAsciicast(os.Stdout, slices.Values(recs), recording.AsciicastOptions{Title: "demo"})
	if err != nil {
		panic(err)
	}
	// Output:
	// {"version":3,"term":{"cols":80,"rows":24},"timestamp":1767225600,"title":"demo"}
	// [0.250,"o","hello\r\n"]
	// [0.750,"r","100x30"]
	// [0.500,"x","0"]
}

// A ModeTracker follows the DEC private modes in output written in any
// pieces, even when a write ends inside an escape sequence.
func ExampleModeTracker() {
	var m recording.ModeTracker
	_, _ = io.WriteString(&m, "\x1b[?1049h\x1b[?20")
	fmt.Println(m.InSequence())
	_, _ = io.WriteString(&m, "04h\x1b[?1049l")
	fmt.Println(m.InSequence(), m.Modes())
	// Output:
	// true
	// false [{2004 true} {1049 false}]
}

// Gzip writes gzip segments instead of the default zstd; readers open both
// without being told.
func ExampleGzip() {
	dir, err := os.MkdirTemp("", "recording")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	w, err := recording.Open(dir, recording.WithCodec(recording.Gzip()), recording.WithClock(tick()))
	if err != nil {
		panic(err)
	}
	if _, err := w.Add(recording.Record{Kind: recording.KindOutput, Data: []byte("hi")}); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	segs, _ := recording.Segments(os.DirFS(dir))
	res, err := recording.Read(os.DirFS(dir), 0)
	if err != nil {
		panic(err)
	}
	fmt.Println(segs, len(res.Records))
	// Output:
	// [seg-000001.jsonl.gz] 1
}

// WithCodec selects how segments are compressed: Zstd (the default), Gzip or
// None, which stores plain JSON lines; an application codec implements the
// Codec interface. Readers find the codec of each segment by its file name.
func ExampleWithCodec() {
	dir, err := os.MkdirTemp("", "recording")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	w, err := recording.Open(dir, recording.WithCodec(recording.None()), recording.WithClock(tick()))
	if err != nil {
		panic(err)
	}
	if _, err := w.Add(recording.Record{Kind: recording.KindOutput, Data: []byte("hi")}); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	b, err := os.ReadFile(dir + "/seg-000001.jsonl")
	if err != nil {
		panic(err)
	}
	fmt.Print(string(b))
	// Output:
	// {"seq":1,"t":1767225601000000,"k":"o","d":"aGk="}
}

// WithSegmentSuffix makes the Writer name segments the way go-spaceman
// does, "seg-000001.smrec.zst". Readers accept both ".jsonl" and ".smrec"
// segments, even in one directory.
func ExampleWithSegmentSuffix() {
	dir, err := os.MkdirTemp("", "recording")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	w, err := recording.Open(dir, recording.WithClock(tick()), recording.WithSegmentSuffix(".smrec"))
	if err != nil {
		panic(err)
	}
	if _, err := w.Add(recording.Record{Kind: recording.KindOutput, Data: []byte("hi")}); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}

	segs, _ := recording.Segments(os.DirFS(dir))
	res, err := recording.Read(os.DirFS(dir), 0)
	if err != nil {
		panic(err)
	}
	fmt.Println(segs, len(res.Records))
	// Output: [seg-000001.smrec.zst] 1
}

// ReadSegments reads segments that are not in a directory, here through an
// opener over a directory; central would open objects from storage. LastSeq
// reads the last sequence number of one segment without a Writer.
func ExampleReadSegments() {
	dir, err := os.MkdirTemp("", "recording")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	w, err := recording.Open(dir, recording.WithClock(tick()), recording.WithSegmentSuffix(".smrec"))
	if err != nil {
		panic(err)
	}
	for _, s := range []string{"a", "b", "c"} {
		if _, err := w.Add(recording.Record{Kind: recording.KindOutput, Data: []byte(s)}); err != nil {
			panic(err)
		}
	}
	if err := w.Close(); err != nil {
		panic(err)
	}

	fsys := os.DirFS(dir)
	open := func(name string) (io.ReadCloser, error) { return fsys.Open(name) }
	names := []string{"seg-000001.smrec.zst"}

	res, err := recording.ReadSegments(names, open, 1)
	if err != nil {
		panic(err)
	}
	for i := range res.Records {
		fmt.Printf("%d %q\n", res.Records[i].Seq, res.Records[i].Data)
	}

	f, _ := open(names[0])
	defer func() { _ = f.Close() }()
	seq, found, torn := recording.LastSeq(f)
	fmt.Println(seq, found, torn)
	// Output:
	// 2 "b"
	// 3 "c"
	// 3 true false
}
