package dialog

import "regexp"

// The IDs of the entries in [DefaultRegistry], for Classifier.Answer and
// to compare with Result.ID.
const (
	// IDThemePicker is the first-run theme picker.
	IDThemePicker = "theme_picker"
	// IDAddDirTrust is the trust question for a directory passed with
	// --add-dir.
	IDAddDirTrust = "add_dir_trust"
	// IDCodeModeOptIn is the experimental Code Mode opt-in.
	IDCodeModeOptIn = "code_mode_optin"
	// IDAutoModeEnvOnboarding is auto mode's "Teach auto mode about your
	// environment?" question.
	IDAutoModeEnvOnboarding = "auto_mode_env_onboarding"
	// IDManagedSettings is the approval of an organization's managed
	// settings.
	IDManagedSettings = "managed_settings"
	// IDLSPPluginRecommendation is the offer to install an LSP plugin.
	IDLSPPluginRecommendation = "lsp_plugin_recommendation"
)

// CodeModeEnv is the environment variable (set in the settings' env)
// that turns Claude Code's experimental Code Mode on. A session started
// with it asks the Code Mode opt-in question; set Context.CodeMode when
// it is set.
const CodeModeEnv = "CLAUDE_CODE_EXPERIMENTAL_CODE_MODE"

// themeDefault is the theme picker's default option, the one the
// registry selects.
const themeDefault = "Auto (match terminal)"

// The options of the LSP plugin recommendation. "Not now" reads "No, not
// now" in 2.1.317 and "Not now" in 2.1.336.
const (
	lspYes       = "Yes, install"
	lspNotNow    = "Not now"
	lspNotNowOld = "No, not now"
	lspNever     = "Never for this plugin"
	lspDisable   = "Disable all LSP recommendations"
)

// DefaultRegistry returns the dialogs this package recognizes, in a new
// slice the caller may change. Every entry's answer grants nothing the
// caller did not already set up, and the never-answer list is checked
// before any entry, so no entry answers a permission, login or
// credential prompt.
//
//   - [IDThemePicker] (from 2.1.316): selects "Auto (match terminal)".
//   - [IDAddDirTrust] (from 2.1.326): "Yes, add it" only for a directory
//     in Context.Dirs; any other directory is declined.
//   - [IDCodeModeOptIn] (from 2.1.325): "Yes" when Context.CodeMode is
//     set, "No, start without it" otherwise.
//   - [IDAutoModeEnvOnboarding] (from 2.1.317): "Not now", the one
//     choice that starts nothing and stores only a snooze.
//   - [IDManagedSettings] (from 2.1.323): "Yes, I trust these settings"
//     only when every setting it lists is in Context.TrustedSettings and
//     the dialog has exactly the known layout; declined otherwise.
//   - [IDLSPPluginRecommendation] (from 2.1.317, two wordings): "Not
//     now", which installs and stores nothing.
//
// Screen texts were read from Claude Code 2.1.316 to 2.1.336. Claude
// Code changes its dialogs between releases: a changed dialog no longer
// matches and is reported as [Unknown], never answered by guess.
func DefaultRegistry() []Entry {
	return []Entry{
		{
			// The first-run theme picker (a fresh config directory). Only
			// the picker's own layout matches: a weak block of options
			// that offers the dark and light styles.
			ID: IDThemePicker, MinVersion: "2.1.316",
			Text:   []string{"Choose the text style that looks best with your terminal"},
			Answer: answerTheme,
		},
		{
			// "Adding a new directory:" for an untrusted --add-dir.
			ID: IDAddDirTrust, MinVersion: "2.1.326",
			Text:    []string{"Adding a new directory:", "This session hasn't worked here before"},
			Options: []string{"No, exit", "Yes, add it"},
			Answer:  answerAddDir,
		},
		{
			ID: IDCodeModeOptIn, MinVersion: "2.1.325",
			Text:    []string{"Code Mode (experimental)", "start without it"},
			Options: []string{"No, start without it", "Yes, turn on Code Mode"},
			Answer:  answerCodeMode,
		},
		lspEntry(lspNotNowOld),
		lspEntry(lspNotNow),
		{
			// Never "Yes" (it starts an interactive flow that scans
			// sessions and the repository) or "Don't show again" (it
			// writes the configuration).
			ID: IDAutoModeEnvOnboarding, MinVersion: "2.1.317",
			Text:    []string{"Teach auto mode about your environment?"},
			Options: []string{"Yes ✔", "Not now", "Don't show again"}, // the default option carries a check mark
			Answer:  selectAnswer("Not now", "not_now"),
		},
		{
			// Three lines of its own text are on the never-answer list
			// ("approval", "Approving"): the title, the list heading and
			// the summary. They are exempt in full; a listed word anywhere
			// else (in a setting, say) still blocks it.
			ID: IDManagedSettings, MinVersion: "2.1.323",
			Text:        []string{managedTitle},
			Options:     []string{managedYes, managedNo},
			NeverExempt: []*regexp.Regexp{reManagedTitle, reManagedHeader, reManagedApplies},
			Answer:      answerManaged,
		},
	}
}

// lspEntry is the LSP plugin recommendation entry for one wording of its
// "not now" option; the Options check tells the two apart. Never "Yes"
// (it installs a plugin), "Never" or "Disable" (they write the
// configuration).
func lspEntry(notNow string) Entry {
	return Entry{
		ID: IDLSPPluginRecommendation, MinVersion: "2.1.317",
		Text:    []string{"LSP plugin recommendation"},
		Options: []string{lspYes, notNow, lspNever, lspDisable},
		Answer:  selectAnswer(notNow, "not_now"),
	}
}

// selectAnswer answers by selecting the option starting with prefix,
// recorded as choice.
func selectAnswer(prefix, choice string) func(Dialog, Context) (Answer, bool) {
	return func(d Dialog, _ Context) (Answer, bool) {
		keys, ok := d.Select(prefix)
		return Answer{Choice: choice, Keys: keys}, ok
	}
}

func answerTheme(d Dialog, _ Context) (Answer, bool) {
	if !d.Weak || !d.hasOptions(themeDefault, "Dark mode", "Light mode") {
		return Answer{}, false
	}
	keys, ok := d.Select(themeDefault)
	return Answer{Choice: "default", Keys: keys}, ok
}

func answerAddDir(d Dialog, c Context) (Answer, bool) {
	variants, ok := d.betweenVariants("Adding a new directory:", "This session hasn't worked here before")
	if !ok {
		return Answer{}, false
	}
	// Fail closed: every reading of the wrapped path must be provisioned.
	for _, dir := range variants {
		if !c.Provisioned(dir) {
			return Answer{}, false
		}
	}
	keys, ok := d.Select("Yes, add it")
	return Answer{Choice: "yes", Keys: keys}, ok
}

func answerCodeMode(d Dialog, c Context) (Answer, bool) {
	if c.CodeMode {
		return selectAnswer("Yes, turn on Code Mode", "yes")(d, c)
	}
	return selectAnswer("No, start without it", "no")(d, c)
}

func answerManaged(d Dialog, c Context) (Answer, bool) {
	if !c.trustsManagedSettings(d) {
		return Answer{}, false
	}
	return selectAnswer(managedYes, "yes")(d, c)
}
