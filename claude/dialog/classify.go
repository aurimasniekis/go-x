package dialog

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Kind is the outcome of a classification.
type Kind int

const (
	// None means the screen shows no dialog (or only a weak block of
	// options that no registry entry recognizes).
	None Kind = iota
	// Known means a registry entry recognized the dialog and has an answer
	// that is safe for the [Context]. Result.Keys holds that answer only
	// when the caller opted in to answering the entry
	// (Classifier.Answer).
	Known
	// Unknown means a dialog that must not be answered: one on the
	// never-answer list, one no entry recognizes, or one whose entry
	// declined to answer it for this Context. A caller should report it
	// to a person rather than guess.
	Unknown
)

// String returns "none", "known", "unknown", or "Kind(N)" for any other
// value.
func (k Kind) String() string {
	switch k {
	case None:
		return "none"
	case Known:
		return "known"
	case Unknown:
		return "unknown"
	}
	return "Kind(" + strconv.Itoa(int(k)) + ")"
}

// Signal says what made [Classify] decide; it is meant to be recorded
// with the outcome. It is empty for [None].
type Signal string

const (
	// SignalKnown means a registry entry recognized the dialog and its answer
	// is safe for the Context ([Known]).
	SignalKnown Signal = "screen_known"
	// SignalPrompt means a dialog no registry entry recognizes ([Unknown]).
	SignalPrompt Signal = "screen_prompt"
	// SignalNever means a dialog on the never-answer list ([Unknown]).
	SignalNever Signal = "never_list"
	// SignalDeclined means a registry entry recognized the dialog but its
	// answer is not safe for the Context, such as a trust dialog for a
	// directory that is not in Context.Dirs ([Unknown]).
	SignalDeclined Signal = "answer_declined"
)

// UnknownID is the Result.ID of an [Unknown] dialog that no registry
// entry recognized.
const UnknownID = "unknown"

// Context is what a registry entry's answer may depend on, usually taken
// from the launch of the session whose screen is classified. The zero
// Context knows no version, so no entry with a version range matches,
// and it provisioned no directories and trusts no managed settings.
type Context struct {
	// Version is the Claude Code version of the session, such as
	// "2.1.336" or "2.1.336 (Claude Code)". Empty or unparsable: entries
	// with a MinVersion or MaxVersion do not match.
	Version string
	// Dirs are the directories the caller provisioned for the session
	// (working directory, memory folders): the only ones a
	// directory-trust dialog is accepted for. Slash-separated absolute
	// paths, compared after path.Clean.
	Dirs []string
	// Home expands a leading "~/" in a path a dialog shows. Empty leaves
	// it unexpanded, so such a path matches no directory.
	Home string
	// CodeMode says the session's settings turned Claude Code's
	// experimental Code Mode on ([CodeModeEnv]); the Code Mode opt-in
	// dialog is then accepted, otherwise declined.
	CodeMode bool
	// TrustedSettings are the organization-managed settings the caller
	// accepts, each as Claude Code lists it on the managed-settings
	// approval dialog ("OTEL_EXPORTER_OTLP_ENDPOINT=https://..."). They
	// are compared without white space. Empty: none is trusted.
	TrustedSettings []string
}

// Provisioned reports whether p, a directory as a dialog shows it, is
// one of c.Dirs. A leading "~/" is expanded with c.Home. A path that is
// not already clean (with "..", "." or doubled separators) or not
// absolute is never provisioned: Claude Code may resolve it differently.
func (c Context) Provisioned(p string) bool {
	p = strings.TrimSpace(p)
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if c.Home == "" || rest == "" || path.Clean(rest) != rest || path.IsAbs(rest) || rest == ".." ||
			strings.HasPrefix(rest, "../") {
			return false
		}
		p = path.Join(c.Home, rest)
	} else if path.Clean(p) != p {
		return false
	}
	if !path.IsAbs(p) {
		return false
	}
	p = path.Clean(p)
	return slices.ContainsFunc(c.Dirs, func(d string) bool { return d != "" && path.Clean(d) == p })
}

// Answer is a registry entry's decision for one screen.
type Answer struct {
	// Choice is a fixed word naming the option chosen ("yes", "no",
	// "default", "not_now"), never text from the screen, so it is safe
	// to record.
	Choice string
	// Keys are the herdr-core key names that answer the dialog.
	Keys []string
}

// Entry is a dialog a registry recognizes, with the rule that answers
// it.
//
// An Entry is a plain value. The functions it holds must be safe for
// concurrent use; those of [DefaultRegistry] are.
type Entry struct {
	// ID names the dialog; it is reported in Result.ID and selects the
	// entry in Classifier.Answer.
	ID string
	// MinVersion is the oldest Claude Code version the dialog is known
	// in ("" for any); a newer version with the same text is taken to be
	// the same dialog. MaxVersion ("" for none) is the newest. With
	// either set, a Context without a valid Version does not match, and
	// neither does an invalid bound.
	MinVersion, MaxVersion string
	// Text are phrases that must all appear on the dialog's lines
	// ([Dialog.Has]). An entry without Text never matches.
	Text []string
	// Options, when set, are the dialog's options exactly, in any order:
	// a dialog with another set of options is not this entry, whatever
	// its text says.
	Options []string
	// NeverExempt are patterns for whole lines of the entry's own text
	// that are on the never-answer list, matched against each trimmed
	// line with white space collapsed; a pattern must match the entire
	// line. A dialog on the never-answer list is matched against an
	// entry with NeverExempt, and answered by it only when the list
	// finds nothing on the lines these patterns do not cover. Leave it
	// empty unless the entry is for such a dialog.
	NeverExempt []*regexp.Regexp
	// Answer decides how to answer the dialog for this screen and
	// Context; false declines, and the dialog is then [Unknown] with
	// [SignalDeclined]. A nil Answer always declines.
	Answer func(d Dialog, c Context) (Answer, bool)
}

// matches reports whether the entry recognizes d for c.
func (e *Entry) matches(d Dialog, c Context) bool {
	if len(e.Text) == 0 || !e.inRange(c.Version) {
		return false
	}
	for _, t := range e.Text {
		if !d.Has(t) {
			return false
		}
	}
	if e.Options != nil {
		if len(d.Options) != len(e.Options) || !d.hasOptions(e.Options...) {
			return false
		}
	}
	return true
}

// inRange reports whether v is within the entry's version range.
func (e *Entry) inRange(s string) bool {
	if e.MinVersion == "" && e.MaxVersion == "" {
		return true
	}
	v, ok := parseVersion(s)
	if !ok {
		return false
	}
	if e.MinVersion != "" {
		lo, ok := parseVersion(e.MinVersion)
		if !ok || v.compare(lo) < 0 {
			return false
		}
	}
	if e.MaxVersion != "" {
		hi, ok := parseVersion(e.MaxVersion)
		if !ok || v.compare(hi) > 0 {
			return false
		}
	}
	return true
}

// Result is a classification.
type Result struct {
	// Kind is the outcome.
	Kind Kind
	// ID is the matching entry's ID for [Known]; for [Unknown] it is the
	// declining entry's ID ([SignalDeclined]) or [UnknownID]. Empty for
	// [None].
	ID string
	// Signal says what decided; empty for [None].
	Signal Signal
	// Choice is the entry's fixed answer word for [Known], set whether or
	// not the caller opted in to answering.
	Choice string
	// Keys are the herdr-core key names that answer a [Known] dialog. Set
	// only when the caller opted in to answering this entry
	// (Classifier.Answer); empty in the default classify-only mode.
	Keys []string
	// Lines are the dialog's own lines, for a report or an excerpt.
	// Empty for [None].
	Lines []string
}

// Classifier classifies screens against a registry and returns answers
// only for the entries the caller opted in to.
//
// The zero Classifier uses [DefaultRegistry] and answers nothing: it
// only classifies. A Classifier is safe for concurrent use as long as
// its fields are not modified.
type Classifier struct {
	// Registry are the entries to recognize, tried in order. Nil uses
	// [DefaultRegistry]; a non-nil empty slice recognizes nothing, so
	// every dialog is [Unknown].
	Registry []Entry
	// Answer are the IDs of the entries whose answers Classify returns
	// in Result.Keys. Nil answers nothing (classify only). IDs not in the
	// registry are ignored.
	Answer []string
}

// Classify reads a screen with the zero [Classifier]: the
// [DefaultRegistry], classify only. Result.Keys is always empty.
func Classify(screen string, c Context) Result {
	return Classifier{}.Classify(screen, c)
}

// Classify reads a screen, as herdr-core's terminal.read returns it, and
// says whether it shows a dialog and which.
//
// The checks run in this order:
//
//  1. [Find] looks for a dialog at the bottom of the screen. No dialog:
//     [None].
//  2. A dialog on the never-answer list ([Never]) is [Unknown] with
//     [SignalNever], unless an entry with NeverExempt matches it and
//     leaves nothing else on the list.
//  3. The first entry that matches (version range, Text, Options)
//     decides: its Answer either accepts ([Known], [SignalKnown]) or
//     declines ([Unknown], [SignalDeclined]).
//  4. Any other dialog is [Unknown] with [SignalPrompt].
//
// A weak dialog (Dialog.Weak) is reported only when an entry accepts it;
// otherwise it is [None]. Keys are set only for a Known entry whose ID is
// in cl.Answer.
func (cl Classifier) Classify(screen string, c Context) Result {
	d, ok := Find(screen)
	if !ok {
		return Result{Kind: None}
	}
	reg := cl.Registry
	if reg == nil {
		reg = DefaultRegistry()
	}
	if Never(d.Lines) {
		for i := range reg {
			e := &reg[i]
			if len(e.NeverExempt) > 0 && !d.Weak && e.matches(d, c) && !Never(withoutLines(d.Lines, e.NeverExempt)) {
				return cl.decide(e, d, c)
			}
		}
		return unknown(d, UnknownID, SignalNever)
	}
	for i := range reg {
		if reg[i].matches(d, c) {
			return cl.decide(&reg[i], d, c)
		}
	}
	return unknown(d, UnknownID, SignalPrompt)
}

// decide applies a matching entry's answer.
func (cl Classifier) decide(e *Entry, d Dialog, c Context) Result {
	var (
		a  Answer
		ok bool
	)
	if e.Answer != nil {
		a, ok = e.Answer(d, c)
	}
	if !ok || len(a.Keys) == 0 {
		return unknown(d, e.ID, SignalDeclined)
	}
	r := Result{Kind: Known, ID: e.ID, Signal: SignalKnown, Choice: a.Choice, Lines: d.Lines}
	if slices.Contains(cl.Answer, e.ID) {
		r.Keys = slices.Clone(a.Keys)
	}
	return r
}

// unknown is an Unknown result, or None for a weak dialog, which is
// never reported on its own.
func unknown(d Dialog, id string, s Signal) Result {
	if d.Weak {
		return Result{Kind: None}
	}
	return Result{Kind: Unknown, ID: id, Signal: s, Lines: d.Lines}
}

// withoutLines returns lines without the ones a pattern of drop matches
// in full (after trimming and collapsing white space).
func withoutLines(lines []string, drop []*regexp.Regexp) []string {
	var out []string
	for _, l := range lines {
		s := squash(l)
		if !slices.ContainsFunc(drop, func(re *regexp.Regexp) bool { return fullMatch(re, s) }) {
			out = append(out, l)
		}
	}
	return out
}

// fullMatch reports whether re matches all of s.
func fullMatch(re *regexp.Regexp, s string) bool {
	loc := re.FindStringIndex(s)
	return len(loc) == 2 && loc[0] == 0 && loc[1] == len(s)
}
