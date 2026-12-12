package core

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
)

// Report is one OSC 7501 status report: what a program inside a terminal
// tells herdr-core about itself (the Program Status Protocol). The core
// stores it as reported; see Terminal.Status and Terminal.Records.
type Report struct {
	// State is the program's word: StatusIdle, StatusWorking, StatusDone,
	// StatusBlocked, StatusError, or StatusClear to remove the record
	// (with an ID, also the records below it, "id/...").
	State StatusState
	// ID names a record other than the root one; empty is the root,
	// which drives the terminal's status and turns.
	ID string
	// Kind says what a blocked program waits for.
	Kind BlockedKind
	// Progress is 0..100, for working and blocked; nil leaves it out.
	Progress *int
	// App names the reporting program.
	App string
	// Title is a short title; Message a longer message. Both may hold any
	// text: they travel base64-encoded.
	Title   string
	Message string
}

const (
	oscStart   = "\x1b]"
	oscReport  = "7501;"
	oscST      = "\x1b\\"
	oscBEL     = "\x07"
	reportName = "core: report"
)

func knownState(s StatusState) bool {
	switch s {
	case StatusIdle, StatusWorking, StatusDone, StatusBlocked, StatusError, StatusClear:
		return true
	default:
		return false
	}
}

func knownBlockedKind(k BlockedKind) bool {
	switch k {
	case BlockedPermission, BlockedQuestion, BlockedAuth:
		return true
	default:
		return false
	}
}

// plainField reports whether v can be sent as is: no ':' or ';', which
// delimit fields, and no control characters.
func plainField(v string) bool {
	return !strings.ContainsFunc(v, func(r rune) bool { return r == ':' || r == ';' || unicode.IsControl(r) })
}

// Append appends the report as an OSC 7501 sequence terminated by ST
// (ESC \), with fields in the order herdr-core writes them: state, id,
// kind, progress, app, title, msg; empty fields are left out.
//
// Errors: ErrInvalid for an unknown State or Kind, a Progress outside
// 0..100, or an ID or App containing ':', ';' or a control character.
func (r Report) Append(b []byte) ([]byte, error) {
	switch {
	case !knownState(r.State):
		return b, fmt.Errorf("%s: %w: state %q", reportName, ErrInvalid, r.State)
	case r.Kind != "" && !knownBlockedKind(r.Kind):
		return b, fmt.Errorf("%s: %w: kind %q", reportName, ErrInvalid, r.Kind)
	case r.Progress != nil && (*r.Progress < 0 || *r.Progress > 100):
		return b, fmt.Errorf("%s: %w: progress %d", reportName, ErrInvalid, *r.Progress)
	case !plainField(r.ID):
		return b, fmt.Errorf("%s: %w: id %q", reportName, ErrInvalid, r.ID)
	case !plainField(r.App):
		return b, fmt.Errorf("%s: %w: app %q", reportName, ErrInvalid, r.App)
	}
	b = append(b, oscStart+oscReport+"state="...)
	b = append(b, r.State...)
	field := func(key, value string) {
		if value != "" {
			b = append(b, ':')
			b = append(b, key...)
			b = append(b, '=')
			b = append(b, value...)
		}
	}
	field("id", r.ID)
	field("kind", string(r.Kind))
	if r.Progress != nil {
		field("progress", strconv.Itoa(*r.Progress))
	}
	field("app", r.App)
	field("title", base64.StdEncoding.EncodeToString([]byte(r.Title)))
	field("msg", base64.StdEncoding.EncodeToString([]byte(r.Message)))
	return append(b, oscST...), nil
}

// String returns the report's OSC 7501 sequence, or "" when it is
// invalid (see Append).
func (r Report) String() string {
	b, err := r.Append(nil)
	if err != nil {
		return ""
	}
	return string(b)
}

// WriteReport writes r to w, typically a terminal's standard output, in
// one Write.
//
// Errors: those of Report.Append, and w's error, wrapped.
func WriteReport(w io.Writer, r Report) error {
	b, err := r.Append(nil)
	if err != nil {
		return err
	}
	if _, err := w.Write(b); err != nil {
		return fmt.Errorf("%s: %w", reportName, err)
	}
	return nil
}

// ParseReport parses one OSC 7501 report. seq may be the whole sequence
// (ESC ] 7501;... terminated by ST or BEL) or its payload from "7501;".
// It is lenient as a terminal is: unknown keys, an unknown kind, a bad
// progress and title or msg that are not base64 are ignored.
//
// Errors: ErrInvalid when seq is not a 7501 report, is the "?" query, or
// its state is missing or unknown (herdr-core drops such reports).
func ParseReport(seq []byte) (Report, error) {
	s := string(seq)
	if rest, ok := strings.CutPrefix(s, oscStart); ok {
		s = rest
		if rest, ok := strings.CutSuffix(s, oscST); ok {
			s = rest
		} else {
			s = strings.TrimSuffix(s, oscBEL)
		}
	}
	payload, ok := strings.CutPrefix(s, oscReport)
	if !ok || payload == "?" || strings.HasPrefix(payload, "?:") {
		return Report{}, fmt.Errorf("%s: %w: not a status report", reportName, ErrInvalid)
	}
	var r Report
	seen := false
	for field := range strings.SplitSeq(payload, ":") {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "state":
			r.State, seen = StatusState(value), true
		case "id":
			r.ID = value
		case "kind":
			if k := BlockedKind(value); knownBlockedKind(k) {
				r.Kind = k
			}
		case "progress":
			if n, err := strconv.Atoi(value); err == nil && n >= 0 && n <= 100 {
				r.Progress = &n
			}
		case "app":
			r.App = value
		case "title":
			r.Title = decode64(value)
		case "msg":
			r.Message = decode64(value)
		}
	}
	if !seen || !knownState(r.State) {
		return Report{}, fmt.Errorf("%s: %w: state %q", reportName, ErrInvalid, r.State)
	}
	return r, nil
}

func decode64(v string) string {
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return ""
	}
	return string(bytes.ToValidUTF8(b, []byte("�")))
}
