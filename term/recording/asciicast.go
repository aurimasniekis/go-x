package recording

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"maps"
	"slices"
	"strconv"
	"unicode/utf8"
)

// AsciicastOptions sets the header of an asciicast file written by
// [ExportAsciicast]. The zero value writes version 3 with no optional
// header fields.
type AsciicastOptions struct {
	// Version is 2 or 3 (https://docs.asciinema.org/manual/asciicast/v3/);
	// 0 means 3.
	Version int
	// Title and Command fill the header fields of the same name.
	Title   string
	Command string
	// TermType is the terminal type, such as "xterm-256color": term.type
	// in version 3, env.TERM in version 2 (unless Env has TERM).
	TermType string
	// Env is the header's env object. Leave it empty unless the viewer of
	// the file may see these variables.
	Env map[string]string
	// IdleTimeLimit caps pauses in playback, in seconds; 0 omits it.
	IdleTimeLimit float64
	// Cols and Rows are the terminal size when the records hold none
	// before the first output; 0 means 80 by 24.
	Cols, Rows int
}

// ExportAsciicast writes recs as an asciicast file
// (https://docs.asciinema.org/manual/asciicast/v2/ and v3/), playable
// with asciinema and its web player.
//
// The header takes its size from the first open or size record and its
// timestamp from the first record; event times count from the first
// record. Output records become "o" events, holding back a UTF-8
// character split across records until it is whole; open and size records
// that change the size become "r" events. Gap and trunc records, jumps in
// sequence numbers and markers become "m" (marker) events: "gap",
// "gap: <why>", "truncated: <why>" or the marker's label (a gap record
// right after a jump gives one marker). A close record
// with an exit code becomes an "x" event in version 3; otherwise it
// becomes a marker "exit <code>" or "closed", followed by ": <reason>" when
// it has one. Snap records and unknown kinds are skipped.
//
// Version 2 times are absolute seconds with microsecond precision; version
// 3 times are intervals rounded to milliseconds, with the rounding error
// carried forward so they add up to the recording's length.
//
// ExportAsciicast returns an error wrapping [ErrInvalid] for a version
// other than 0, 2 or 3, and the first write error, wrapped.
func ExportAsciicast(w io.Writer, recs iter.Seq[Record], o AsciicastOptions) error {
	if o.Version == 0 {
		o.Version = 3
	}
	if o.Version != 2 && o.Version != 3 {
		return fmt.Errorf("%w: asciicast version %d", ErrInvalid, o.Version)
	}
	next, stop := iter.Pull(recs)
	defer stop()

	// Read ahead to the size the header needs.
	var head []Record
	cols, rows := o.Cols, o.Rows
	for {
		r, ok := next()
		if !ok {
			break
		}
		head = append(head, r)
		if (r.Kind == KindOpen || r.Kind == KindSize) && r.Cols > 0 && r.Rows > 0 {
			cols, rows = r.Cols, r.Rows
			break
		}
		if r.Kind == KindOutput {
			break
		}
	}
	if cols <= 0 || rows <= 0 {
		cols, rows = 80, 24
	}

	bw := bufio.NewWriter(w)
	e := &castEncoder{enc: json.NewEncoder(bw), v: o.Version, cols: cols, rows: rows}
	e.enc.SetEscapeHTML(false)
	if len(head) > 0 {
		e.start = head[0].T
	}
	e.header(o)
	for i := range head {
		e.record(head[i])
	}
	for {
		r, ok := next()
		if !ok {
			break
		}
		e.record(r)
	}
	e.flushCarry()
	if e.err == nil {
		e.err = bw.Flush()
	}
	if e.err != nil {
		return fmt.Errorf("recording: write asciicast: %w", e.err)
	}
	return nil
}

type castTerm struct {
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
	Type string `json:"type,omitempty"`
}

type castHeaderV2 struct {
	Version       int               `json:"version"`
	Width         int               `json:"width"`
	Height        int               `json:"height"`
	Timestamp     int64             `json:"timestamp,omitempty"`
	IdleTimeLimit float64           `json:"idle_time_limit,omitempty"`
	Command       string            `json:"command,omitempty"`
	Title         string            `json:"title,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
}

type castHeaderV3 struct {
	Version       int               `json:"version"`
	Term          castTerm          `json:"term"`
	Timestamp     int64             `json:"timestamp,omitempty"`
	IdleTimeLimit float64           `json:"idle_time_limit,omitempty"`
	Command       string            `json:"command,omitempty"`
	Title         string            `json:"title,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
}

type castEncoder struct {
	enc        *json.Encoder
	v          int
	start      int64 // µs of the first record
	last       int64 // µs since start of the last event
	lastMs     int64 // ms since start of the last version 3 event
	lastSeq    uint64
	lastKind   Kind
	cols, rows int
	carry      []byte
	carryT     int64
	err        error
}

func (e *castEncoder) header(o AsciicastOptions) {
	ts := max(e.start/1_000_000, 0)
	if e.v == 2 {
		env := o.Env
		if o.TermType != "" {
			if _, ok := env["TERM"]; !ok {
				env = maps.Clone(env)
				if env == nil {
					env = map[string]string{}
				}
				env["TERM"] = o.TermType
			}
		}
		e.encode(castHeaderV2{
			Version: 2, Width: e.cols, Height: e.rows, Timestamp: ts,
			IdleTimeLimit: o.IdleTimeLimit, Command: o.Command, Title: o.Title, Env: env,
		})
		return
	}
	e.encode(castHeaderV3{
		Version: 3, Term: castTerm{Cols: e.cols, Rows: e.rows, Type: o.TermType}, Timestamp: ts,
		IdleTimeLimit: o.IdleTimeLimit, Command: o.Command, Title: o.Title, Env: o.Env,
	})
}

func (e *castEncoder) record(r Record) {
	if r.Seq != 0 {
		// A gap record explains the jump before it, and so does a
		// receiver-quota trunc (numbered with the highest dropped seq),
		// before or after it: one marker is enough.
		if e.lastSeq != 0 && r.Seq > e.lastSeq+1 && r.Kind != KindGap && r.Kind != KindTrunc && e.lastKind != KindTrunc {
			e.flushCarry() // the missing bytes cannot complete a character
			e.event(r.T, "m", "gap")
		}
		e.lastSeq = max(e.lastSeq, r.Seq)
	}
	defer func() { e.lastKind = r.Kind }()
	switch r.Kind {
	case KindOutput:
		e.output(r.T, r.Data)
	case KindOpen, KindSize:
		if r.Cols > 0 && r.Rows > 0 && (r.Cols != e.cols || r.Rows != e.rows) {
			e.cols, e.rows = r.Cols, r.Rows
			e.event(r.T, "r", strconv.Itoa(r.Cols)+"x"+strconv.Itoa(r.Rows))
		}
	case KindGap:
		e.flushCarry()
		e.event(r.T, "m", withReason("gap", r.Why))
	case KindTrunc:
		e.flushCarry()
		e.event(r.T, "m", withReason("truncated", r.Why))
	case KindMarker:
		e.event(r.T, "m", r.Label)
	case KindClose:
		e.flushCarry()
		switch {
		case r.ExitCode != nil && e.v == 3:
			e.event(r.T, "x", strconv.Itoa(*r.ExitCode))
		case r.ExitCode != nil:
			e.event(r.T, "m", withReason("exit "+strconv.Itoa(*r.ExitCode), r.Reason))
		default:
			e.event(r.T, "m", withReason("closed", r.Reason))
		}
	case KindSnap:
	}
}

func withReason(s, why string) string {
	if why == "" {
		return s
	}
	return s + ": " + why
}

// output writes data, holding back an incomplete UTF-8 character at its
// end until the next output completes it.
func (e *castEncoder) output(t int64, data []byte) {
	b := slices.Concat(e.carry, data)
	cut := len(b) - incompleteSuffix(b)
	e.carry = b[cut:]
	if cut > 0 {
		e.event(t, "o", string(b[:cut]))
	}
	if len(e.carry) > 0 {
		e.carryT = t
	}
}

// flushCarry writes held-back bytes that no output completed (they encode
// as U+FFFD).
func (e *castEncoder) flushCarry() {
	if len(e.carry) > 0 {
		e.event(e.carryT, "o", string(e.carry))
		e.carry = nil
	}
}

// incompleteSuffix returns the length of a UTF-8 character at the end of
// b that is started but not complete (0 when there is none).
func incompleteSuffix(b []byte) int {
	for i := 1; i <= utf8.UTFMax-1 && i <= len(b); i++ {
		c := b[len(b)-i]
		if c&0xc0 == 0x80 {
			continue // a continuation byte: look further back for the start
		}
		if c >= 0xc0 && !utf8.FullRune(b[len(b)-i:]) {
			return i
		}
		return 0
	}
	return 0
}

func (e *castEncoder) event(t int64, code, data string) {
	us := max(t-e.start, e.last)
	e.last = us
	var ts string
	if e.v == 2 {
		ts = strconv.FormatFloat(float64(us)/1e6, 'f', 6, 64)
	} else {
		ms := (us + 500) / 1000
		ts = strconv.FormatFloat(float64(ms-e.lastMs)/1e3, 'f', 3, 64)
		e.lastMs = ms
	}
	e.encode([]any{json.Number(ts), code, data})
}

func (e *castEncoder) encode(v any) {
	if e.err == nil {
		e.err = e.enc.Encode(v)
	}
}
