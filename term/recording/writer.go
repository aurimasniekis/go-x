package recording

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"
)

// Writer appends records to a recording directory. It is safe for
// concurrent use, and it never waits for readers: readers open the segment
// files on their own, and live viewers get records through a [Hub].
//
// Records are buffered and reach the disk when the Writer flushes: on
// [Writer.Flush], on [Writer.Close], and on their own once [FlushBytes] are
// buffered. Each flush writes one compressed frame and syncs it, so a crash
// loses at most the records since the last flush, and readers report the
// torn frame as Result.Truncated instead of failing. The default segment
// files are created and removed with a sync of the directory, so a synced
// segment survives a power loss.
//
// The Writer holds its lock while it writes and syncs a frame, so a call
// can wait for one flush on a slow disk: Add or Append when its record
// fills the buffer, and any call while another goroutine's Flush runs. A
// recorder whose terminal read loop must never stall calls Add from a
// goroutine of its own, fed through a channel.
//
// A Writer serves two kinds of callers. A recorder numbers its own records
// with [Writer.Add]. A receiver stores records another Writer numbered,
// keeping their sequence numbers, with [Writer.Append], and acknowledges
// [Writer.Stored] to the sender. See the "Writing recordings" guide for
// failure handling on each side.
//
// A recording directory has one Writer at a time: two Writers number and
// interleave their records independently. A record's encoded line is at
// most 32 MiB (about 24 MiB of Data); Add and Append reject a larger one
// with [ErrInvalid]. Strings in a record (Label, Reason, Why, Meta) are
// stored as JSON, so invalid UTF-8 in them comes back as U+FFFD.
//
// A Writer must be created with [Open]; the zero value is not usable.
type Writer struct {
	mu  sync.Mutex
	dir string
	cfg config

	enc   io.WriteCloser // the codec's encoder, kept when it can be Reset
	frame bytes.Buffer
	buf   []byte

	f        File
	segIndex int
	segBytes int64
	segStart time.Time
	// synced is how much of the current segment is known to be on disk.
	synced int64
	// unsynced is a segment tail written after the last sync that a failure
	// could not cut off yet.
	unsynced *tailCut
	total    int64

	seq    uint64
	stored uint64
	// receiver is set once Append was used: the sender owns the numbers.
	receiver bool
	// lost is set once a failure lost records: stored stays below that hole.
	lost bool
	// stopped is set once the quota was reached.
	stopped bool
	// closed is whether the last record numbered or found is a close record.
	closed bool
	// done is set by Close.
	done bool

	err     error
	retryAt time.Time
	wait    time.Duration

	trunc    *Record
	truncOut bool

	// closeRec is the last close record in buf, closeFloor the number of
	// the last other record buffered before it (0 when none), and lastOther
	// the last record that is no close record: a quota hit keeps the close
	// record and drops the rest.
	closeRec   *Record
	closeFloor uint64
	lastOther  uint64
}

// maxSegSkip is how many existing segment numbers a rotation skips.
const maxSegSkip = 1000

// tailCut is a segment that must be cut back to size bytes (removed when
// size is 0).
type tailCut struct {
	path  string
	index int
	size  int64
}

// Open starts a recording in dir, or continues the one there: the Writer
// writes to a new segment after the existing ones and numbers records after
// the last one it finds, so a restarted recorder never overwrites or
// renumbers earlier records. dir is created with mode 0700 when missing.
//
// Open reads only the last segments that hold a record, and syncs them and
// the directory first: records a crashed process wrote but never synced
// are made durable before they count as stored. It returns an
// error wrapping [ErrInvalid] for an empty dir, a codec with an unusable
// suffix or an unusable [WithSegmentSuffix], [ErrNoCodec] for a segment it cannot read, and wrapped errors from
// the file system.
func Open(dir string, opts ...Option) (*Writer, error) {
	if dir == "" {
		return nil, fmt.Errorf("%w: empty directory", ErrInvalid)
	}
	cfg := newConfig(opts)
	for _, c := range append([]Codec{cfg.codec}, cfg.extra...) {
		if !validExt(c.Ext()) {
			return nil, fmt.Errorf("%w: codec suffix %q", ErrInvalid, c.Ext())
		}
	}
	if !validExt(cfg.infix) || cfg.infix == "" {
		return nil, fmt.Errorf("%w: segment suffix %q", ErrInvalid, cfg.infix)
	}
	// Directory levels that do not exist yet, deepest first.
	var created []string
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil || filepath.Dir(d) == d {
			break
		}
		created = append(created, d)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("recording: create directory: %w", err)
	}
	// Every new level's entry is made durable in its parent, top down.
	for _, d := range slices.Backward(created) {
		if err := cfg.sync(filepath.Dir(d), true); err != nil {
			return nil, fmt.Errorf("recording: sync parent directory: %w", err)
		}
	}
	w := &Writer{dir: dir, cfg: cfg, segIndex: cfg.resumeSeg, seq: cfg.resumeSeq, stored: cfg.resumeSeq}
	if err := cfg.sync(dir, true); err != nil {
		return nil, fmt.Errorf("recording: sync directory: %w", err)
	}
	fsys := os.DirFS(dir)
	names, err := segments(fsys, cfg.infixes())
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if fi, err := fs.Stat(fsys, name); err == nil {
			w.total += fi.Size()
		}
		if n, _, _ := parseSegment(name, cfg.infixes()); n > w.segIndex {
			w.segIndex = n
		}
	}
	last, truncated, ok, err := lastRecord(fsOpener(fsys), names, cfg.codecs(), cfg.infixes(), func(name string) error {
		if err := cfg.sync(filepath.Join(dir, name), false); err != nil {
			return fmt.Errorf("recording: sync segment: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if ok {
		w.seq = max(w.seq, last.Seq)
		w.stored = w.seq
		w.closed = last.Kind == KindClose
		w.stopped = last.Kind == KindTrunc || last.Kind == KindClose && truncated
	}
	return w, nil
}

// Add numbers r, stamps it with the clock when r.T is 0, buffers it, and
// returns it with its sequence number. Pass the returned record to live
// viewers ([Hub.Publish]) and to any remote copy.
//
// Add never fails on a failing disk. While the disk fails it still
// numbers and returns the record, with the write error: the record is not
// stored locally, and the Writer tries a new segment once its retry wait
// has passed (see [WithRetry]). Records numbered meanwhile are a hole in
// the local copy, so [Writer.Stored] stops below it.
//
// Add returns an error wrapping [ErrInvalid], without numbering r, when r
// is too large to read back (see [Writer]).
//
// After the quota is reached (see [WithMaxBytes]) Add drops every record
// but a close record, which survives even when it was buffered before the
// quota was hit, and returns a zero Record (Seq 0) and nil. Add returns
// an error wrapping [ErrInvalid] when r.Kind is empty, and [ErrClosed]
// after Close.
//
// Add can wait for a write and sync of one frame (see [Writer]). The
// Writer keeps r.Data until it flushes: do not modify it after Add.
func (w *Writer) Add(r Record) (Record, error) {
	if r.Kind == "" {
		return Record{}, fmt.Errorf("%w: record without a kind", ErrInvalid)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return Record{}, ErrClosed
	}
	now := w.cfg.now()
	w.retryLocked(now)
	if w.stopped && r.Kind != KindClose {
		return Record{}, nil
	}
	r.Seq = w.seq + 1
	if r.T == 0 {
		r.T = now.UnixMicro()
	}
	buf, err := w.encodeLineLocked(r)
	if err != nil {
		return Record{}, err // not numbered: the record can never be stored
	}
	w.seq = r.Seq
	w.closed = r.Kind == KindClose
	if w.err != nil {
		return r, w.err
	}
	w.commitLocked(r, buf)
	if len(w.buf) >= FlushBytes {
		return r, w.flushLocked(now)
	}
	return r, nil
}

// Append stores a record that already carries its sequence number, as a
// receiver of another Writer's records does. It reports whether r was
// buffered: records at or below the last sequence number are skipped, so
// shipping them again after a reconnect is harmless, and a jump is kept as
// is (readers count it as a gap).
//
// When the quota is reached under Append, the KindTrunc record takes the
// sequence number of the last record it drops (the highest the sender has
// used), so it never takes a number the sender may still use and a reopened
// Writer still reports everything acknowledged as stored: a close record sent
// later is stored.
//
// A write failure is final for Append (it never retries the disk): the
// records it lost exist only at the sender. Drop the Writer, call
// [Writer.DropUnsynced] until it succeeds, open a new Writer on the
// directory, and have the sender ship again everything above its Stored.
//
// Append returns an error wrapping [ErrInvalid] when r.Seq is 0, r.Kind
// is empty or r is too large to read back (see [Writer]), [ErrClosed] after Close, and the write failure while there is
// one.
func (w *Writer) Append(r Record) (bool, error) {
	if r.Seq == 0 || r.Kind == "" {
		return false, fmt.Errorf("%w: record without a sequence number or kind", ErrInvalid)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return false, ErrClosed
	}
	if w.err != nil {
		return false, w.err
	}
	if r.Seq <= w.seq || w.stopped && r.Kind != KindClose {
		return false, nil
	}
	buf, err := w.encodeLineLocked(r)
	if err != nil {
		return false, err
	}
	w.receiver = true
	w.commitLocked(r, buf)
	w.seq = r.Seq
	w.closed = r.Kind == KindClose
	if len(w.buf) >= FlushBytes {
		return true, w.flushLocked(w.cfg.now())
	}
	return true, nil
}

// encodeLineLocked returns the buffer with r's line appended, without
// buffering it yet. It rejects a record whose line is longer than readers
// accept ([maxLineBytes]): it would be acknowledged but unreadable, along
// with the rest of its segment.
func (w *Writer) encodeLineLocked(r Record) ([]byte, error) {
	n := len(w.buf)
	buf, err := appendLine(w.buf, r)
	if err != nil {
		return nil, fmt.Errorf("recording: encode record: %w", err)
	}
	if len(buf)-n > maxLineBytes {
		return nil, fmt.Errorf("%w: record of %d bytes encoded, the limit is %d (about %d bytes of Data)",
			ErrInvalid, len(buf)-n, maxLineBytes, maxLineBytes/4*3-1024)
	}
	return buf, nil
}

// commitLocked buffers r, whose line encodeLineLocked appended to buf, and
// remembers what a quota hit must keep.
func (w *Writer) commitLocked(r Record, buf []byte) {
	w.buf = buf
	if r.Kind == KindClose {
		rc := r
		w.closeRec, w.closeFloor = &rc, w.lastOther
		return
	}
	w.lastOther = r.Seq
}

// resetBufLocked empties the buffer and what a quota hit would keep of it.
func (w *Writer) resetBufLocked() {
	w.buf = w.buf[:0]
	w.closeRec, w.closeFloor, w.lastOther = nil, 0, 0
}

// Seq returns the last sequence number the Writer handed out or stored,
// whether or not it reached the disk.
func (w *Writer) Seq() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seq
}

// Stored returns N such that every record at or below N that this
// recording will ever hold is durably stored and contiguous: written and
// synced (or already on disk when the Writer was opened), with nothing
// missing below N except numbers the sender itself skipped. Unlike
// [Writer.Seq] it never counts buffered records, a failed flush or a
// record numbered while the disk failed. It is the value a receiver
// acknowledges; the sender may then forget every record at or below it.
func (w *Writer) Stored() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stored
}

// SkipTo moves the next sequence number above seq; it does nothing when
// the Writer is already there. A recorder whose local copy lost records a
// remote copy already holds continues above the remote's number instead of
// renumbering; readers count the jump as a gap.
func (w *Writer) SkipTo(seq uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if seq > w.seq {
		w.seq = seq
	}
}

// Closed reports whether the last record numbered, stored or found on disk
// is a close record: the program's end is recorded, and a recorder that
// starts again must not record it a second time.
func (w *Writer) Closed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

// Truncation returns, once, the KindTrunc record the Writer wrote when the
// quota was reached, so the caller can pass it on like the records Add
// returned. ok is false before that and on later calls.
func (w *Writer) Truncation() (Record, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.trunc == nil || w.truncOut {
		return Record{}, false
	}
	w.truncOut = true
	return *w.trunc, true
}

// Err returns the current write failure (a full disk, an I/O error), or
// nil while the disk works.
func (w *Writer) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

// Flush writes the buffered records as one frame and syncs the segment. It
// returns the write failure, wrapped, when the disk fails, the current
// failure while one lasts, and [ErrClosed] after Close. Like Add, it
// clears a failure once the retry wait has passed (the records lost to it
// stay lost), so a recorder that flushes on a timer recovers while its
// program is quiet.
func (w *Writer) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return ErrClosed
	}
	now := w.cfg.now()
	w.retryLocked(now)
	return w.flushLocked(now)
}

// Close flushes and closes the current segment. Later calls return nil;
// other methods then return [ErrClosed]. Close does not write a close
// record: add one first when the program ended.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return nil
	}
	w.done = true
	now := w.cfg.now()
	w.retryLocked(now)
	err := w.flushLocked(now)
	if w.f != nil {
		if cerr := w.f.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("recording: close segment: %w", cerr)
		}
		w.f = nil
	}
	return err
}

// DropUnsynced cuts off what a failure left on disk after the last
// successful sync; the failure itself tries this at once. It returns an
// error while that cannot be done, and a new Writer must not be opened on
// the directory until it succeeds: it would take the unsynced records for
// stored ones.
func (w *Writer) DropUnsynced() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dropUnsyncedLocked()
}

func (w *Writer) flushLocked(now time.Time) error {
	if len(w.buf) == 0 || w.err != nil {
		return w.err
	}
	if w.f == nil || w.segBytes >= w.cfg.segBytes || now.Sub(w.segStart) >= w.cfg.segAge {
		if err := w.rotateLocked(now); err != nil {
			return w.failLocked(now, fmt.Errorf("recording: new segment: %w", err))
		}
	}
	frame, err := w.encodeLocked(w.buf)
	if err != nil {
		return w.failLocked(now, err)
	}
	if w.cfg.maxBytes > 0 && !w.stopped && w.total+int64(len(frame)) > w.cfg.maxBytes {
		// Quota reached: drop the buffered records but a close record,
		// record the truncation before it and store nothing more but a
		// close record.
		w.stopped = true
		var line []byte
		switch {
		case w.closeRec == nil:
			seq := w.seq // a receiver: the highest dropped number, which the sender used
			if !w.receiver {
				w.seq++
				seq = w.seq
			}
			w.trunc = &Record{Seq: seq, T: now.UnixMicro(), Kind: KindTrunc, Why: "quota"}
			line, _ = appendLine(nil, *w.trunc)
		case w.closeFloor > 0:
			// The close record keeps its number, so the trunc record takes
			// that of the last record dropped before it.
			w.trunc = &Record{Seq: w.closeFloor, T: now.UnixMicro(), Kind: KindTrunc, Why: "quota"}
			line, _ = appendLine(nil, *w.trunc)
		}
		if w.closeRec != nil {
			line, _ = appendLine(line, *w.closeRec)
		}
		if frame, err = w.encodeLocked(line); err != nil {
			return w.failLocked(now, err)
		}
	}
	w.resetBufLocked()
	n, err := w.f.Write(frame)
	w.segBytes += int64(n)
	w.total += int64(n)
	if err != nil {
		return w.failLocked(now, fmt.Errorf("recording: write: %w", err))
	}
	if err := w.f.Sync(); err != nil {
		return w.failLocked(now, fmt.Errorf("recording: sync: %w", err))
	}
	w.synced = w.segBytes
	if !w.lost {
		w.stored = w.seq
	}
	w.wait = 0
	return nil
}

// encodeLocked encodes p as one frame of the codec. The result is valid
// until the next call.
func (w *Writer) encodeLocked(p []byte) ([]byte, error) {
	w.frame.Reset()
	if rs, ok := w.enc.(interface{ Reset(io.Writer) }); ok {
		rs.Reset(&w.frame)
	} else {
		w.enc = w.cfg.codec.NewWriter(&w.frame)
	}
	if _, err := w.enc.Write(p); err != nil {
		w.enc = nil
		return nil, fmt.Errorf("recording: encode: %w", err)
	}
	if err := w.enc.Close(); err != nil {
		w.enc = nil
		return nil, fmt.Errorf("recording: encode: %w", err)
	}
	return w.frame.Bytes(), nil
}

// failLocked records a write failure. The buffered records are lost
// locally (the caller has them), and the segment is closed and cut back to
// its last synced size, or removed when nothing of it was synced: a frame
// written after the last sync may still read back from the page cache
// although it never reached the disk, and a Writer opened later must not
// take it for stored.
func (w *Writer) failLocked(now time.Time, err error) error {
	w.err = err
	w.lost = true
	w.resetBufLocked()
	if w.f != nil {
		_ = w.f.Close()
		w.f = nil
		if w.segBytes > w.synced || w.synced == 0 {
			w.unsynced = &tailCut{path: w.segmentPath(w.segIndex), index: w.segIndex, size: w.synced}
			_ = w.dropUnsyncedLocked()
		}
	}
	if w.wait == 0 {
		w.wait = w.cfg.retry
	}
	w.retryAt = now.Add(w.wait)
	w.wait = min(2*w.wait, max(maxRetry, w.cfg.retry))
	return err
}

// retryLocked clears a write failure once its wait has passed: the next
// flush starts a new segment.
func (w *Writer) retryLocked(now time.Time) {
	if w.err != nil && !now.Before(w.retryAt) {
		_ = w.dropUnsyncedLocked()
		w.err = nil
	}
}

func (w *Writer) rotateLocked(now time.Time) error {
	if w.f != nil {
		err := w.f.Close()
		w.f = nil
		if err != nil {
			return err
		}
	}
	// Another Writer on the directory (which is not supported) may hold the
	// next numbers: skip the segments that exist instead of failing on the
	// same name for ever.
	first := w.segIndex
	var path string
	var f File
	for {
		w.segIndex++
		path = w.segmentPath(w.segIndex)
		var err error
		f, err = w.cfg.create(path)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) || w.segIndex-first >= maxSegSkip {
			w.segIndex = first
			return err
		}
	}
	if err := w.cfg.sync(w.dir, true); err != nil {
		// The new entry may not survive a power loss: give up the segment,
		// so that nothing is acknowledged from it.
		_ = f.Close()
		_ = os.Remove(path)
		w.segIndex = first
		return fmt.Errorf("sync directory: %w", err)
	}
	w.f, w.segBytes, w.synced, w.segStart = f, 0, 0, now
	return nil
}

func (w *Writer) segmentPath(n int) string {
	return filepath.Join(w.dir, segmentName(n, w.cfg.infix, w.cfg.codec.Ext()))
}

func (w *Writer) dropUnsyncedLocked() error {
	u := w.unsynced
	if u == nil {
		return nil
	}
	if u.size == 0 {
		// Nothing of the segment is synced: an empty or partial file is no
		// segment, and a disk that keeps failing must not leave one behind
		// per attempt.
		if err := os.Remove(u.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("recording: remove unsynced segment: %w", err)
		}
		if err := w.cfg.sync(w.dir, true); err != nil {
			return fmt.Errorf("recording: sync directory: %w", err)
		}
		if w.f == nil && u.index == w.segIndex {
			w.segIndex-- // the next segment takes its number
		}
	} else if err := os.Truncate(u.path, u.size); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("recording: cut unsynced tail: %w", err)
	} else if err == nil {
		if err := w.cfg.sync(u.path, false); err != nil {
			return fmt.Errorf("recording: sync cut segment: %w", err)
		}
	}
	w.unsynced = nil
	return nil
}

// syncPath syncs a file or directory to disk. Windows cannot sync a
// directory; its file system orders the entry with the file's own sync.
func syncPath(path string, dir bool) error {
	if dir && runtime.GOOS == "windows" {
		return nil
	}
	flag := os.O_RDONLY
	if !dir && runtime.GOOS == "windows" {
		flag = os.O_RDWR // FlushFileBuffers needs write access
	}
	f, err := os.OpenFile(path, flag, 0)
	if err != nil {
		return err //nolint:wrapcheck // callers wrap it with what was synced
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
