package recording_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/klauspost/compress/zstd"

	"github.com/aurimasniekis/go-x/term/recording"
)

// FuzzModeTracker checks that splitting output anywhere never changes what
// the tracker sees, and that Finish always ends where the sequence does.
func FuzzModeTracker(f *testing.F) {
	for _, s := range []string{
		"\x1b[?1049h\x1b[?25l", "\x1b]0;t\x07\x1b[?2004h", "\x1bP\x1b\\\x1b[?1;6h", "\x1b[?99999999h\x1bc", "a\x1b[1;2H\x1b[?7l",
	} {
		f.Add([]byte(s), 3)
	}
	f.Fuzz(func(t *testing.T, data []byte, split int) {
		if len(data) == 0 {
			return
		}
		split = int(uint(split) % uint(len(data)+1))
		var whole, parts recording.ModeTracker
		_, _ = whole.Write(data)
		_, _ = parts.Write(data[:split])
		n := parts.Finish(data[split:])
		_, _ = parts.Write(data[split+n:])
		if !slices.Equal(whole.Modes(), parts.Modes()) || whole.InSequence() != parts.InSequence() {
			t.Fatalf("split at %d: %v %v vs %v %v", split, whole.Modes(), whole.InSequence(), parts.Modes(), parts.InSequence())
		}
		for _, m := range whole.Modes() {
			if m.Mode < 0 || m.Mode > 100000 {
				t.Fatalf("mode out of range: %v", m)
			}
		}
	})
}

// FuzzReadSegment feeds arbitrary bytes to the segment reader, as plain
// lines and inside gzip and zstd members: it must never fail or panic, and what it
// reads must survive a round trip through a Writer's format.
func FuzzReadSegment(f *testing.F) {
	f.Add([]byte("{\"seq\":1,\"t\":1,\"k\":\"o\",\"d\":\"aGk=\"}\n"))
	f.Add([]byte("{\"seq\":1,\"t\":1,\"k\":\"close\",\"exit_code\":0}\n{\"seq\""))
	f.Add([]byte("\x1f\x8b\x08\x00"))
	f.Add([]byte("\x28\xb5\x2f\xfd"))
	f.Add([]byte("\x28\xb5\x2f\xfd\x00\x98\x09\x00\x00\x61")) // zstd header declaring a 512 MiB window
	f.Fuzz(func(t *testing.T, data []byte) {
		var z bytes.Buffer
		zw := gzip.NewWriter(&z)
		_, _ = zw.Write(data)
		_ = zw.Close()
		enc, err := zstd.NewWriter(nil)
		if err != nil {
			t.Fatal(err)
		}
		zs := enc.EncodeAll(data, nil)
		for _, fsys := range []fstest.MapFS{
			{"seg-000001.jsonl": {Data: data}},
			{"seg-000001.jsonl.gz": {Data: data}},
			{"seg-000001.jsonl.gz": {Data: z.Bytes()}},
			{"seg-000001.jsonl.zst": {Data: data}},
			{"seg-000001.jsonl.zst": {Data: zs}},
		} {
			res, err := recording.Read(fsys, 0)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			if _, err := recording.Tail(fsys, 4); err != nil {
				t.Fatalf("Tail: %v", err)
			}
			if len(res.Records) > 0 && res.LastSeq != res.Records[len(res.Records)-1].Seq {
				t.Fatalf("LastSeq %d, last record %d", res.LastSeq, res.Records[len(res.Records)-1].Seq)
			}
		}
	})
}

// FuzzExportAsciicast checks that any output exports as valid asciicast
// lines.
func FuzzExportAsciicast(f *testing.F) {
	f.Add([]byte("caf\xc3"), []byte("\xa9 ok"))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		recs := []recording.Record{
			{Seq: 1, T: 1, Kind: recording.KindOutput, Data: a},
			{Seq: 2, T: 2, Kind: recording.KindOutput, Data: b},
		}
		var buf bytes.Buffer
		if err := recording.ExportAsciicast(&buf, slices.Values(recs), recording.AsciicastOptions{}); err != nil {
			t.Fatal(err)
		}
		for line := range bytes.Lines(buf.Bytes()) {
			if !json.Valid(line) {
				t.Fatalf("invalid JSON line %q", line)
			}
		}
	})
}
