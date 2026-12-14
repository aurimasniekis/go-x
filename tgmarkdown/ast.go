package tgmarkdown

// Document is a parsed body: a small AST that is independent of goldmark's.
// Parse returns it; Render turns it into Telegram messages. A Document is
// immutable after Parse, so it is safe for concurrent use by multiple
// goroutines as long as nobody modifies its exported fields.
type Document struct {
	// Blocks are the top-level blocks.
	Blocks []Block
	// Footnotes holds the footnote definitions in reference order;
	// FootnoteRef.N indexes them from 1.
	Footnotes [][]Block
	// Truncated reports that the source was longer than Limits.Source and
	// only its start was parsed.
	Truncated bool
}

// Block is a block-level node.
type Block interface{ block() }

// Inline is an inline node.
type Inline interface{ inline() }

type (
	// Paragraph is a run of inline content.
	Paragraph struct{ Inlines []Inline }
	// Heading is a heading of Level 1-6.
	Heading struct {
		Level   int
		Inlines []Inline
	}
	// CodeBlock is fenced or indented code. Lang is the sanitized info-string
	// language, lower case, possibly empty.
	CodeBlock struct{ Lang, Text string }
	// Quote is a block quotation.
	Quote struct{ Blocks []Block }
	// List is an ordered or unordered list. Start is the first number of an
	// ordered list.
	List struct {
		Ordered bool
		Start   int
		Items   []ListItem
	}
	// Table is a GFM table; every row has len(Align) cells.
	Table struct {
		Align  []Align
		Header []Cell
		Rows   [][]Cell
	}
	// Rule is a thematic break.
	Rule struct{}
	// Details is a <details> element: a summary that is always shown and
	// content that is folded.
	Details struct {
		Summary []Inline
		Blocks  []Block
	}
)

// ListItem is one item of a List; Task items have a checkbox.
type ListItem struct {
	Task, Checked bool
	Blocks        []Block
}

// Cell is the inline content of one table cell.
type Cell []Inline

// Align is a table column's alignment.
type Align uint8

// Column alignments.
const (
	AlignNone Align = iota
	AlignLeft
	AlignCenter
	AlignRight
)

// Style is an inline text style.
type Style uint8

// Inline styles.
const (
	Bold Style = iota + 1
	Italic
	Strike
)

type (
	// Text is literal text.
	Text string
	// Break is a hard line break.
	Break struct{}
	// Styled is text with a style.
	Styled struct {
		Style    Style
		Children []Inline
	}
	// Code is an inline code span.
	Code string
	// Link is a link. URL is the destination as written (after Markdown
	// unescaping), not yet checked: Render passes it through Options.Links.
	Link struct {
		URL      string
		Children []Inline
	}
	// Image is a Markdown image. Telegram messages cannot show inline images,
	// so Render writes the alt text with an image mark, as a link when
	// Options.Links accepts URL. A reference such as an attachment scheme is
	// what Options.Links can rewrite or refuse.
	Image struct{ URL, Alt string }
	// FootnoteRef is a reference to Document.Footnotes[N-1]; N is 0 when the
	// definition is missing.
	FootnoteRef struct{ N int }
)

func (Paragraph) block() {}
func (Heading) block()   {}
func (CodeBlock) block() {}
func (Quote) block()     {}
func (List) block()      {}
func (Table) block()     {}
func (Rule) block()      {}
func (Details) block()   {}

func (Text) inline()         {}
func (Break) inline()        {}
func (Styled) inline()       {}
func (Code) inline()         {}
func (Link) inline()         {}
func (Image) inline()        {}
func (*FootnoteRef) inline() {}

// CodeBlocks returns the code blocks of the document in rendering order
// (body first, then footnotes). Part.CodeBlocks indexes this list, so a caller
// can attach, for example, a button to the message that shows a diagram.
func (d *Document) CodeBlocks() []CodeBlock {
	var out []CodeBlock
	var walk func(bs []Block)
	walk = func(bs []Block) {
		for _, b := range bs {
			switch b := b.(type) {
			case CodeBlock:
				out = append(out, b)
			case Quote:
				walk(b.Blocks)
			case Details:
				walk(b.Blocks)
			case List:
				for _, it := range b.Items {
					walk(it.Blocks)
				}
			}
		}
	}
	walk(d.Blocks)
	for _, fn := range d.Footnotes {
		walk(fn)
	}
	return out
}
