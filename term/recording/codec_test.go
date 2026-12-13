package recording_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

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
