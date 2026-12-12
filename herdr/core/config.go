package core

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Config is herdr-core's config.toml: settings a core reads when it
// starts, and some on each use. Zero fields are left out, so hc's
// defaults apply; pointer fields are those whose zero value is a setting
// of its own.
type Config struct {
	// Shell is the program and arguments for new shells; default the
	// machine's shell.
	Shell []string
	// DetachKey is the chord that detaches "hc attach": "ctrl+<key>";
	// default ctrl+\.
	DetachKey string
	// WaitTimeout is how long a wait runs before it checks in; default
	// 180s.
	WaitTimeout time.Duration
	// Notes turns the notes hc types to parent agents on or off; default
	// on.
	Notes *bool
	// NotesQuiet is the quiet before a note goes in; default 3s.
	NotesQuiet *time.Duration
	// DraftWait is how long an unfinished draft holds sends and notes
	// after the last key; default 60s, 0 disables it.
	DraftWait *time.Duration
	// Headless is the size of terminals started without one; default
	// 200x120.
	Headless *Size
	// HistoryMB is the scrollback kept per live terminal, in MB; default
	// 5.
	HistoryMB *float64
	// RestoreScreen shows a lost kept program's last screen above its
	// replacement; default off.
	RestoreScreen *bool
	// Socket is where the core listens; HC_SOCKET wins over it.
	Socket string
	// MachineTimeout is how long another machine gets to answer; default
	// 30s.
	MachineTimeout time.Duration
	// CloudURL is the hosted control plane for device networks.
	CloudURL string
}

// MarshalText returns the config as TOML, keys in a fixed order.
//
// Errors: ErrInvalid for a Shell without a program, a negative duration,
// a Headless size outside 1..65535, a negative or non-finite HistoryMB,
// or a string that is not valid UTF-8.
func (c Config) MarshalText() ([]byte, error) {
	var b strings.Builder
	var bad error
	invalid := func(format string, args ...any) {
		if bad == nil {
			bad = fmt.Errorf("core: config: %w: %s", ErrInvalid, fmt.Sprintf(format, args...))
		}
	}
	str := func(key, v string) {
		if v == "" {
			return
		}
		if !utf8.ValidString(v) {
			invalid("%s is not UTF-8", key)
		}
		fmt.Fprintf(&b, "%s = %s\n", key, tomlString(v))
	}
	secs := func(key string, d time.Duration) {
		if d < 0 {
			invalid("%s is negative", key)
		}
		fmt.Fprintf(&b, "%s = %s\n", key, tomlFloat(d.Seconds()))
	}
	boolean := func(key string, v *bool) {
		if v != nil {
			fmt.Fprintf(&b, "%s = %t\n", key, *v)
		}
	}

	if c.Shell != nil {
		if len(c.Shell) == 0 || c.Shell[0] == "" {
			invalid("shell needs a program")
		}
		parts := make([]string, len(c.Shell))
		for i, s := range c.Shell {
			if !utf8.ValidString(s) {
				invalid("shell is not UTF-8")
			}
			parts[i] = tomlString(s)
		}
		fmt.Fprintf(&b, "shell = [%s]\n", strings.Join(parts, ", "))
	}
	str("detach_key", c.DetachKey)
	if c.WaitTimeout != 0 {
		secs("wait_timeout", c.WaitTimeout)
	}
	boolean("notes", c.Notes)
	if c.NotesQuiet != nil {
		secs("notes_quiet", *c.NotesQuiet)
	}
	if c.DraftWait != nil {
		secs("draft_wait", *c.DraftWait)
	}
	if c.Headless != nil {
		if !validCells(c.Headless.Cols) || !validCells(c.Headless.Rows) {
			invalid("headless %dx%d", c.Headless.Cols, c.Headless.Rows)
		}
		str("headless", fmt.Sprintf("%dx%d", c.Headless.Cols, c.Headless.Rows))
	}
	if c.HistoryMB != nil {
		if *c.HistoryMB < 0 || math.IsInf(*c.HistoryMB, 0) || math.IsNaN(*c.HistoryMB) {
			invalid("history_mb %v", *c.HistoryMB)
		}
		fmt.Fprintf(&b, "history_mb = %s\n", tomlFloat(*c.HistoryMB))
	}
	boolean("restore_screen", c.RestoreScreen)
	str("socket", c.Socket)
	if c.MachineTimeout != 0 {
		secs("machine_timeout", c.MachineTimeout)
	}
	str("cloud_url", c.CloudURL)
	if bad != nil {
		return nil, bad
	}
	return []byte(b.String()), nil
}

// tomlString quotes s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// tomlFloat formats f as a TOML float.
func tomlFloat(f float64) string {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}
