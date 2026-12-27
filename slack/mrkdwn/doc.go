// Package mrkdwn converts Markdown to Slack mrkdwn and back, for text that
// nobody vouches for: whatever a model or a user writes, the result cannot
// notify anybody.
//
// Slack reads a control sequence such as <@U123>, <!channel> or
// <url|label> only where a literal "<" starts it, and shows "&lt;" as a plain
// "<". The only "<" that [FromMarkdown] writes starts a link that it built
// itself from an allowed URL; every "<", ">" and "&" of the input, in text,
// link labels, code spans and code blocks alike, is written as an escape.
// The guarantee holds for how the message text is read, not for options the
// sender adds: do not send with parse=full or link_names, and set verbatim on
// Block Kit mrkdwn text objects, or plain "@here" and "@name" may be turned
// into mentions. chat.update needs parse=none, as its default differs.
//
// # Entry points
//
//   - [FromMarkdown] converts Markdown (CommonMark, the GFM extensions and
//     footnotes) to mrkdwn.
//   - [Escape] makes plain text safe to put into mrkdwn.
//   - [Split] cuts mrkdwn into messages of a bounded length without cutting a
//     link or an escape.
//   - [ToMarkdown] converts the text of a received Slack message to Markdown,
//     with names for user, channel and user group mentions.
//
// The package does no I/O and knows no Slack client: send the returned strings
// with any client.
//
// # Zero values and concurrency
//
// There is nothing to construct or configure. All functions are safe for
// concurrent use; the function passed to [ToMarkdown] is called on the
// caller's goroutine. The package has no global state and no logging.
package mrkdwn
