package mrkdwn

import "strings"

// Escape returns text with "&", "<" and ">" written as "&amp;", "&lt;" and
// "&gt;", as Slack requires for literal characters, so that no part of it is
// read as a mention, a special mention, a date or a link. Invalid UTF-8
// becomes U+FFFD.
//
// Slack has no escape for its formatting characters, so "*", "_", "~" and
// backticks in text can still format it. Plain "@here" or "@name" stays plain
// text only when the message is sent without parse=full and link_names.
func Escape(text string) string {
	return escape(strings.ToValidUTF8(text, "�"))
}

// Building a Replacer costs far more than using one, and these two are used for every piece of text. A Replacer is
// safe for concurrent use.
//
//nolint:gochecknoglobals // immutable after construction
var (
	escaper   = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	unescaper = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">")
)

func escape(s string) string { return escaper.Replace(s) }
