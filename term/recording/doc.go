// Package recording records a terminal's raw output durably and cheaply,
// reads it back, gives a late viewer a tail it can draw, fans records out
// to live viewers without slowing the recorder, and exports asciicast
// files. It knows bytes, sizes and gaps, not the program being recorded.
//
// # Records and segments
//
// A recording is a directory of segment files, "seg-000001.jsonl.zst",
// "seg-000002.jsonl.zst", ... Each segment is a series of compressed frames,
// one per flush, and each frame holds JSON lines, one [Record] each:
//
//	{"seq":1,"t":1767225600000000,"k":"open","cols":120,"rows":40}
//	{"seq":2,"t":1767225600012000,"k":"o","d":"aGVsbG8NCg=="}
//	{"seq":3,"t":1767225601000000,"k":"size","cols":100,"rows":30}
//	{"seq":4,"t":1767225602000000,"k":"gap","why":"reattach"}
//	{"seq":5,"t":1767225603000000,"k":"close","exit_code":0,"reason":"exited"}
//
// Sequence numbers run from 1 without holes across segments and restarts;
// readers count a jump (except the one a trunc record explains), and every
// gap record, in Result.Gaps. Times are Unix
// microseconds. Output is stored exactly as written, as base64.
//
// The "jsonl" part of the name is the segment suffix: [WithSegmentSuffix]
// (".smrec") writes the names go-spaceman uses, and readers accept both,
// even mixed in one directory.
//
// The [Codec] decides the compression: [Zstd] by default, [Gzip], [None] for
// plain JSON lines, or one of the application's own with [WithCodec].
// Readers pick each segment's codec by its file name, so recordings in
// any of the built-in codecs open without registering anything. Zstd uses
// github.com/klauspost/compress, the module's only dependency.
//
// # Writing
//
// [Open] starts or continues a recording; [Writer.Add] numbers and buffers
// records, and [Writer.Flush] writes them as one frame and syncs it. A
// failing disk never blocks or fails the recorded program: Add keeps
// numbering records and returns them with the error, and the Writer tries
// again after a backoff. [Writer.Append] stores records another Writer
// numbered (a central copy fed by recorders) and [Writer.Stored] is what
// such a receiver acknowledges. [WithMaxBytes] sets a quota, after which a
// trunc record ends the recording. [WithClock] and [WithCreate] make all of
// this testable without sleeps or a real full disk.
//
// # Reading
//
// [Scan], [Read] and [Tail] read the recording in an fs.FS (os.DirFS for a
// directory, or the application's own for an object store). A crash
// mid-flush costs only that frame, reported as Result.Truncated. [Tail]
// returns only the end of a long recording within an output budget, plus
// the terminal size and the DEC private modes (alternate screen, cursor
// visibility, mouse and paste modes) in effect where it starts:
// [TailResult.Prelude] restores them on a fresh terminal so the tail draws
// correctly. [ModeTracker] is the parser behind it. [ScanSegments],
// [ReadSegments] and [TailSegments] do the same over segment names and an
// [Opener] (for an object store), and [LastSeq] finds where one segment ends.
//
// # Live viewers
//
// A [Hub] fans published records out to [Viewer] channels. A viewer that
// falls behind misses records and is marked lagged instead of slowing the
// recorder; it then catches up from storage. Transports (WebSocket, HTTP
// streaming) stay in the application.
//
// # Export
//
// [ExportAsciicast] writes records as an asciicast version 2 or 3 file
// for asciinema players.
//
// # Concurrency and zero values
//
// [Writer] and [Hub] are safe for concurrent use; the zero Hub is ready,
// and a Writer must come from [Open]. [ModeTracker] is ready as a zero value
// and is not safe for concurrent use. The read functions keep no state.
package recording
