package dialog

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The managed-settings approval: Claude Code asks before it applies an
// organization's server-managed settings that can run code or redirect
// traffic. Two layouts are known, both read by managedSettings:
//
//   - 2.1.323, telemetry only: an intro, "Telemetry destination:", the
//     endpoint variables, "Only accept if you recognize this as ...",
//     "Approving applies: env var ×1 — this redirects ...";
//   - 2.1.330, any setting: an intro, "Settings requiring approval:",
//     each setting, "Only accept if you trust ...", "Approving applies:
//     command setting ×1, env var ×1 — ...".
//
// What the settings are, not the prose around them, decides.
const (
	managedTitle = "Managed settings require approval"
	managedYes   = "Yes, I trust these settings"
	managedNo    = "No, exit Claude Code"
)

// The sentences that close the summary line. Anything else on that line
// is not a known layout and is never answered.
const (
	managedTailTelemetry = "this redirects where telemetry from this machine is sent."
	managedTailAny       = "these can run code or redirect traffic on this machine."
	// managedMaxCount bounds one count in the summary.
	managedMaxCount = 100
)

var (
	reManagedTitle = regexp.MustCompile(regexp.QuoteMeta(managedTitle))
	// reManagedHeader is the heading of the list of settings.
	reManagedHeader = regexp.MustCompile(`^(Settings requiring approval|Telemetry destinations?):$`)
	// reManagedApplies is the whole summary line: the kinds of settings
	// with their counts, a dash and one of the known closing sentences.
	reManagedApplies = regexp.MustCompile(`^Approving applies: ([a-z]+(?: [a-z]+)* ×\d{1,3}(?:, [a-z]+(?: [a-z]+)* ×\d{1,3})*) — (?:` +
		regexp.QuoteMeta(managedTailTelemetry) + `|` + regexp.QuoteMeta(managedTailAny) + `)$`)
	// reManagedCount is one part of the summary's counts.
	reManagedCount = regexp.MustCompile(`^[a-z]+(?: [a-z]+)* ×(\d{1,3})$`)
)

// managedState is where managedSettings is in the dialog's layout.
type managedState int

const (
	mTitle managedState = iota
	mIntro
	mItems
	mAfter
	mOptions
)

// The "Only accept if" lines of the known layouts.
const (
	managedOnlyTelemetry = "Only accept if you recognize this as your organization's telemetry collector."
	managedOnlyAny       = "Only accept if you trust your organization's IT administration and expect these settings to be configured."
)

// managedSettings reads a managed-settings approval and returns the
// settings it lists, each as one line (a setting wrapped onto the next
// lines is joined). It returns false for anything that is not exactly a
// known layout: the title, at least one line of intro, one list heading,
// at least one "· " item, exactly one known "Only accept if" line, then
// the summary, whose counts must add up to the number of listed settings,
// and nothing after it but the options and footer.
func managedSettings(d Dialog) ([]string, bool) {
	state := mTitle
	var (
		list     []string
		hasIntro bool
		counted  = -1 // the summary's total; -1 until it is read
		noted    bool // the "Only accept if" line was read
		blank    bool // the previous line was empty
	)
	for _, raw := range d.Lines {
		l := squash(raw)
		if l == "" {
			blank = true
			if state == mItems && len(list) > 0 {
				state = mAfter
			}
			continue
		}
		prevBlank := blank
		blank = false
		switch state {
		case mTitle:
			if l != managedTitle {
				return nil, false
			}
			state = mIntro
		case mIntro:
			if reManagedHeader.MatchString(l) {
				if !hasIntro {
					return nil, false
				}
				state = mItems
				continue
			}
			if strings.HasPrefix(l, "· ") || strings.HasSuffix(l, ":") || strings.HasPrefix(l, "Approving applies:") ||
				isOptionOrFooter(d, raw) {
				return nil, false
			}
			hasIntro = true
		case mItems:
			switch {
			case strings.HasPrefix(l, "· "):
				list = append(list, strings.TrimPrefix(l, "· "))
			case len(list) > 0 && !prevBlank:
				list[len(list)-1] += " " + l // a long setting wrapped onto the next line
			default:
				return nil, false
			}
		case mAfter:
			var ok bool
			state, counted, noted, ok = managedAfter(d, raw, l, counted, noted)
			if !ok {
				return nil, false
			}
		case mOptions:
			if !isOptionOrFooter(d, raw) {
				return nil, false
			}
		}
	}
	if state != mOptions || !noted || len(list) == 0 || counted != len(list) {
		return nil, false
	}
	return list, true
}

// managedAfter reads one line after the list of settings: the "Only
// accept if" line, the summary or the first option. It returns the next
// state, the summary's total, whether the "Only accept if" line was
// read, and false when the line does not belong to a known layout.
func managedAfter(d Dialog, raw, l string, counted int, noted bool) (next managedState, total int, wasNoted, ok bool) {
	switch {
	case isOptionOrFooter(d, raw):
		return mOptions, counted, noted, counted >= 0
	case strings.HasPrefix(l, "Approving applies:"):
		m := reManagedApplies.FindStringSubmatch(l)
		if m == nil || counted >= 0 {
			return 0, 0, false, false
		}
		total := 0
		for part := range strings.SplitSeq(m[1], ", ") {
			c := reManagedCount.FindStringSubmatch(part)
			if c == nil {
				return 0, 0, false, false
			}
			n, err := strconv.Atoi(c[1])
			if err != nil || n < 1 || n > managedMaxCount {
				return 0, 0, false, false
			}
			total += n
		}
		return mAfter, total, noted, true
	case l == managedOnlyTelemetry || l == managedOnlyAny:
		// Exactly one, before the summary: a repeat, or one after the
		// summary, could be the rest of a setting's value.
		return mAfter, counted, true, !noted && counted < 0
	}
	return 0, 0, false, false // any other prose, a list or a heading
}

// isOptionOrFooter reports whether a dialog line is one of its option
// lines or its confirm footer.
func isOptionOrFooter(d Dialog, line string) bool {
	if reFooter.MatchString(line) {
		return true
	}
	t := strings.TrimSpace(line)
	if m := reCursor.FindStringSubmatch(line); m != nil {
		t = m[1]
	}
	t = strings.TrimSpace(reNumber.ReplaceAllString(t, ""))
	return slices.Contains(d.Options, t)
}

// compact is s without white space: a setting wrapped at a space or
// inside a URL compares equal to its configured line.
func compact(s string) string { return strings.Join(strings.Fields(s), "") }

// trustsManagedSettings reports whether every setting a managed-settings
// approval lists is one of c.TrustedSettings.
func (c Context) trustsManagedSettings(d Dialog) bool {
	if len(c.TrustedSettings) == 0 {
		return false
	}
	list, ok := managedSettings(d)
	if !ok {
		return false
	}
	for _, s := range list {
		if !slices.ContainsFunc(c.TrustedSettings, func(t string) bool { return compact(t) == compact(s) }) {
			return false
		}
	}
	return true
}
