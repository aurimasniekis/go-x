package markdown

import (
	"bytes"

	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// The limits are enforced inside the parser, on the blocks goldmark itself finds. A separate scan of the lines would
// have to agree with goldmark on every fence, container and blank line, and each disagreement would lift the limits.
//
// Each parser whose work can outgrow the body is wrapped:
//
//   - container: lists, quotes and footnotes stop opening past Limits.Markers, Limits.Indent and Limits.Footnotes.
//   - inline: links, footnote references, emphasis and bare URLs are off in a block that is over Limits.Brackets or
//     Limits.Delimiters.
//   - references and tables: a paragraph over Limits.Brackets or Limits.Cells stays a paragraph.
//
// What a wrapped parser refuses, goldmark reads as ordinary text.

// gm parses CommonMark with the GFM extensions and footnotes. The parsers and priorities are those of
// goldmark.DefaultParser, extension.GFM and extension.Footnote, listed here so that a parser added upstream is not
// used before its cost is known.
//
//nolint:gochecknoglobals // immutable after construction and safe for concurrent use
var gm = parser.NewParser(
	parser.WithBlockParsers(
		util.Prioritized(parser.NewSetextHeadingParser(), 100),
		util.Prioritized(parser.NewThematicBreakParser(), 200),
		util.Prioritized(container{parser.NewListParser()}, 300),
		util.Prioritized(parser.NewListItemParser(), 400), // opens only directly in a list
		util.Prioritized(parser.NewCodeBlockParser(), 500),
		util.Prioritized(parser.NewATXHeadingParser(), 600),
		util.Prioritized(parser.NewFencedCodeBlockParser(), 700),
		util.Prioritized(container{parser.NewBlockquoteParser()}, 800),
		util.Prioritized(parser.NewHTMLBlockParser(), 900),
		util.Prioritized(container{extension.NewFootnoteBlockParser()}, 999),
		util.Prioritized(parser.NewParagraphParser(), 1000),
	),
	parser.WithInlineParsers(
		util.Prioritized(extension.NewTaskCheckBoxParser(), 0),
		util.Prioritized(parser.NewCodeSpanParser(), 100),
		util.Prioritized(inline{extension.NewFootnoteParser()}, 101),
		util.Prioritized(inline{parser.NewLinkParser()}, 200),
		util.Prioritized(parser.NewAutoLinkParser(), 300),
		util.Prioritized(parser.NewRawHTMLParser(), 400),
		util.Prioritized(inline{parser.NewEmphasisParser()}, 500),
		util.Prioritized(inline{extension.NewStrikethroughParser()}, 500),
		util.Prioritized(inline{extension.NewLinkifyParser()}, 999),
	),
	parser.WithParagraphTransformers(
		util.Prioritized(references{}, 100),
		util.Prioritized(tables{}, 200),
	),
	parser.WithASTTransformers(
		util.Prioritized(extension.NewTableASTTransformer(), 0),
		util.Prioritized(extension.NewFootnoteASTTransformer(), 999),
	),
)

// boundsKey holds the *bounds of a parse in its parser.Context.
//
//nolint:gochecknoglobals // a constant key that goldmark makes at run time
var boundsKey = parser.NewContextKey()

// bounds is what one parse has used of its limits.
type bounds struct {
	lim Limits
	// line is the line on which the last container opened, and markers the number of containers opened on it.
	line, markers int
	// footnotes is the number of definitions accepted, cells the number of empty table cells added.
	footnotes, cells int
	// refused says that a footnote definition was refused, for whatever limit.
	refused bool
	// block is the block whose inline content is being parsed; noStyles and noLinks say that it is over
	// Limits.Delimiters and Limits.Brackets.
	block             gast.Node
	noStyles, noLinks bool
}

// parse parses a sanitized body within lim, which must have its defaults set.
func parse(src []byte, lim Limits) gast.Node {
	pc := parser.NewContext()
	pc.Set(boundsKey, &bounds{lim: lim})
	return parseContext(src, pc)
}

// parseContext parses with a context that holds the *bounds.
func parseContext(src []byte, pc parser.Context) gast.Node {
	return gm.Parse(text.NewReader(src), parser.WithContext(pc))
}

func boundsOf(pc parser.Context) *bounds {
	b, _ := pc.Get(boundsKey).(*bounds) // always set, see parseContext
	return b
}

// container bounds the nesting of a list, quote or footnote parser.
type container struct{ parser.BlockParser }

// Open implements parser.BlockParser.
func (c container) Open(parent gast.Node, reader text.Reader, pc parser.Context) (gast.Node, parser.State) {
	line, pos := reader.Position()
	column := reader.LineOffset() + pc.BlockIndent()
	// The wrapped parser always runs: the list parser resets state of its own in Open.
	node, state := c.BlockParser.Open(parent, reader, pc)
	if node == nil || boundsOf(pc).admit(node, line, column) {
		return node, state
	}
	reader.SetPosition(line, pos)
	return nil, parser.NoChildren
}

// admit reports whether a container may open at a column of a line, and counts it. A container starts at least one
// column to the right of the one around it, so the column bounds the nesting that builds up over many lines.
func (b *bounds) admit(node gast.Node, line, column int) bool {
	if line != b.line {
		b.line, b.markers = line, 0
	}
	_, footnote := node.(*east.Footnote)
	if b.markers >= b.lim.Markers || column > b.lim.Indent || footnote && b.footnotes >= b.lim.Footnotes {
		b.refused = b.refused || footnote
		return false
	}
	b.markers++
	if footnote {
		b.footnotes++
	}
	return true
}

// inline turns an inline parser off in blocks that hold too many of its characters.
type inline struct{ parser.InlineParser }

// Parse implements parser.InlineParser.
func (i inline) Parse(parent gast.Node, block text.Reader, pc parser.Context) gast.Node {
	if boundsOf(pc).literal(parent, block) {
		return nil
	}
	return i.InlineParser.Parse(parent, block, pc)
}

// CloseBlock implements parser.CloseBlocker, which the link parser needs.
func (i inline) CloseBlock(parent gast.Node, block text.Reader, pc parser.Context) {
	if c, ok := i.InlineParser.(parser.CloseBlocker); ok {
		c.CloseBlock(parent, block, pc)
	}
}

// literal reports whether the next character is only text because its block holds too many like it.
func (b *bounds) literal(parent gast.Node, block text.Reader) bool {
	if parent != b.block {
		b.block = parent
		b.noStyles = count(parent.Lines(), block.Source(), "*_~") > b.lim.Delimiters
		b.noLinks = count(parent.Lines(), block.Source(), "[") > b.lim.Brackets
	}
	switch block.Peek() {
	case '*', '_', '~': // bare e-mail addresses can start here too, and their search reads over these characters
		return b.noStyles
	case '[', ']', '!':
		return b.noLinks
	}
	return false
}

// count returns how many bytes of the lines are one of chars.
func count(lines *text.Segments, src []byte, chars string) int {
	n := 0
	for i := range lines.Len() {
		line := lines.At(i)
		for j := range len(chars) {
			n += bytes.Count(src[line.Start:line.Stop], []byte{chars[j]})
		}
	}
	return n
}

// references finds link reference definitions, except in a paragraph with too many brackets or with a footnote
// definition that was refused: "[^1]: text" would define a link named "^1", and vanish.
type references struct{}

// Transform implements parser.ParagraphTransformer.
func (references) Transform(node *gast.Paragraph, reader text.Reader, pc parser.Context) {
	b, lines, src := boundsOf(pc), node.Lines(), reader.Source()
	if count(lines, src, "[") > b.lim.Brackets {
		return
	}
	for i := 0; b.refused && i < lines.Len(); i++ {
		line := lines.At(i)
		if bytes.HasPrefix(util.TrimLeftSpace(src[line.Start:line.Stop]), []byte("[^")) {
			return
		}
	}
	parser.LinkReferenceParagraphTransformer.Transform(node, reader, pc)
}

// tables makes tables of paragraphs, except where that takes too many empty cells.
type tables struct{}

// Transform implements parser.ParagraphTransformer.
func (tables) Transform(node *gast.Paragraph, reader text.Reader, pc parser.Context) {
	b := boundsOf(pc)
	empty := emptyCells(node.Lines(), reader.Source())
	if b.cells+empty > b.lim.Cells {
		return
	}
	next := node.NextSibling()
	extension.NewTableParagraphTransformer().Transform(node, reader, pc)
	if node.Parent() == nil || node.NextSibling() != next {
		b.cells += empty
	}
}

// emptyCells returns the number of cells that goldmark adds to fill the short rows of a table in the lines. The result
// can be too low: rowCells counts escaped pipes as cells, so each two bytes of the body can lower it by one cell.
// It does not work out which line is the delimiter row: it starts at the first that could be one and takes the widest.
func emptyCells(lines *text.Segments, src []byte) int {
	cols, first := 0, 0
	for i := 1; i < lines.Len(); i++ {
		line := lines.At(i)
		if s := src[line.Start:line.Stop]; mayDelimit(s) {
			cols = max(cols, rowCells(s))
			if first == 0 {
				first = i
			}
		}
	}
	if first == 0 {
		return 0
	}
	empty := 0
	for i := first + 1; i < lines.Len(); i++ {
		line := lines.At(i)
		empty += max(0, cols-rowCells(src[line.Start:line.Stop]))
	}
	return empty
}

// mayDelimit reports whether a line holds only what a table's delimiter row can hold.
func mayDelimit(line []byte) bool {
	for _, c := range line {
		if c != '-' && c != '|' && c != ':' && !util.IsSpace(c) {
			return false
		}
	}
	return true
}

// rowCells returns the number of cells written in a table row. It counts escaped pipes too, so it is too high by at
// most one cell per two bytes.
func rowCells(line []byte) int {
	line = util.TrimLeftSpace(util.TrimRightSpace(line))
	line = bytes.TrimPrefix(line, []byte("|"))
	line = bytes.TrimSuffix(line, []byte("|"))
	return bytes.Count(line, []byte("|")) + 1
}
