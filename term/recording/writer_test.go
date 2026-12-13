package recording_test

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/term/recording"
)

// rawCodec is an application codec: plain JSON lines with its own suffix.
type rawCodec struct{}

func (rawCodec) NewWriter(w io.Writer) io.WriteCloser { return recording.None().NewWriter(w) }

func (rawCodec) NewReader(r io.Reader) (io.ReadCloser, error) { return io.NopCloser(r), nil }

func (rawCodec) Ext() string { return ".raw" }

func TestWriterRoundTrip(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		codec recording.Codec
		file  string
	}{
		{"default", nil, "seg-000001.jsonl.zst"},
		{"zstd", recording.Zstd(), "seg-000001.jsonl.zst"},
		{"gzip", recording.Gzip(), "seg-000001.jsonl.gz"},
		{"none", recording.None(), "seg-000001.jsonl"},
		{"application codec", rawCodec{}, "seg-000001.jsonl.raw"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			clk := newClock()
			w := open(t, dir, recording.WithCodec(tt.codec), recording.WithClock(clk.Now))
			add(t, w, recording.Record{Kind: recording.KindOpen, Cols: 80, Rows: 24, Meta: map[string]string{"id": "demo"}})
			clk.Advance(time.Millisecond)
			add(t, w, out("hello\r\n\x1b[1mbold\x1b[0m\xff"))
			add(t, w, recording.Record{Kind: recording.KindSize, Cols: 100, Rows: 30})
			add(t, w, recording.Record{Kind: recording.KindMarker, Label: "chapter"})
			got := add(t, w, recording.Record{Kind: recording.KindClose, ExitCode: new(0), Reason: "exited"})
			if got.Seq != 5 || got.T != start.Add(time.Millisecond).UnixMicro() {
				t.Fatalf("Add returned seq %d t %d", got.Seq, got.T)
			}
			if err := w.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			names, err := recording.Segments(os.DirFS(dir))
			if err != nil || !slices.Equal(names, []string{tt.file}) {
				t.Fatalf("Segments = %v, %v; want [%s]", names, err, tt.file)
			}
			res := read(t, dir, 0, recording.WithCodec(tt.codec))
			if !slices.Equal(seqs(res.Records), []uint64{1, 2, 3, 4, 5}) || res.Gaps != 0 || res.Truncated || res.LastSeq != 5 {
				t.Fatalf("Read = seqs %v gaps %d truncated %v last %d", seqs(res.Records), res.Gaps, res.Truncated, res.LastSeq)
			}
			r := res.Records
			if r[0].Meta["id"] != "demo" || r[0].Cols != 80 || !r[0].Time().Equal(start) {
				t.Errorf("open record = %+v", r[0])
			}
			if string(r[1].Data) != "hello\r\n\x1b[1mbold\x1b[0m\xff" {
				t.Errorf("output = %q", r[1].Data)
			}
			if r[3].Label != "chapter" || r[4].ExitCode == nil || *r[4].ExitCode != 0 || r[4].Reason != "exited" {
				t.Errorf("marker, close = %+v, %+v", r[3], r[4])
			}
			after := read(t, dir, 3, recording.WithCodec(tt.codec))
			if !slices.Equal(seqs(after.Records), []uint64{4, 5}) || after.LastSeq != 5 {
				t.Errorf("Read after 3 = %v", seqs(after.Records))
			}
		})
	}
}

func TestOpenContinues(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir)
	add(t, w, out("a"))
	add(t, w, out("b"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	w = open(t, dir)
	if w.Seq() != 2 || w.Stored() != 2 || w.Closed() {
		t.Fatalf("reopened: seq %d stored %d closed %v", w.Seq(), w.Stored(), w.Closed())
	}
	if got := add(t, w, recording.Record{Kind: recording.KindClose, ExitCode: new(1)}); got.Seq != 3 {
		t.Fatalf("next seq = %d, want 3", got.Seq)
	}
	if !w.Closed() {
		t.Error("Closed after a close record = false")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	w = open(t, dir)
	if !w.Closed() || w.Seq() != 3 {
		t.Errorf("reopened after close: closed %v seq %d", w.Closed(), w.Seq())
	}
	names, _ := recording.Segments(os.DirFS(dir))
	if !slices.Equal(names, []string{"seg-000001.jsonl.zst", "seg-000002.jsonl.zst"}) {
		t.Errorf("segments = %v", names)
	}
	if res := read(t, dir, 0); !slices.Equal(seqs(res.Records), []uint64{1, 2, 3}) {
		t.Errorf("records = %v", seqs(res.Records))
	}
}

func TestOpenSkipsEmptyLastSegment(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir, recording.WithCodec(recording.None()))
	add(t, w, out("a"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// A segment created just before a crash, before its first frame.
	if err := os.WriteFile(filepath.Join(dir, "seg-000002.jsonl.zst"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w = open(t, dir)
	if got := add(t, w, out("b")); got.Seq != 2 {
		t.Errorf("seq = %d, want 2", got.Seq)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "seg-000003.jsonl.zst")); err != nil {
		t.Errorf("new segment: %v", err)
	}
	res := read(t, dir, 0)
	if !slices.Equal(seqs(res.Records), []uint64{1, 2}) || res.Truncated {
		t.Errorf("records = %v truncated %v", seqs(res.Records), res.Truncated)
	}
}

func TestWithResume(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir, recording.WithResume(100, 7))
	if w.Stored() != 100 || w.Seq() != 100 {
		t.Fatalf("stored %d seq %d, want 100", w.Stored(), w.Seq())
	}
	if got := add(t, w, out("x")); got.Seq != 101 {
		t.Fatalf("seq = %d", got.Seq)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if w.Stored() != 101 {
		t.Errorf("stored = %d", w.Stored())
	}
	if _, err := os.Stat(filepath.Join(dir, "seg-000008.jsonl.zst")); err != nil {
		t.Errorf("segment: %v", err)
	}
}

func TestSegmentRotation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		opt     recording.Option
		advance time.Duration
		want    int
	}{
		{"by size", recording.WithSegmentLimits(1, 0), 0, 3},
		{"by age", recording.WithSegmentLimits(0, time.Minute), 2 * time.Minute, 3},
		{"within limits", recording.WithSegmentLimits(1<<20, time.Hour), time.Minute, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			clk := newClock()
			w := open(t, dir, tt.opt, recording.WithClock(clk.Now))
			for range 3 {
				add(t, w, out("data"))
				if err := w.Flush(); err != nil {
					t.Fatal(err)
				}
				clk.Advance(tt.advance)
			}
			names, _ := recording.Segments(os.DirFS(dir))
			if len(names) != tt.want {
				t.Errorf("segments = %v, want %d", names, tt.want)
			}
			if res := read(t, dir, 0); !slices.Equal(seqs(res.Records), []uint64{1, 2, 3}) || res.Gaps != 0 {
				t.Errorf("records = %v gaps %d", seqs(res.Records), res.Gaps)
			}
		})
	}
}

func TestFlushOnSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir)
	add(t, w, out(string(bytes.Repeat([]byte("x"), recording.FlushBytes))))
	if w.Stored() != 1 {
		t.Errorf("stored = %d after a large record, want 1", w.Stored())
	}
}

func TestQuota(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir, recording.WithCodec(recording.None()), recording.WithMaxBytes(200))
	data := string(bytes.Repeat([]byte("x"), 100))
	add(t, w, out(data))
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.Truncation(); ok {
		t.Fatal("Truncation before the quota was reached")
	}
	add(t, w, out(data))
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	tr, ok := w.Truncation()
	if !ok || tr.Kind != recording.KindTrunc || tr.Why != "quota" || tr.Seq != 3 {
		t.Fatalf("Truncation = %+v, %v", tr, ok)
	}
	if _, ok := w.Truncation(); ok {
		t.Error("Truncation returned the record twice")
	}
	if got := add(t, w, out("dropped")); got.Seq != 0 {
		t.Errorf("Add after the quota numbered the record: %d", got.Seq)
	}
	if ok, err := w.Append(recording.Record{Seq: 50, Kind: recording.KindOutput}); ok || err != nil {
		t.Errorf("Append after the quota = %v, %v", ok, err)
	}
	if got := add(t, w, recording.Record{Kind: recording.KindClose}); got.Seq != 4 {
		t.Errorf("close seq = %d, want 4", got.Seq)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	res := read(t, dir, 0)
	if !slices.Equal(kinds(res.Records), []recording.Kind{recording.KindOutput, recording.KindTrunc, recording.KindClose}) || res.Gaps != 0 {
		t.Errorf("records = %v %v gaps %d", seqs(res.Records), kinds(res.Records), res.Gaps)
	}

	// A writer reopened on a truncated recording stays stopped.
	dir2 := t.TempDir()
	w2 := open(t, dir2, recording.WithCodec(recording.None()), recording.WithMaxBytes(10))
	add(t, w2, out(data))
	_ = w2.Close()
	w2 = open(t, dir2, recording.WithCodec(recording.None()), recording.WithMaxBytes(10))
	if got := add(t, w2, out("more")); got.Seq != 0 {
		t.Errorf("reopened truncated recording numbered a record: %d", got.Seq)
	}
}

func TestAppend(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir)
	steps := []struct {
		seq  uint64
		want bool
	}{{1, true}, {2, true}, {2, false}, {1, false}, {5, true}, {6, true}}
	for _, s := range steps {
		ok, err := w.Append(recording.Record{Seq: s.seq, T: int64(s.seq), Kind: recording.KindOutput, Data: []byte("x")})
		if err != nil || ok != s.want {
			t.Fatalf("Append(%d) = %v, %v; want %v", s.seq, ok, err, s.want)
		}
	}
	if w.Stored() != 0 || w.Seq() != 6 {
		t.Errorf("before flush: stored %d seq %d", w.Stored(), w.Seq())
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if w.Stored() != 6 {
		t.Errorf("stored = %d, want 6", w.Stored())
	}
	res := read(t, dir, 0)
	if !slices.Equal(seqs(res.Records), []uint64{1, 2, 5, 6}) || res.Gaps != 1 || res.Records[0].T != 1 {
		t.Errorf("records = %v gaps %d", seqs(res.Records), res.Gaps)
	}
}

func TestSkipTo(t *testing.T) {
	t.Parallel()
	w := open(t, t.TempDir())
	add(t, w, out("a"))
	w.SkipTo(10)
	w.SkipTo(5)
	if got := add(t, w, out("b")); got.Seq != 11 {
		t.Errorf("seq after SkipTo(10) = %d, want 11", got.Seq)
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()
	if _, err := recording.Open(""); !errors.Is(err, recording.ErrInvalid) {
		t.Errorf("Open(\"\") = %v", err)
	}
	if _, err := recording.Open(t.TempDir(), recording.WithCodec(badCodec{})); !errors.Is(err, recording.ErrInvalid) {
		t.Errorf("Open with a bad suffix = %v", err)
	}
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := recording.Open(filepath.Join(notDir, "rec")); err == nil {
		t.Error("Open below a file succeeded")
	}

	w := open(t, t.TempDir())
	if _, err := w.Add(recording.Record{}); !errors.Is(err, recording.ErrInvalid) {
		t.Errorf("Add without kind = %v", err)
	}
	if _, err := w.Append(recording.Record{Kind: recording.KindOutput}); !errors.Is(err, recording.ErrInvalid) {
		t.Errorf("Append without seq = %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}
	if _, err := w.Add(out("x")); !errors.Is(err, recording.ErrClosed) {
		t.Errorf("Add after Close = %v", err)
	}
	if _, err := w.Append(recording.Record{Seq: 1, Kind: recording.KindOutput}); !errors.Is(err, recording.ErrClosed) {
		t.Errorf("Append after Close = %v", err)
	}
	if err := w.Flush(); !errors.Is(err, recording.ErrClosed) {
		t.Errorf("Flush after Close = %v", err)
	}

	fsys := fstest.MapFS{"seg-000001.jsonl.lz4": {Data: []byte("x")}}
	if _, err := recording.Read(fsys, 0); !errors.Is(err, recording.ErrNoCodec) {
		t.Errorf("Read of an unknown codec = %v", err)
	}
	unknown := t.TempDir()
	if err := os.WriteFile(filepath.Join(unknown, "seg-000001.jsonl.lz4"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := recording.Open(unknown); !errors.Is(err, recording.ErrNoCodec) {
		t.Errorf("Open on an unknown codec = %v", err)
	}
	if _, err := recording.Read(os.DirFS(filepath.Join(t.TempDir(), "missing")), 0); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Read of a missing directory = %v", err)
	}
	if _, err := recording.Tail(fsys, 0); !errors.Is(err, recording.ErrNoCodec) {
		t.Errorf("Tail of an unknown codec = %v", err)
	}
	stop := errors.New("stop")
	good := fstest.MapFS{"seg-000001.jsonl": {Data: []byte("{\"seq\":1,\"t\":0,\"k\":\"o\"}\n{\"seq\":2,\"t\":0,\"k\":\"o\"}\n")}}
	calls := 0
	if _, err := recording.Scan(good, 0, func(recording.Record) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
		t.Errorf("Scan with a failing fn = %v after %d calls", err, calls)
	}
}

type badCodec struct{ rawCodec }

func (badCodec) Ext() string { return "gz" }

func TestSegmentIndex(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		n    int
		ext  string
		ok   bool
	}{
		{"seg-000001.jsonl.gz", 1, ".gz", true},
		{"seg-000042.jsonl", 42, "", true},
		{"seg-1234567.jsonl.zst", 1234567, ".zst", true},
		{"seg-000000.jsonl", 0, "", false},
		{"seg-00001.jsonl", 0, "", false},
		{"seg-00000a.jsonl", 0, "", false},
		{"seg-000001.json", 0, "", false},
		{"seg-000001.jsonl.", 0, "", false},
		{"seg-000001.jsonl.g-z", 0, "", false},
		{"seg-000001.jsonlgz", 0, "", false},
		{"seg-0000000001.jsonl", 0, "", false},
		{"other.txt", 0, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			n, ext, ok := recording.SegmentIndex(tt.name)
			if n != tt.n || ext != tt.ext || ok != tt.ok {
				t.Errorf("SegmentIndex(%q) = %d, %q, %v", tt.name, n, ext, ok)
			}
		})
	}
}

func TestSegmentsOrder(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"seg-1000000.jsonl":    {},
		"seg-000002.jsonl.gz":  {},
		"seg-000010.jsonl":     {},
		"notes.txt":            {},
		"seg-000003.jsonl/x":   {},
		"seg-000001.jsonl.zst": {},
	}
	names, err := recording.Segments(fsys)
	want := []string{"seg-000001.jsonl.zst", "seg-000002.jsonl.gz", "seg-000010.jsonl", "seg-1000000.jsonl"}
	if err != nil || !slices.Equal(names, want) {
		t.Errorf("Segments = %v, %v; want %v", names, err, want)
	}
}

func TestAppendQuotaKeepsSenderSeq(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir, recording.WithCodec(recording.None()), recording.WithMaxBytes(300))
	for seq := uint64(1); seq <= 10; seq++ {
		if _, err := w.Append(recording.Record{Seq: seq, T: int64(seq), Kind: recording.KindOutput, Data: []byte("0123456789")}); err != nil {
			t.Fatal(err)
		}
		if seq == 3 {
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	tr, ok := w.Truncation()
	if !ok || tr.Seq != 10 {
		t.Fatalf("Truncation = %+v, %v; want seq 10, the last record dropped", tr, ok)
	}
	if w.Stored() != 10 {
		t.Errorf("stored = %d, want 10 (the dropped records are settled)", w.Stored())
	}
	// A reopened Writer keeps what was acknowledged and recognizes re-sent records.
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	w = open(t, dir, recording.WithCodec(recording.None()), recording.WithMaxBytes(300))
	if w.Stored() != 10 || w.Seq() != 10 {
		t.Fatalf("reopened: stored %d seq %d, want 10", w.Stored(), w.Seq())
	}
	for seq := uint64(5); seq <= 10; seq++ {
		if ok, err := w.Append(recording.Record{Seq: seq, Kind: recording.KindOutput}); ok || err != nil {
			t.Fatalf("re-sent %d = %v, %v; want duplicate", seq, ok, err)
		}
	}
	// The sender's close record keeps its number and is stored.
	if ok, err := w.Append(recording.Record{Seq: 11, T: 11, Kind: recording.KindClose}); !ok || err != nil {
		t.Fatalf("Append(close 11) = %v, %v", ok, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	res := read(t, dir, 0)
	if !slices.Equal(seqs(res.Records), []uint64{1, 2, 3, 10, 11}) ||
		!slices.Equal(kinds(res.Records)[3:], []recording.Kind{recording.KindTrunc, recording.KindClose}) {
		t.Errorf("records = %v %v", seqs(res.Records), kinds(res.Records))
	}
	w2 := open(t, dir, recording.WithCodec(recording.None()), recording.WithMaxBytes(300))
	if !w2.Closed() || w2.Stored() != 11 {
		t.Errorf("reopened: closed %v stored %d", w2.Closed(), w2.Stored())
	}
}
