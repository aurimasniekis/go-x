// Package tgmarkdown turns Markdown into Telegram message entities and
// Telegram messages back into Markdown.
//
// Deprecated: moved to github.com/aurimasniekis/go-x/telegram/markdown; this
// module gets no further updates. Existing code keeps compiling against this
// module, but new work should use telegram/markdown, which has the same API.
//
// Markdown is parsed with goldmark (CommonMark plus the GFM extensions and
// footnotes) into this package's own small AST, a [Document]. Telegram
// structures are built from that AST only: Telegram's MarkdownV2 or HTML parse
// modes are never fed untrusted text, so there is no escaping class of bugs on
// the way out. The result is plain text plus [telegram.MessageEntity] values
// whose offsets and lengths are counted in UTF-16 code units, as Telegram
// requires (see [UTF16Len]).
//
// # Entry points
//
//   - [Parse] reads a Markdown body into a [Document]. It never fails: any
//     input becomes a document, after the hostile-input caps of [Limits]
//     (configured with [WithLimits]) are applied.
//   - [Document.Render] produces a [Message]: at most [Options.MaxParts]
//     parts of at most [Options.Limit] UTF-16 units each, cut at block
//     boundaries where possible. An entity that crosses a cut is clipped into
//     both parts, so a code block split in the middle continues as a code
//     block. A body that does not fit ends with the [Options.Continue] line
//     and sets [Message.Truncated].
//   - [Options.Links] is the link policy. By default [AllowedURL] keeps only
//     http, https and mailto links; everything else is shown as its text. A
//     custom function can refuse more or rewrite destinations, for example to
//     map attachment references of the application to download URLs.
//   - [FromEntities] converts a received text with entities back into
//     Markdown, escaping the metacharacters of plain runs and ignoring
//     malformed entities.
//
// # Rendering
//
// Headings become bold lines, lists use bullets, numbers and task boxes,
// block quotes become blockquote entities (expandable when long), fenced code
// becomes a pre entity with its language, tables become monospace text when
// they fit [Options.TableWidth], footnotes are listed after a rule, raw HTML is
// reduced to its text and a details element becomes a bold summary and an
// expandable quote. Telegram cannot show inline images: an image is written as
// its alt text after an image mark, as a link when [Options.Links] accepts its
// destination. [Part.CodeBlocks] reports which code blocks start in which
// part, so a caller can add buttons (for example for diagrams).
//
// # Concurrency
//
// A [Document] is immutable after [Parse], and [Document.Render], [Parse],
// [FromEntities], [AllowedURL] and [UTF16Len] are safe for concurrent use. The
// package has no global state, no logging and no I/O. Zero values are useful:
// the zero [Options] and [Limits] select the documented defaults.
package tgmarkdown
