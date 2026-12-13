package recording

import (
	"errors"
	"time"
)

// Kind says what a [Record] holds.
type Kind string

// Record kinds. The values are the "k" field of the JSON form and part of
// the stored format: they never change.
const (
	// KindOpen starts a recording: Cols and Rows give the terminal size, and
	// Meta may name what is recorded.
	KindOpen Kind = "open"
	// KindOutput is raw terminal output in Data, exactly as the program
	// wrote it: escape sequences, partial UTF-8 and all.
	KindOutput Kind = "o"
	// KindSize is a resize of the terminal to Cols by Rows.
	KindSize Kind = "size"
	// KindGap marks output that may be missing here (a reattach, a lost
	// connection); Why says why.
	KindGap Kind = "gap"
	// KindClose ends the recording: ExitCode is the program's exit status
	// when it has one, and Reason says how it ended.
	KindClose Kind = "close"
	// KindTrunc says the recording stopped early (Why is "quota" when the
	// [WithMaxBytes] limit was reached). Only a close record may follow.
	KindTrunc Kind = "trunc"
	// KindMarker is a named point in the recording (Label), for chapters or
	// bookmarks.
	KindMarker Kind = "marker"
	// KindSnap is reserved for keyframes (a drawn screen to start replay
	// from). Version 0 neither writes nor interprets it; readers pass it
	// through and [ExportAsciicast] skips it.
	KindSnap Kind = "snap"
)

// Record is one entry of a recording. Its JSON form is one line of a
// segment; Data marshals as base64, and empty fields are omitted:
//
//	{"seq":1,"t":1767225600000000,"k":"open","cols":120,"rows":40}
//	{"seq":2,"t":1767225600012000,"k":"o","d":"aGVsbG8NCg=="}
//	{"seq":3,"t":1767225601000000,"k":"close","exit_code":0,"reason":"exited"}
type Record struct {
	// Seq numbers records from 1, without holes unless a gap is recorded:
	// readers count a jump as a gap. [Writer.Add] assigns it.
	Seq uint64 `json:"seq"`
	// T is the time in Unix microseconds. [Writer.Add] sets it from the
	// clock when it is 0.
	T int64 `json:"t"`
	// Kind says which of the other fields are used.
	Kind Kind `json:"k"`
	// Data is the output of a KindOutput record.
	Data []byte `json:"d,omitempty"`
	// Cols and Rows are the terminal size of a KindOpen or KindSize record.
	Cols int `json:"cols,omitempty"`
	Rows int `json:"rows,omitempty"`
	// ExitCode is the exit status of a KindClose record; nil when the
	// program has none (it was killed, or the status is unknown).
	ExitCode *int `json:"exit_code,omitempty"`
	// Reason says how a KindClose record's program ended ("exited",
	// "killed", ...).
	Reason string `json:"reason,omitempty"`
	// Why says why output is missing (KindGap) or the recording stopped
	// early (KindTrunc).
	Why string `json:"why,omitempty"`
	// Label names a KindMarker record.
	Label string `json:"label,omitempty"`
	// Meta holds caller-defined string attributes, such as the ID of what
	// was recorded on the open record. The package never reads it.
	Meta map[string]string `json:"meta,omitempty"`
}

// Time returns T as a time.Time.
func (r Record) Time() time.Time { return time.UnixMicro(r.T) }

// Errors returned by this package. Branch on them with errors.Is.
var (
	// ErrInvalid is returned for an argument the package cannot use: an
	// empty directory, a record without a kind or with sequence 0 given to
	// [Writer.Append], a codec with an unusable extension or an asciicast
	// version other than 2 or 3.
	ErrInvalid = errors.New("recording: invalid argument")
	// ErrClosed is returned by [Writer] methods called after [Writer.Close].
	ErrClosed = errors.New("recording: writer closed")
	// ErrNoCodec is returned by readers for a segment whose file name
	// extension matches no known codec: pass the codec with [WithCodec].
	ErrNoCodec = errors.New("recording: no codec for segment")
)
