package recording_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/term/recording"
)

// writeDir records n output records into dir with opts and returns the
// names of the segments afterwards.
func writeDir(t *testing.T, dir string, n int, opts ...recording.Option) []string {
	t.Helper()
	w := open(t, dir, append([]recording.Option{recording.WithClock(newClock().Now)}, opts...)...)
	for i := range n {
		add(t, w, out(fmt.Sprintf("line %d", i)))
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	names, err := recording.Segments(os.DirFS(dir))
	if err != nil {
		t.Fatalf("Segments: %v", err)
	}
	return names
}

func TestSegmentSuffix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []recording.Option
		want string
	}{
		{"default", nil, "seg-000001.jsonl.zst"},
		{"smrec", []recording.Option{recording.WithSegmentSuffix(".smrec")}, "seg-000001.smrec.zst"},
		{"smrec gzip", []recording.Option{recording.WithSegmentSuffix(".smrec"), recording.WithCodec(recording.Gzip())}, "seg-000001.smrec.gz"},
		{"custom suffix", []recording.Option{recording.WithSegmentSuffix(".rec2")}, "seg-000001.rec2.zst"},
		{"empty ignored", []recording.Option{recording.WithSegmentSuffix("")}, "seg-000001.jsonl.zst"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeDir(t, dir, 3, tt.opts...)
			ents, err := os.ReadDir(dir)
			if err != nil || len(ents) != 1 || ents[0].Name() != tt.want {
				t.Fatalf("files = %v, %v; want %s", ents, err, tt.want)
			}
			res, err := recording.Read(os.DirFS(dir), 0, append(tt.opts, recording.WithCodec(recording.Gzip()))...)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			if got := seqs(res.Records); !slices.Equal(got, []uint64{1, 2, 3}) {
				t.Fatalf("seqs = %v", got)
			}
		})
	}
}

func TestSegmentSuffixInvalid(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"smrec", ".", ".a/b", ".sm rec"} {
		t.Run(s, func(t *testing.T) {
			t.Parallel()
			_, err := recording.Open(t.TempDir(), recording.WithSegmentSuffix(s))
			if !errors.Is(err, recording.ErrInvalid) {
				t.Fatalf("Open err = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestSegmentIndexSuffixes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		wantN   int
		wantExt string
		wantOK  bool
	}{
		{"seg-000001.jsonl.zst", 1, ".zst", true},
		{"seg-000002.smrec.zst", 2, ".zst", true},
		{"seg-000003.smrec", 3, "", true},
		{"seg-000004.smrec.gz", 4, ".gz", true},
		{"seg-000005.other.zst", 0, "", false},
		{"seg-000006.smrecx.zst", 0, "", false},
		{"seg-000000.smrec.zst", 0, "", false},
		{"seg-00x001.smrec.zst", 0, "", false},
		{"seg-000007", 0, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			n, ext, ok := recording.SegmentIndex(tt.name)
			if n != tt.wantN || ext != tt.wantExt || ok != tt.wantOK {
				t.Fatalf("SegmentIndex = %d %q %v, want %d %q %v", n, ext, ok, tt.wantN, tt.wantExt, tt.wantOK)
			}
		})
	}
}

// A directory that holds go-spaceman segments and this module's reads and
// continues as one recording.
func TestMixedDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// First writer: go-spaceman style; second: default; third: smrec again.
	writeDir(t, dir, 2, recording.WithSegmentSuffix(".smrec"))
	writeDir(t, dir, 2)
	names := writeDir(t, dir, 2, recording.WithSegmentSuffix(".smrec"))
	want := []string{"seg-000001.smrec.zst", "seg-000002.jsonl.zst", "seg-000003.smrec.zst"}
	if !slices.Equal(names, want) {
		t.Fatalf("segments = %v, want %v", names, want)
	}
	res := read(t, dir, 0)
	for i, r := range res.Records {
		if r.Seq != uint64(i+1) {
			t.Fatalf("seqs = %v, want consecutive from 1", seqs(res.Records))
		}
	}
	if len(res.Records) < 6 {
		t.Fatalf("got %d records, want at least 6", len(res.Records))
	}
	if res.Gaps != 0 || res.Truncated {
		t.Fatalf("gaps %d truncated %v", res.Gaps, res.Truncated)
	}
	tr, err := recording.Tail(os.DirFS(dir), 0)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	if tr.LastSeq != res.LastSeq {
		t.Fatalf("Tail LastSeq = %d, want %d", tr.LastSeq, res.LastSeq)
	}
}

func openerOf(fsys fs.FS) recording.Opener {
	return func(name string) (io.ReadCloser, error) { return fsys.Open(name) }
}

func memFS(t *testing.T, dir string) fstest.MapFS {
	t.Helper()
	m := fstest.MapFS{}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		m[e.Name()] = &fstest.MapFile{Data: b}
	}
	return m
}

func TestOpenerReaders(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir, recording.WithClock(newClock().Now), recording.WithSegmentSuffix(".smrec"), recording.WithSegmentLimits(1, 0))
	for i := range 3 {
		add(t, w, out(fmt.Sprintf("line %d", i)))
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	mem := memFS(t, dir)
	names, err := recording.Segments(mem)
	if err != nil || len(names) < 2 {
		t.Fatalf("Segments = %v, %v", names, err)
	}
	errBoom := errors.New("test: boom")
	tests := []struct {
		name    string
		names   []string
		open    recording.Opener
		after   uint64
		want    []uint64
		wantErr error
	}{
		{"all", names, openerOf(mem), 0, []uint64{1, 2, 3}, nil},
		{"after", names, openerOf(mem), 2, []uint64{3}, nil},
		{"no names", nil, openerOf(mem), 0, nil, nil},
		{"nil opener", names, nil, 0, nil, recording.ErrInvalid},
		{"not a segment", []string{"notes.txt"}, openerOf(mem), 0, nil, recording.ErrInvalid},
		{"unknown codec", []string{"seg-000001.smrec.xyz"}, openerOf(mem), 0, nil, recording.ErrNoCodec},
		{"open fails", names, func(string) (io.ReadCloser, error) { return nil, errBoom }, 0, nil, errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res, err := recording.ReadSegments(tt.names, tt.open, tt.after)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if got := seqs(res.Records); !slices.Equal(got, tt.want) && (len(got) != 0 || len(tt.want) != 0) {
				t.Fatalf("seqs = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("scan stops on callback error", func(t *testing.T) {
		t.Parallel()
		stop := errors.New("test: stop")
		_, err := recording.ScanSegments(names, openerOf(mem), 0, func(recording.Record) error { return stop })
		if !errors.Is(err, stop) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("tail", func(t *testing.T) {
		t.Parallel()
		tr, err := recording.TailSegments(names, openerOf(mem), 0)
		if err != nil {
			t.Fatal(err)
		}
		if tr.LastSeq != 3 || len(tr.Records) != 3 {
			t.Fatalf("tail = %+v", tr)
		}
		if _, err := recording.TailSegments(names, nil, 0); !errors.Is(err, recording.ErrInvalid) {
			t.Fatalf("nil opener err = %v", err)
		}
	})
	t.Run("custom suffix needs the option", func(t *testing.T) {
		t.Parallel()
		d := t.TempDir()
		writeDir(t, d, 2, recording.WithSegmentSuffix(".rec2"))
		m := memFS(t, d)
		var nm []string
		for k := range m {
			nm = append(nm, k)
		}
		if _, err := recording.ReadSegments(nm, openerOf(m), 0); !errors.Is(err, recording.ErrInvalid) {
			t.Fatalf("without option err = %v", err)
		}
		res, err := recording.ReadSegments(nm, openerOf(m), 0, recording.WithSegmentSuffix(".rec2"))
		if err != nil || len(res.Records) != 2 {
			t.Fatalf("with option: %v %v", res, err)
		}
	})
}

func TestLastSeq(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeDir(t, dir, 4, recording.WithSegmentSuffix(".smrec"))
	whole, err := os.ReadFile(filepath.Join(dir, "seg-000001.smrec.zst"))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		data      []byte
		opts      []recording.Option
		wantSeq   uint64
		wantFound bool
		wantTorn  bool
	}{
		{"segment", whole, nil, 4, true, false},
		{"empty", nil, nil, 0, false, false},
		{"torn frame", whole[:len(whole)-3], nil, 0, false, true},
		{"garbage", []byte("not zstd at all, really not"), nil, 0, false, true},
		{"wrong codec", whole, []recording.Option{recording.WithCodec(recording.None())}, 0, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			seq, found, torn := recording.LastSeq(bytes.NewReader(tt.data), tt.opts...)
			if seq != tt.wantSeq || found != tt.wantFound || torn != tt.wantTorn {
				t.Fatalf("LastSeq = %d %v %v, want %d %v %v", seq, found, torn, tt.wantSeq, tt.wantFound, tt.wantTorn)
			}
		})
	}
}
