package tgmarkdown_test

import (
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck,nolintlint // telegram is deprecated (only in the workspace); tgmarkdown moves to telegram/bot in the follow-up move PR
	"github.com/aurimasniekis/go-x/tgmarkdown"
)

// Parse a Markdown body once and render it to plain text plus entities. Offsets
// and lengths count UTF-16 code units, so the emoji before the bold text
// moves it two units, not one.
func Example() {
	doc := tgmarkdown.Parse("😀 **bold** and [a link](https://example.com)")
	msg := doc.Render(tgmarkdown.Options{})
	for _, part := range msg.Parts {
		fmt.Println(part.Text)
		for _, e := range part.Entities {
			fmt.Printf("%s offset=%d length=%d url=%q\n", e.Type, e.Offset, e.Length, e.URL)
		}
	}
	// Output:
	// 😀 bold and a link
	// bold offset=3 length=4 url=""
	// text_link offset=12 length=6 url="https://example.com"
}

// Options.Links decides which URLs may become links. This policy rewrites
// attachment references to download URLs and falls back to the default
// allowlist (http, https and mailto) for everything else; a refused link is
// shown as its text.
func ExampleOptions_links() {
	links := func(raw string) (string, bool) {
		if id, ok := strings.CutPrefix(raw, "attachment://"); ok {
			return "https://files.example.com/" + id, true
		}
		return tgmarkdown.AllowedURL(raw)
	}
	md := "![chart](attachment://42) [bad](javascript:alert(1)) [ok](https://example.com)"
	msg := tgmarkdown.Parse(md).Render(tgmarkdown.Options{Links: links})
	fmt.Println(msg.Parts[0].Text)
	for _, e := range msg.Parts[0].Entities {
		fmt.Println(e.URL)
	}
	// Output:
	// 🖼 chart bad ok
	// https://files.example.com/42
	// https://example.com
}

// A long body is split at block boundaries into at most MaxParts messages of
// at most Limit UTF-16 units. When the body does not fit, Truncated is set and
// the last part ends with the Continue line.
func ExampleDocument_Render_split() {
	body := strings.Repeat("First paragraph.\n\n", 3) + strings.Repeat("Second paragraph.\n\n", 6)
	msg := tgmarkdown.Parse(body).Render(tgmarkdown.Options{Limit: 64, MaxParts: 2, Continue: "(continued)"})
	for i, part := range msg.Parts {
		fmt.Printf("part %d (%d units): %q\n", i+1, tgmarkdown.UTF16Len(part.Text), part.Text)
	}
	fmt.Println("truncated:", msg.Truncated)
	// Output:
	// part 1 (52 units): "First paragraph.\n\nFirst paragraph.\n\nFirst paragraph."
	// part 2 (49 units): "Second paragraph.\n\nSecond paragraph.\n\n(continued)"
	// truncated: true
}

// Part.CodeBlocks lists the code blocks that start in a message, so a caller
// can add a button to the message that shows a diagram.
func ExampleDocument_CodeBlocks() {
	doc := tgmarkdown.Parse("text\n\n```mermaid\ngraph TD\n```")
	blocks := doc.CodeBlocks()
	for _, i := range doc.Render(tgmarkdown.Options{}).Parts[0].CodeBlocks {
		fmt.Println(blocks[i].Lang)
	}
	// Output: mermaid
}

// FromEntities converts a message received from Telegram back to Markdown,
// escaping the metacharacters of plain text.
func ExampleFromEntities() {
	text := "2 * 3 is bold"
	entities := []telegram.MessageEntity{{Type: "bold", Offset: 8, Length: 5}}
	fmt.Println(tgmarkdown.FromEntities(text, entities))
	// Output: 2 \* 3 is **bold**
}

// UTF16Len counts the units Telegram uses for limits and offsets.
func ExampleUTF16Len() {
	fmt.Println(len("😀"), tgmarkdown.UTF16Len("😀"))
	// Output: 4 2
}

// WithLimits tightens the caps Parse applies to hostile input.
func ExampleWithLimits() {
	doc := tgmarkdown.Parse(strings.Repeat("x", 100), tgmarkdown.WithLimits(tgmarkdown.Limits{Source: 10}))
	fmt.Println(doc.Truncated)
	// Output: true
}
