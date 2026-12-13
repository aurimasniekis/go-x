package recording

import (
	"io/fs"
	"slices"
	"strconv"
)

// MaxTailBytes is the largest output budget [Tail] accepts: it bounds what
// one catch-up holds in memory.
const MaxTailBytes = 16 << 20

// maxTailRecords bounds the records a tail holds, whatever their kind, so
// that a recording of many markers or tiny outputs cannot fill memory.
const maxTailRecords = 1 << 16

// Mode is the state of a DEC private mode, as set with CSI ? n h and reset
// with CSI ? n l.
type Mode struct {
	Mode int  `json:"mode"`
	On   bool `json:"on"`
}

// trackedMode reports whether a DEC private mode changes how later output
// is drawn or how the viewer's input is read, so that a tail's prelude must
// restore it: cursor keys (1), origin mode (6), autowrap (7), cursor
// visibility (25), the alternate screen (47, 1047, 1049), mouse reporting
// (1000, 1002-1006, 1015) and bracketed paste (2004).
func trackedMode(mode int) bool {
	switch mode {
	case 1, 6, 7, 25, 47, 1047, 1049, 1000, 1002, 1003, 1004, 1005, 1006, 1015, 2004:
		return true
	}
	return false
}

// ModeTracker follows the DEC private modes that terminal output sets and
// resets, across writes that split an escape sequence anywhere. It acts on
// CSI ? Pm h, CSI ? Pm l and RIS (ESC c) only, but it knows where every CSI
// sequence and every string sequence (OSC, DCS, APC, PM, SOS) ends, so
// [ModeTracker.InSequence] tells whether output stopped inside one.
//
// The zero value is ready to use. A ModeTracker is not safe for concurrent
// use.
type ModeTracker struct {
	modes  []Mode // in the order they last changed
	state  int
	param  int
	params []int
	big    bool
}

const (
	mtGround = iota
	mtEsc
	mtEscInter // after ESC and an intermediate byte, as in ESC ( B
	mtCSI      // after ESC [
	mtPrivate  // after ESC [ ?
	mtOther    // a CSI sequence that sets no private mode: skipped to its final byte
	mtOSC      // OSC: skipped to BEL or ST
	mtString   // DCS, APC, PM or SOS: skipped to ST
)

// Write feeds terminal output to the tracker. It implements io.Writer and
// always returns len(p), nil.
func (m *ModeTracker) Write(p []byte) (int, error) {
	for _, c := range p {
		m.step(c)
	}
	return len(p), nil
}

// InSequence reports whether the output written so far ends inside an
// escape sequence.
func (m *ModeTracker) InSequence() bool { return m.state != mtGround }

// Finish feeds the start of b until the escape sequence the tracker is in
// ends, and returns how many bytes that took (0 when it is in none): the
// bytes a tail drops so that it starts at the next character.
func (m *ModeTracker) Finish(b []byte) int {
	n := 0
	for n < len(b) && m.state != mtGround {
		m.step(b[n])
		n++
	}
	return n
}

// Modes returns the tracked modes the output set or reset, in the order
// they last changed. RIS forgets them all.
func (m *ModeTracker) Modes() []Mode { return slices.Clone(m.modes) }

// step follows the parser of a VT500-series terminal (as xterm does): CAN
// and SUB cancel any sequence, ESC starts a new one anywhere (which also
// ends a string, so ESC \ is ST), and other C0 controls inside an escape
// or CSI sequence are executed without ending it.
func (m *ModeTracker) step(c byte) {
	switch c {
	case 0x18, 0x1a: // CAN, SUB
		m.state = mtGround
		return
	case 0x1b:
		m.state = mtEsc
		return
	}
	switch m.state {
	case mtGround:
	case mtEsc:
		m.stepEsc(c)
	case mtEscInter:
		if c >= 0x30 && c <= 0x7e {
			m.state = mtGround
		}
	case mtCSI:
		switch {
		case c == '?':
			m.state, m.param, m.params, m.big = mtPrivate, 0, m.params[:0], false
		case c >= 0x20 && c <= 0x3f:
			m.state = mtOther
		default:
			m.stepFinal(c)
		}
	case mtOther:
		if c < 0x20 || c > 0x3f {
			m.stepFinal(c)
		}
	case mtPrivate:
		m.stepPrivate(c)
	case mtOSC:
		if c == 0x07 {
			m.state = mtGround
		}
	case mtString:
	}
}

func (m *ModeTracker) stepEsc(c byte) {
	switch {
	case c == '[':
		m.state = mtCSI
	case c == 'c':
		m.modes = m.modes[:0]
		m.state = mtGround
	case c == ']':
		m.state = mtOSC
	case c == 'P' || c == '_' || c == '^' || c == 'X':
		m.state = mtString
	case c >= 0x20 && c <= 0x2f:
		m.state = mtEscInter
	case c < 0x20 || c == 0x7f:
		// executed (or ignored) inside the sequence
	default:
		m.state = mtGround
	}
}

// stepFinal handles a byte of a CSI sequence that is no parameter or
// intermediate: a C0 control or DEL is executed (or ignored) inside the
// sequence, anything else ends it.
func (m *ModeTracker) stepFinal(c byte) {
	if c < 0x20 || c == 0x7f {
		return
	}
	m.state = mtGround
}

func (m *ModeTracker) stepPrivate(c byte) {
	switch {
	case c >= '0' && c <= '9':
		if m.param < 100000 {
			m.param = m.param*10 + int(c-'0')
		} else {
			m.big = true
		}
	case c == ';':
		m.params = append(m.params, m.param)
		m.param = 0
		if len(m.params) > 32 {
			m.big = true
			m.params = m.params[:0]
		}
	case c == 'h' || c == 'l':
		if !m.big {
			m.params = append(m.params, m.param)
			for _, p := range m.params {
				m.set(p, c == 'h')
			}
		}
		m.state = mtGround
	case c >= 0x20 && c <= 0x3f:
		m.big = true // a parameter form this tracker does not follow: the sequence is ignored
	default:
		m.stepFinal(c)
	}
}

func (m *ModeTracker) set(mode int, on bool) {
	if !trackedMode(mode) {
		return
	}
	m.modes = slices.DeleteFunc(m.modes, func(x Mode) bool { return x.Mode == mode })
	m.modes = append(m.modes, Mode{Mode: mode, On: on})
}

// TailResult is the end of a recording: the records whose output fits a
// byte budget, and what a terminal needs to know about the output before
// them to draw the tail.
type TailResult struct {
	// Records are the tail, in order. The first output record is cut so
	// that it starts at a character, not inside an escape sequence or a
	// UTF-8 character.
	Records []Record
	// Skipped is how many bytes of output come before the tail; 0 when the
	// tail is the whole recording.
	Skipped int64
	// Cols and Rows are the terminal size in effect where the tail starts;
	// 0 when no size was recorded before it.
	Cols, Rows int
	// Modes are the DEC private modes the output before the tail left set
	// or reset, in the order they last changed.
	Modes []Mode
	// SkippedGaps counts the KindGap records before the tail;
	// SkippedTrunc is set when a KindTrunc record is among them.
	SkippedGaps  int
	SkippedTrunc bool
	// LastSeq is the sequence number of the last record.
	LastSeq uint64
	// Truncated and Gaps are as in [Result], over the whole recording.
	Truncated bool
	Gaps      int
}

// Prelude returns the escape sequences that restore Modes on a fresh
// terminal: write them before the tail's output (after sizing the terminal
// to Cols by Rows) so that, for example, a program on the alternate screen
// with the cursor hidden draws the same way. It is empty when no mode was
// changed before the tail.
func (t TailResult) Prelude() []byte {
	var b []byte
	for _, m := range t.Modes {
		b = append(b, "\x1b[?"...)
		b = strconv.AppendInt(b, int64(m.Mode), 10)
		if m.On {
			b = append(b, 'h')
		} else {
			b = append(b, 'l')
		}
	}
	return b
}

// Tail reads the recording in the root of fsys and returns the records at
// its end whose size (output bytes, plus the text of labels, reasons and
// meta) adds up to at most budget bytes, and at most 65,536 records. The
// last record is always included, whatever its size (up to 32 MiB encoded).
// It reads and decompresses the whole recording on every call, so a busy
// service caches the result for late viewers that join together. It holds
// only that window in memory: the output it
// skips passes through a [ModeTracker], so a late viewer can draw the tail
// on a fresh terminal after [TailResult.Prelude]. A budget <= 0 or above
// [MaxTailBytes] means MaxTailBytes. Tail uses [WithCodec] like [Scan] and
// returns the same errors.
func Tail(fsys fs.FS, budget int64, opts ...Option) (TailResult, error) {
	return tail(budget, func(fn func(Record) error) (Result, error) {
		return Scan(fsys, 0, fn, opts...)
	})
}

// TailSegments is [Tail] over the named segments opened with open, as
// [ScanSegments] reads them: names in recording order, the same errors.
func TailSegments(names []string, open Opener, budget int64, opts ...Option) (TailResult, error) {
	return tail(budget, func(fn func(Record) error) (Result, error) {
		return ScanSegments(names, open, 0, fn, opts...)
	})
}

func tail(budget int64, scan func(func(Record) error) (Result, error)) (TailResult, error) {
	if budget <= 0 || budget > MaxTailBytes {
		budget = MaxTailBytes
	}
	var (
		out     TailResult
		window  []Record
		head    int
		inBytes int64
		modes   ModeTracker
	)
	drop := func() {
		r := window[head]
		window[head] = Record{}
		head++
		inBytes -= weight(r)
		switch r.Kind {
		case KindOutput:
			_, _ = modes.Write(r.Data)
			out.Skipped += int64(len(r.Data))
		case KindOpen, KindSize:
			if r.Cols > 0 && r.Rows > 0 {
				out.Cols, out.Rows = r.Cols, r.Rows
			}
		case KindGap:
			out.SkippedGaps++
		case KindTrunc:
			out.SkippedTrunc = true
		case KindClose, KindMarker, KindSnap:
		}
	}
	res, err := scan(func(r Record) error {
		window = append(window, r)
		inBytes += weight(r)
		for (inBytes > budget || len(window)-head > maxTailRecords) && len(window)-head > 1 {
			drop()
		}
		if head > 4096 && head*2 > len(window) {
			window = append(window[:0:0], window[head:]...)
			head = 0
		}
		return nil
	})
	if err != nil {
		return TailResult{}, err
	}
	out.Records = append([]Record{}, window[head:]...)
	if out.Skipped > 0 {
		out.Skipped += trimStart(out.Records, &modes)
	}
	out.Modes = modes.Modes()
	out.LastSeq, out.Truncated, out.Gaps = res.LastSeq, res.Truncated, res.Gaps
	return out, nil
}

// weight is what a record counts against a tail's budget: its output
// bytes, or the text of its label, reason, why and meta, so that a recording
// of large markers cannot grow a tail beyond its budget either.
func weight(r Record) int64 {
	n := len(r.Data) + len(r.Label) + len(r.Reason) + len(r.Why)
	for k, v := range r.Meta {
		n += len(k) + len(v)
	}
	return int64(n)
}

// trimStart makes a tail start at a character: the rest of an escape
// sequence the skipped output left open is fed to modes (so a mode it
// completes counts) and cut from the tail, and so are UTF-8 continuation
// bytes of a character that began before it. It returns how many bytes it
// cut. A record left without data stays in the tail.
func trimStart(recs []Record, modes *ModeTracker) int64 {
	var cut int64
	for i := range recs {
		r := &recs[i]
		if r.Kind != KindOutput {
			continue
		}
		n := modes.Finish(r.Data)
		if !modes.InSequence() {
			for n < len(r.Data) && r.Data[n]&0xc0 == 0x80 {
				n++
			}
		}
		cut += int64(n)
		r.Data = r.Data[n:]
		if len(r.Data) > 0 {
			break
		}
		// The record held only the end of a sequence or a character: the
		// next one may hold the rest.
	}
	return cut
}
