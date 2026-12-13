package recording

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"
)

const segPrefix = "seg-"

// DefaultSegmentSuffix is the segment suffix the [Writer] uses unless
// [WithSegmentSuffix] changes it: segments are named
// "seg-NNNNNN.jsonl" followed by the codec suffix.
const DefaultSegmentSuffix = ".jsonl"

// legacySegmentSuffix is the suffix of recordings written by go-spaceman
// ("seg-NNNNNN.smrec.zst"); readers always accept it.
const legacySegmentSuffix = ".smrec"

// segmentName returns the file name of segment n with segment suffix
// infix, in the codec with suffix ext.
func segmentName(n int, infix, ext string) string {
	return fmt.Sprintf("%s%06d%s%s", segPrefix, n, infix, ext)
}

// SegmentIndex parses a segment file name, "seg-NNNNNN" followed by
// ".jsonl" or ".smrec" and a codec suffix, and returns its number (from 1)
// and the codec suffix. ok is false for any other name. Readers given
// [WithSegmentSuffix] accept that suffix as well; SegmentIndex knows only
// the two built-in ones.
func SegmentIndex(name string) (n int, ext string, ok bool) {
	return parseSegment(name, []string{DefaultSegmentSuffix, legacySegmentSuffix})
}

// parseSegment is [SegmentIndex] for the segment suffixes in infixes.
func parseSegment(name string, infixes []string) (n int, ext string, ok bool) {
	rest, found := strings.CutPrefix(name, segPrefix)
	if !found {
		return 0, "", false
	}
	i := strings.IndexByte(rest, '.')
	if i < 6 || i > 9 {
		return 0, "", false
	}
	for _, c := range rest[:i] {
		if c < '0' || c > '9' {
			return 0, "", false
		}
	}
	n, err := strconv.Atoi(rest[:i])
	if err != nil || n < 1 {
		return 0, "", false
	}
	for _, infix := range infixes {
		if e, has := strings.CutPrefix(rest[i:], infix); has && validExt(e) {
			return n, e, true
		}
	}
	return 0, "", false
}

// Segments returns the segment file names in the root of fsys, in
// recording order (by number), whatever their codec or whether they end in
// ".jsonl" or ".smrec" (a directory may mix both). Files that are not
// segments are ignored. Errors from reading the directory are returned
// wrapped. Segments knows only the two built-in segment suffixes; [Scan],
// [Read] and [Tail] also accept one given with [WithSegmentSuffix].
func Segments(fsys fs.FS) ([]string, error) {
	return segments(fsys, []string{DefaultSegmentSuffix, legacySegmentSuffix})
}

func segments(fsys fs.FS, infixes []string) ([]string, error) {
	ents, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("recording: list segments: %w", err)
	}
	type seg struct {
		n    int
		name string
	}
	var segs []seg
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		if n, _, ok := parseSegment(e.Name(), infixes); ok {
			segs = append(segs, seg{n, e.Name()})
		}
	}
	slices.SortFunc(segs, func(a, b seg) int {
		return cmp.Or(cmp.Compare(a.n, b.n), strings.Compare(a.name, b.name))
	})
	out := make([]string, len(segs))
	for i, s := range segs {
		out[i] = s.name
	}
	return out, nil
}

// Result describes a recording a reader went through.
type Result struct {
	// Records are the records with a sequence number above the one asked
	// for, in order. [Scan] leaves it nil.
	Records []Record
	// Truncated is set when a segment ends in an incomplete frame or holds
	// a line that does not decode (a writer interrupted mid-flush, or one
	// still writing). Everything before it is returned.
	Truncated bool
	// Gaps counts jumps in sequence numbers (except the jump to a KindTrunc
	// record, which the record explains) and KindGap records over the
	// whole recording, including records at or below the one asked for.
	Gaps int
	// LastSeq is the sequence number of the last record read.
	LastSeq uint64
}

// Scan reads the recording in the root of fsys (for a directory,
// os.DirFS(dir)) and calls fn with each record whose sequence number is
// above after, one at a time, so the recording is never held in memory.
// An error from fn stops the scan and is returned as is. Damaged or
// incomplete frames end their segment and set Result.Truncated; they are
// not errors. Scan returns an error wrapping [ErrNoCodec] for a segment of
// an unknown codec (pass it with [WithCodec]) and wrapped errors from the
// file system.
//
// Records reach the disk when the writer flushes: flush the [Writer] first
// to see everything it was given.
func Scan(fsys fs.FS, after uint64, fn func(Record) error, opts ...Option) (Result, error) {
	cfg := newConfig(opts)
	names, err := segments(fsys, cfg.infixes())
	if err != nil {
		return Result{}, err
	}
	return scanSegments(fsOpener(fsys), names, cfg, after, fn)
}

// Opener opens the segment with the given file name, for the readers that
// take names instead of a file system ([ScanSegments], [ReadSegments],
// [TailSegments]): for example a download of an object
// whose key ends in that name. The reader is closed after use.
type Opener func(name string) (io.ReadCloser, error)

func fsOpener(fsys fs.FS) Opener {
	return func(name string) (io.ReadCloser, error) { return fsys.Open(name) }
}

// ScanSegments is [Scan] over the named segments, opened with open, for
// segments that do not live in a directory (an object store, say). names
// are segment file names ("seg-000001.smrec.zst"), read in the order given:
// pass them in recording order, for example sorted by [SegmentIndex].
// Anything the codec of a name needs follows [Scan]. ScanSegments returns
// an error wrapping [ErrInvalid] for a name that is not a segment name,
// [ErrNoCodec] for an unknown codec, and wrapped errors from open. A nil
// open is [ErrInvalid].
func ScanSegments(names []string, open Opener, after uint64, fn func(Record) error, opts ...Option) (Result, error) {
	if open == nil {
		return Result{}, fmt.Errorf("%w: nil opener", ErrInvalid)
	}
	return scanSegments(open, names, newConfig(opts), after, fn)
}

// ReadSegments is [ScanSegments] collecting the records into
// Result.Records.
func ReadSegments(names []string, open Opener, after uint64, opts ...Option) (Result, error) {
	var recs []Record
	res, err := ScanSegments(names, open, after, func(r Record) error {
		recs = append(recs, r)
		return nil
	}, opts...)
	res.Records = recs
	return res, err
}

// LastSeq returns the sequence number of the last record in one segment
// read from r, decoded with the codec given by [WithCodec] (default
// [Zstd]), so a receiver can learn where a segment ends without a
// directory. It decodes the whole segment, as no index exists, and holds
// one record at a time. found is false for a segment without records
// (an empty or undecodable one). torn is set as in [Result.Truncated]; seq
// is then the last record before the damage. r is read to the end but not
// closed. For a
// local directory, [Open] followed by [Writer.Seq] gives the same number
// for the whole recording without a separate call.
func LastSeq(r io.Reader, opts ...Option) (seq uint64, found, torn bool) {
	cfg := newConfig(opts)
	torn = readSegment(r, cfg.codec, func(rec Record) bool {
		seq, found = rec.Seq, true
		return true
	})
	return seq, found, torn
}

// Read is [Scan] collecting the records into Result.Records.
func Read(fsys fs.FS, after uint64, opts ...Option) (Result, error) {
	var recs []Record
	res, err := Scan(fsys, after, func(r Record) error {
		recs = append(recs, r)
		return nil
	}, opts...)
	res.Records = recs
	return res, err
}

func scanSegments(open Opener, names []string, cfg config, after uint64, fn func(Record) error) (Result, error) {
	var res Result
	codecs, infixes := cfg.codecs(), cfg.infixes()
	for _, name := range names {
		var ferr error
		torn, err := scanSegment(open, name, codecs, infixes, func(r Record) bool {
			// A trunc record explains the jump to it (a receiver quota
			// numbers it with the highest dropped seq), so it is not a gap.
			if res.LastSeq != 0 && r.Seq != res.LastSeq+1 && r.Kind != KindTrunc {
				res.Gaps++
			}
			res.LastSeq = r.Seq
			if r.Kind == KindGap {
				res.Gaps++
			}
			if r.Seq > after {
				ferr = fn(r)
			}
			return ferr == nil
		})
		if ferr != nil {
			return res, ferr
		}
		if err != nil {
			return res, err
		}
		res.Truncated = res.Truncated || torn
	}
	return res, nil
}

// scanSegment opens and decodes one named segment.
func scanSegment(open Opener, name string, codecs map[string]Codec, infixes []string, emit func(Record) bool) (bool, error) {
	_, ext, ok := parseSegment(name, infixes)
	if !ok {
		return false, fmt.Errorf("%w: not a segment name: %q", ErrInvalid, name)
	}
	c, ok := codecs[ext]
	if !ok {
		return false, fmt.Errorf("%w: %s", ErrNoCodec, name)
	}
	f, err := open(name)
	if err != nil {
		return false, fmt.Errorf("recording: open segment: %w", err)
	}
	torn := readSegment(f, c, emit)
	_ = f.Close() // read-only: nothing to lose
	return torn, nil
}

// readSegment decodes one segment, calling emit with each record until it
// returns false. It reports whether the segment ends torn: in an incomplete
// or damaged frame, or with a line that does not decode.
func readSegment(r io.Reader, c Codec, emit func(Record) bool) (torn bool) {
	dec, err := c.NewReader(r)
	if err != nil {
		// An empty file is a segment created just before a crash; anything
		// else is a damaged first frame, of which nothing decodes.
		return !errors.Is(err, io.EOF)
	}
	defer func() { _ = dec.Close() }()
	br := bufio.NewReaderSize(dec, 64<<10)
	for {
		line, err := readLine(br)
		if errors.Is(err, errLineTooLong) {
			// Not a record this package wrote; stop instead of buffering
			// what a damaged or hostile segment decompresses to.
			return true
		}
		if len(line) > 0 && line[len(line)-1] == '\n' {
			if rec, ok := decodeLine(line); ok {
				if !emit(rec) {
					return torn
				}
			} else {
				torn = true
			}
		} else if len(line) > 0 {
			torn = true
		}
		if errors.Is(err, io.EOF) {
			return torn
		}
		if err != nil {
			// A torn last frame (a crash mid-write) or a damaged tail: keep
			// what decoded before it.
			return true
		}
	}
}

// maxLineBytes is the longest record line readSegment accepts, including
// its newline. A flush is about FlushBytes, and one record holds at most one
// Add or Append call's data in base64, far below this.
const maxLineBytes = 32 << 20

var errLineTooLong = errors.New("recording: line too long")

// readLine returns the next line with its newline, like ReadBytes('\n'),
// but fails with errLineTooLong instead of buffering more than maxLineBytes.
func readLine(br *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := br.ReadSlice('\n')
		if len(line)+len(part) > maxLineBytes {
			return nil, errLineTooLong
		}
		if err == nil || !errors.Is(err, bufio.ErrBufferFull) {
			if line == nil {
				return part, err //nolint:wrapcheck // io.EOF must reach the caller as is; part is valid until the next read and decoded at once
			}
			return append(line, part...), err
		}
		line = append(line, part...)
	}
}

// lastRecord returns the last record of the named segments, decoding them
// from the end until one holds a record. Each segment is passed to before
// first. truncated is set when that segment also holds a trunc record, so
// that a close record after it still reads as the end of a stopped
// recording.
func lastRecord(open Opener, names []string, codecs map[string]Codec, infixes []string, before func(name string) error) (last Record, truncated, found bool, err error) {
	for _, name := range slices.Backward(names) {
		if err := before(name); err != nil {
			return Record{}, false, false, err
		}
		truncated = false
		if _, err := scanSegment(open, name, codecs, infixes, func(r Record) bool {
			last, found = r, true
			truncated = truncated || r.Kind == KindTrunc
			return true
		}); err != nil {
			return Record{}, false, false, err
		}
		if found {
			return last, truncated, true, nil
		}
	}
	return Record{}, false, false, nil
}
