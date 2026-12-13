package recording_test

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/term/recording"
)

// testdata/zstd/seg-000001.jsonl.zst was made by the zstd command line tool,
// as two frames concatenated; no codec is registered to read it.
func TestReadsZstdFixture(t *testing.T) {
	t.Parallel()
	fsys := osDirFS("testdata/zstd")
	res, err := recording.Read(fsys, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seqs(res.Records), []uint64{1, 2, 3, 4}) || res.Truncated || res.Gaps != 0 {
		t.Errorf("Read = seqs %v truncated %v gaps %d", seqs(res.Records), res.Truncated, res.Gaps)
	}
	if string(res.Records[1].Data) != "hello" || string(res.Records[2].Data) != "world" {
		t.Errorf("data = %q %q", res.Records[1].Data, res.Records[2].Data)
	}
	tail, err := recording.Tail(fsys, 5)
	if err != nil {
		t.Fatal(err)
	}
	if tail.LastSeq != 4 || len(tail.Records) == 0 || tail.Records[len(tail.Records)-1].Seq != 4 {
		t.Errorf("Tail = last %d seqs %v", tail.LastSeq, seqs(tail.Records))
	}
}

// A writer continues a recording whatever codec its segments are in, and
// readers, Tail and the live Hub handle the mix.
func TestMixedCodecsTailAndHub(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir, recording.WithCodec(recording.Gzip()))
	add(t, w, out("one"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	w = open(t, dir) // default: zstd, numbering continues
	add(t, w, out("two"))
	add(t, w, out("three"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	names, err := recording.Segments(os.DirFS(dir))
	if err != nil || !slices.Equal(names, []string{"seg-000001.jsonl.gz", "seg-000002.jsonl.zst"}) {
		t.Fatalf("Segments = %v, %v", names, err)
	}
	res := read(t, dir, 0)
	if res.Truncated || len(res.Records) != 3 {
		t.Fatalf("Read = %d records, truncated %v", len(res.Records), res.Truncated)
	}
	tail, err := recording.Tail(osDirFS(dir), 0)
	if err != nil || tail.LastSeq != res.LastSeq || len(tail.Records) != len(res.Records) {
		t.Fatalf("Tail = %+v, %v", tail, err)
	}

	// A late viewer: replay from the tail, then follow the hub while a
	// new writer appends zstd segments.
	var h recording.Hub
	v := h.Subscribe("run", 0)
	defer v.Close()
	w = open(t, dir)
	h.Publish("run", add(t, w, out("live")))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	live := drain(v)
	if len(live) != 1 || live[0] <= res.LastSeq {
		t.Errorf("live viewer got %v after seq %d", live, res.LastSeq)
	}
	after := read(t, dir, tail.LastSeq)
	if len(after.Records) != 1 || after.Records[0].Seq != live[0] {
		t.Errorf("records after the tail: %v, live %v", seqs(after.Records), live)
	}
}

func TestZstdTornFrame(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir)
	add(t, w, out("a"))
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	add(t, w, out("b"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "seg-000001.jsonl.zst")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b[:len(b)-6], 0o600); err != nil { //nolint:gosec // path is in t.TempDir()
		t.Fatal(err)
	}
	res := read(t, dir, 0)
	if !res.Truncated || len(res.Records) == 0 || string(res.Records[len(res.Records)-1].Data) == "b" {
		t.Errorf("torn zstd: truncated %v seqs %v", res.Truncated, seqs(res.Records))
	}
}

// A frame header that declares a 512 MiB window is refused before any of it
// is allocated: the segment reads as truncated, with no records.
func TestZstdHugeWindowRefused(t *testing.T) { //nolint:paralleltest // measures the process's allocations, which parallel tests would inflate
	// Magic, descriptor (no single-segment flag), window descriptor 19<<3
	// (2^29 bytes), then one last raw block of one byte.
	seg := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x13 << 3, 0x09, 0x00, 0x00, 'x'}
	fsys := fstest.MapFS{"seg-000001.jsonl.zst": {Data: seg}}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res, err := recording.Read(fsys, 0)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Records) != 0 {
		t.Errorf("Read = %d records, truncated %v", len(res.Records), res.Truncated)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
		t.Errorf("Read allocated %d MiB", got>>20)
	}
}

// A line longer than the cap ends the segment as truncated and keeps the
// records before it.
func TestOverlongLineTruncates(t *testing.T) {
	t.Parallel()
	data := []byte("{\"seq\":1,\"t\":1,\"k\":\"o\",\"d\":\"aGk=\"}\n")
	data = append(data, bytes.Repeat([]byte("a"), 33<<20)...)
	res, err := recording.Read(fstest.MapFS{"seg-000001.jsonl": {Data: data}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || !slices.Equal(seqs(res.Records), []uint64{1}) {
		t.Errorf("Read = seqs %v truncated %v", seqs(res.Records), res.Truncated)
	}
}
