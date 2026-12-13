package recording_test

import (
	"errors"
	"io/fs"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/term/recording"
)

// start is the fake clock's start: 2026-01-01T00:00:00Z.
var start = time.Unix(1767225600, 0).UTC()

// clock is a fake clock that moves only when told to.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: start} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func open(t *testing.T, dir string, opts ...recording.Option) *recording.Writer {
	t.Helper()
	w, err := recording.Open(dir, opts...)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func add(t *testing.T, w *recording.Writer, r recording.Record) recording.Record {
	t.Helper()
	got, err := w.Add(r)
	if err != nil {
		t.Fatalf("Add(%v): %v", r.Kind, err)
	}
	return got
}

func read(t *testing.T, dir string, after uint64, opts ...recording.Option) recording.Result {
	t.Helper()
	res, err := recording.Read(os.DirFS(dir), after, opts...)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return res
}

func osDirFS(dir string) fs.FS { return os.DirFS(dir) }

func out(s string) recording.Record {
	return recording.Record{Kind: recording.KindOutput, Data: []byte(s)}
}

func seqs(recs []recording.Record) []uint64 {
	s := make([]uint64, len(recs))
	for i := range recs {
		s[i] = recs[i].Seq
	}
	return s
}

func kinds(recs []recording.Record) []recording.Kind {
	k := make([]recording.Kind, len(recs))
	for i := range recs {
		k[i] = recs[i].Kind
	}
	return k
}

var errDiskFull = errors.New("test: no space left on device")

// disk creates segment files that fail on command, like a full disk.
type disk struct {
	mu         sync.Mutex
	failCreate bool
	failWrite  bool // writes half of the data, then fails
	failSync   bool
}

func (d *disk) set(f func(d *disk)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f(d)
}

func (d *disk) create(path string) (recording.File, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failCreate {
		return nil, errDiskFull
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &diskFile{d: d, f: f}, nil
}

type diskFile struct {
	d *disk
	f *os.File
}

func (f *diskFile) Write(p []byte) (int, error) {
	f.d.mu.Lock()
	fail := f.d.failWrite
	f.d.mu.Unlock()
	if fail {
		n, _ := f.f.Write(p[:len(p)/2])
		return n, errDiskFull
	}
	return f.f.Write(p)
}

func (f *diskFile) Sync() error {
	f.d.mu.Lock()
	fail := f.d.failSync
	f.d.mu.Unlock()
	if fail {
		return errDiskFull
	}
	return f.f.Sync()
}

func (f *diskFile) Close() error { return f.f.Close() }
