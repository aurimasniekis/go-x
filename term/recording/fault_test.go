package recording_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/term/recording"
)

func TestDiskFailureAndRecovery(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fail func(d *disk)
	}{
		{"write fails mid-frame", func(d *disk) { d.failWrite = true }},
		{"sync fails", func(d *disk) { d.failSync = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			clk := newClock()
			d := &disk{}
			w := open(t, dir, recording.WithCodec(recording.None()), recording.WithCreate(d.create),
				recording.WithClock(clk.Now), recording.WithRetry(time.Second))
			add(t, w, out("one"))
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}

			d.set(tt.fail)
			add(t, w, out("two"))
			if err := w.Flush(); !errors.Is(err, errDiskFull) {
				t.Fatalf("Flush on a failing disk = %v", err)
			}
			if !errors.Is(w.Err(), errDiskFull) || w.Stored() != 1 {
				t.Fatalf("after failure: err %v stored %d", w.Err(), w.Stored())
			}
			// While the failure lasts, records are numbered and handed back.
			got, err := w.Add(out("three"))
			if !errors.Is(err, errDiskFull) || got.Seq != 3 || string(got.Data) != "three" {
				t.Fatalf("Add during failure = %+v, %v", got, err)
			}
			// The segment was cut back to its last sync: no torn tail.
			res := read(t, dir, 0)
			if !slices.Equal(seqs(res.Records), []uint64{1}) || res.Truncated {
				t.Fatalf("records during failure = %v truncated %v", seqs(res.Records), res.Truncated)
			}

			d.set(func(d *disk) { d.failWrite, d.failSync = false, false })
			clk.Advance(time.Second)
			if got := add(t, w, out("four")); got.Seq != 4 {
				t.Fatalf("seq after recovery = %d", got.Seq)
			}
			if err := w.Flush(); err != nil {
				t.Fatalf("Flush after recovery: %v", err)
			}
			if w.Err() != nil || w.Stored() != 1 {
				t.Errorf("after recovery: err %v stored %d (must stay below the hole)", w.Err(), w.Stored())
			}
			res = read(t, dir, 0)
			if !slices.Equal(seqs(res.Records), []uint64{1, 4}) || res.Gaps != 1 {
				t.Errorf("records after recovery = %v gaps %d", seqs(res.Records), res.Gaps)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			// A writer opened later takes what is on disk as stored.
			w2 := open(t, dir, recording.WithCodec(recording.None()))
			if w2.Stored() != 4 {
				t.Errorf("reopened stored = %d", w2.Stored())
			}
		})
	}
}

func TestCreateFailureBackoff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clk := newClock()
	d := &disk{failCreate: true}
	w := open(t, dir, recording.WithCreate(d.create), recording.WithClock(clk.Now), recording.WithRetry(time.Second))
	add(t, w, out("a"))
	if err := w.Flush(); !errors.Is(err, errDiskFull) {
		t.Fatalf("Flush = %v", err)
	}
	// First wait: 1s. The retry fails again, so the next wait doubles.
	clk.Advance(time.Second)
	add(t, w, out("b"))
	if err := w.Flush(); !errors.Is(err, errDiskFull) {
		t.Fatalf("second Flush = %v", err)
	}
	clk.Advance(time.Second)
	if _, err := w.Add(out("c")); !errors.Is(err, errDiskFull) {
		t.Fatalf("Add within the doubled wait = %v", err)
	}
	d.set(func(d *disk) { d.failCreate = false })
	clk.Advance(time.Second)
	add(t, w, out("d"))
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush after recovery: %v", err)
	}
	// No segment was left behind by the failures, so the first one is 1.
	if _, err := os.Stat(filepath.Join(dir, "seg-000001.jsonl.zst")); err != nil {
		t.Errorf("first segment: %v", err)
	}
	if res := read(t, dir, 0); !slices.Equal(seqs(res.Records), []uint64{4}) {
		t.Errorf("records = %v", seqs(res.Records))
	}
}

func TestFailureRemovesUnsyncedSegment(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := &disk{failSync: true}
	w := open(t, dir, recording.WithCreate(d.create))
	add(t, w, out("a"))
	if err := w.Flush(); !errors.Is(err, errDiskFull) {
		t.Fatalf("Flush = %v", err)
	}
	if err := w.DropUnsynced(); err != nil {
		t.Fatalf("DropUnsynced: %v", err)
	}
	names, _ := recording.Segments(os.DirFS(dir))
	if len(names) != 0 {
		t.Errorf("segments left = %v", names)
	}
	if err := w.Close(); !errors.Is(err, errDiskFull) {
		t.Errorf("Close during failure = %v", err)
	}
}

func TestAppendFailureIsFinal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clk := newClock()
	d := &disk{}
	w := open(t, dir, recording.WithCreate(d.create), recording.WithClock(clk.Now), recording.WithRetry(time.Second))
	for seq := range uint64(2) {
		if _, err := w.Append(recording.Record{Seq: seq + 1, Kind: recording.KindOutput}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	d.set(func(d *disk) { d.failWrite = true })
	if _, err := w.Append(recording.Record{Seq: 3, Kind: recording.KindOutput}); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); !errors.Is(err, errDiskFull) {
		t.Fatalf("Flush = %v", err)
	}
	d.set(func(d *disk) { d.failWrite = false })
	clk.Advance(time.Hour)
	if ok, err := w.Append(recording.Record{Seq: 4, Kind: recording.KindOutput}); ok || !errors.Is(err, errDiskFull) {
		t.Errorf("Append after a failure = %v, %v", ok, err)
	}
	// The receiver opens a new writer and acknowledges what is stored.
	if err := w.DropUnsynced(); err != nil {
		t.Fatal(err)
	}
	w2 := open(t, dir)
	if w2.Stored() != 2 {
		t.Errorf("new writer stored = %d, want 2", w2.Stored())
	}
}

func TestTornTail(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		codec recording.Codec
		file  string
		tear  func(b []byte) []byte
		want  []uint64
	}{
		{
			"gzip, last member cut short", recording.Gzip(), "seg-000001.jsonl.gz",
			func(b []byte) []byte { return b[:len(b)-12] },
			[]uint64{1, 2},
		},
		{
			"gzip, trailer cut", recording.Gzip(), "seg-000001.jsonl.gz",
			func(b []byte) []byte { return b[:len(b)-4] },
			[]uint64{1, 2, 3},
		},
		{
			"gzip, garbage appended", recording.Gzip(), "seg-000001.jsonl.gz",
			func(b []byte) []byte { return append(b, 0x1f, 0x8b, 0x08, 0, 1, 2) },
			[]uint64{1, 2, 3},
		},
		{
			"gzip, header damaged", recording.Gzip(), "seg-000001.jsonl.gz",
			func(b []byte) []byte { return append([]byte{0}, b[1:]...) }, nil,
		},
		{
			"none, half a line", recording.None(), "seg-000001.jsonl",
			func(b []byte) []byte { return append(b, `{"seq":4,"t":`...) },
			[]uint64{1, 2, 3},
		},
		{
			"none, a damaged line", recording.None(), "seg-000001.jsonl",
			func(b []byte) []byte { return append(b, "{not json}\n"...) },
			[]uint64{1, 2, 3},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			w := open(t, dir, recording.WithCodec(tt.codec))
			add(t, w, out("a"))
			add(t, w, out("b"))
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			add(t, w, out("c"))
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, tt.file)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, tt.tear(b), 0o600); err != nil {
				t.Fatal(err)
			}
			// Everything before the damage reads back (want is a prefix: a
			// codec may still return part of the damaged frame), and the
			// damage is reported.
			res := read(t, dir, 0)
			got := seqs(res.Records)
			if len(got) < len(tt.want) || !slices.Equal(got[:len(tt.want)], tt.want) || len(got) > 3 || !res.Truncated {
				t.Errorf("records = %v truncated %v; want %v... truncated", got, res.Truncated, tt.want)
			}
			// A writer continues after the last record that decodes.
			w2 := open(t, dir, recording.WithCodec(tt.codec))
			if w2.Seq() != res.LastSeq {
				t.Errorf("reopened seq = %d, want %d", w2.Seq(), res.LastSeq)
			}
		})
	}
}

func TestFlushClearsFailureAfterWait(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clk := newClock()
	d := &disk{failWrite: true}
	w := open(t, dir, recording.WithCreate(d.create), recording.WithClock(clk.Now), recording.WithRetry(time.Second))
	add(t, w, out("a"))
	if err := w.Flush(); !errors.Is(err, errDiskFull) {
		t.Fatalf("Flush = %v", err)
	}
	d.set(func(d *disk) { d.failWrite = false })
	if err := w.Flush(); !errors.Is(err, errDiskFull) {
		t.Errorf("Flush within the wait = %v", err)
	}
	clk.Advance(time.Second)
	// A quiet recorder flushing on a timer recovers without an Add.
	if err := w.Flush(); err != nil || w.Err() != nil {
		t.Errorf("Flush after the wait = %v, Err %v", err, w.Err())
	}
	add(t, w, out("b"))
	clk.Advance(time.Hour) // past any retry wait set later
	d.set(func(d *disk) { d.failSync = true })
	if err := w.Flush(); !errors.Is(err, errDiskFull) {
		t.Fatalf("Flush = %v", err)
	}
	d.set(func(d *disk) { d.failSync = false })
	clk.Advance(time.Hour)
	if err := w.Close(); err != nil {
		t.Errorf("Close after the wait = %v", err)
	}
}

// syncs records the syncs of a Writer and fails them on command.
type syncs struct {
	mu   sync.Mutex
	log  []string
	fail func(path string, dir bool) bool
}

func (s *syncs) sync(path string, dir bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := filepath.Base(path)
	if dir {
		name = "dir"
	}
	if s.fail != nil && s.fail(path, dir) {
		s.log = append(s.log, name+" failed")
		return errDiskFull
	}
	s.log = append(s.log, name)
	return nil
}

func (s *syncs) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.log
	s.log = nil
	return l
}

func (s *syncs) set(fail func(path string, dir bool) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = fail
}

func TestSyncs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := &syncs{}
	d := &disk{}
	clk := newClock()
	opts := []recording.Option{
		recording.WithCodec(recording.None()), recording.WithCreate(d.create), recording.WithClock(clk.Now),
		recording.WithRetry(time.Second), recording.WithSync(s.sync),
	}
	w := open(t, dir, opts...)
	if got := s.take(); !slices.Equal(got, []string{"dir"}) {
		t.Errorf("Open on an empty directory synced %v", got)
	}
	add(t, w, out("a"))
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	// The new segment's directory entry is synced before it is stored.
	if got := s.take(); !slices.Equal(got, []string{"dir"}) || w.Stored() != 1 {
		t.Errorf("first flush synced %v, stored %d", got, w.Stored())
	}

	// A segment that failed before its first sync is removed, durably.
	d.set(func(d *disk) { d.failSync = true })
	clk.Advance(recording.DefaultSegmentAge)
	add(t, w, out("b"))
	if err := w.Flush(); !errors.Is(err, errDiskFull) {
		t.Fatalf("Flush = %v", err)
	}
	if got := s.take(); !slices.Equal(got, []string{"dir", "dir"}) {
		t.Errorf("failed flush synced %v, want the create and the removal", got)
	}
	d.set(func(d *disk) { d.failSync = false })

	// A directory that does not sync stores nothing and leaves no segment.
	s.set(func(_ string, dir bool) bool { return dir })
	clk.Advance(time.Hour)
	add(t, w, out("c"))
	if err := w.Flush(); !errors.Is(err, errDiskFull) {
		t.Fatalf("Flush with a failing directory sync = %v", err)
	}
	if names, _ := recording.Segments(os.DirFS(dir)); len(names) != 1 || w.Stored() != 1 {
		t.Errorf("segments %v stored %d", names, w.Stored())
	}
	s.set(nil)
	clk.Advance(time.Hour)
	add(t, w, out("d"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	s.take()

	// Open syncs the directory and the segments it reads the last record
	// from, before it trusts them.
	if err := os.WriteFile(filepath.Join(dir, "seg-000009.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w2 := open(t, dir, opts...)
	if got := s.take(); !slices.Equal(got, []string{"dir", "seg-000009.jsonl", "seg-000002.jsonl"}) || w2.Stored() != 4 {
		t.Errorf("Open synced %v, stored %d", got, w2.Stored())
	}
	for _, failDir := range []bool{true, false} {
		s.set(func(_ string, dir bool) bool { return dir == failDir })
		if _, err := recording.Open(dir, opts...); !errors.Is(err, errDiskFull) {
			t.Errorf("Open with failing sync (dir %v) = %v", failDir, err)
		}
	}
}

func TestSyncNestedNewDirs(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dir := filepath.Join(base, "a", "b", "c")
	var got []string
	hook := func(path string, isDir bool) error {
		if isDir {
			got = append(got, path)
		}
		return nil
	}
	w := open(t, dir, recording.WithSync(hook))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	want := []string{base, filepath.Join(base, "a"), filepath.Join(base, "a", "b"), dir}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Errorf("directory syncs = %v, want a prefix %v", got, want)
	}
}

func TestDefaultSync(t *testing.T) {
	t.Parallel()
	// The default syncs work on a real directory.
	dir := t.TempDir()
	w := open(t, dir)
	add(t, w, out("a"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if w2 := open(t, dir); w2.Stored() != 1 {
		t.Errorf("stored = %d", w2.Stored())
	}
}
