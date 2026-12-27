package markdown

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/telegram/bot"
)

func ent(typ string, off, n int) bot.MessageEntity {
	return bot.MessageEntity{Type: typ, Offset: off, Length: n}
}

func TestFromEntitiesFromEntities(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text string
		ents       []bot.MessageEntity
		want       string
	}{
		{
			"plain escapes", `a*b_c [d] <e> ~f~ |g| h\i &amp; ` + "`j`", nil,
			`a\*b\_c \[d\] \<e\> \~f\~ \|g\| h\\i \&amp; ` + "\\`j\\`",
		},
		{
			"line starts", "# h\n- l\n+ p\n= s\n1. n\n12) m\n> q\nok 1. mid", nil,
			"\\# h\\\n\\- l\\\n\\+ p\\\n\\= s\\\n1\\. n\\\n12\\) m\\\n\\> q\\\nok 1. mid",
		},
		{"leading spaces", "    code?\n\tx", nil, "&#32;&#32;&#32;&#32;code?\\\n&#9;x"},
		{"paragraphs", "a\n\nb\n\n\nc", nil, "a\n\nb\n\nc"},
		{
			"bold italic strike", "bold it st",
			[]bot.MessageEntity{ent("bold", 0, 4), ent("italic", 5, 2), ent("strikethrough", 8, 2)},
			"**bold** *it* ~~st~~",
		},
		{"nested", "bold italic", []bot.MessageEntity{ent("bold", 0, 11), ent("italic", 5, 6)}, "**bold *italic***"},
		{"whitespace outside delimiters", "a bold b", []bot.MessageEntity{ent("bold", 1, 6)}, "a **bold** b"},
		{"code", "x a`b y", []bot.MessageEntity{ent("code", 2, 3)}, "x ``a`b`` y"},
		{"code with edge backtick", "`x", []bot.MessageEntity{ent("code", 0, 2)}, "`` `x ``"},
		{
			"pre", "see\nfunc() {}\nend",
			[]bot.MessageEntity{{Type: "pre", Offset: 4, Length: 9, Language: "go"}},
			"see\n```go\nfunc() {}\n```\nend",
		},
		{
			"pre with fence inside", "```x```",
			[]bot.MessageEntity{{Type: "pre", Offset: 0, Length: 7, Language: "bad lang"}},
			"````bad\n```x```\n````",
		},
		{
			"text link", "click here",
			[]bot.MessageEntity{{Type: "text_link", Offset: 6, Length: 4, URL: "https://example.com/a)b"}},
			"click [here](<https://example.com/a)b>)",
		},
		{
			"refused link", "click here",
			[]bot.MessageEntity{{Type: "text_link", Offset: 6, Length: 4, URL: "javascript:alert(1)"}},
			"click here",
		},
		{"tg link", "user", []bot.MessageEntity{{Type: "text_link", Offset: 0, Length: 4, URL: "tg://user?id=1"}}, "user"},
		{
			"url", "go https://example.com/a_b now",
			[]bot.MessageEntity{ent("url", 3, 23)},
			"go [https://example.com/a\\_b](<https://example.com/a_b>) now",
		},
		{"url without scheme", "example.com", []bot.MessageEntity{ent("url", 0, 11)}, "example.com"},
		{"email", "a@example.com", []bot.MessageEntity{ent("email", 0, 13)}, "[a@example.com](<mailto:a@example.com>)"},
		{"mention", "hi @some_bot", []bot.MessageEntity{ent("mention", 3, 9)}, "hi [@some\\_bot](<https://t.me/some_bot>)"},
		{"spoiler underline plain", "secret under", []bot.MessageEntity{ent("spoiler", 0, 6), ent("underline", 7, 5)}, "secret under"},
		{"custom emoji", "hi 😀", []bot.MessageEntity{{Type: "custom_emoji", Offset: 3, Length: 2, CustomEmojiID: "1"}}, "hi 😀"},
		{"text mention", "Bob", []bot.MessageEntity{ent("text_mention", 0, 3)}, "Bob"},
		{"hashtag and command", "#tag /start", []bot.MessageEntity{ent("hashtag", 0, 4), ent("bot_command", 5, 6)}, "\\#tag /start"},
		{
			"blockquote", "intro\nquoted line\nsecond\nafter",
			[]bot.MessageEntity{ent("blockquote", 6, 18)},
			"intro\n> quoted line\\\n> second\n\nafter",
		},
		{"expandable quote", "q", []bot.MessageEntity{ent("expandable_blockquote", 0, 1)}, "> q"},
		{"pre in quote", "a\ncode", []bot.MessageEntity{ent("blockquote", 0, 6), {Type: "pre", Offset: 2, Length: 4}}, "> a\n> ```\n> code\n> ```"},
		{"hard break in bold", "a\nb", []bot.MessageEntity{ent("bold", 0, 3)}, "**a\\\nb**"},
		{"paragraph in bold", "a\n\nb", []bot.MessageEntity{ent("bold", 0, 4)}, "**a\\\nb**"},
		{"control characters", "a\x00b\x1bc", nil, "a b c"},
		{"C1 control characters", "a\xc2\x85b", nil, "a b"},
		{"line separators", "a\xe2\x80\xa8# b\xe2\x80\xa9- c", nil, "a\\\n\\# b\\\n\\- c"},
		{"adjacent code", "ab*c*", []bot.MessageEntity{ent("code", 0, 1), ent("code", 1, 1), ent("code", 2, 3)}, "`ab*c*`"},
		{"adjacent code with backticks", "a`b", []bot.MessageEntity{ent("code", 0, 2), ent("code", 2, 1)}, "``a`b``"},
		{"code of a control character", "\xc2\x85 *x*", []bot.MessageEntity{ent("code", 0, 1)}, "` ` \\*x\\*"},
		{"backtick around a control character", "`\xc2\x85`*x*", []bot.MessageEntity{ent("code", 0, 6)}, "`` ` `*x* ``"},
		{"code of a space in bold beside code", " b", []bot.MessageEntity{ent("bold", 0, 1), ent("code", 0, 1), ent("code", 1, 1)}, "` b`"},
		{"backtick beside code", "`a`", []bot.MessageEntity{ent("code", 1, 1)}, "\\``a`\\`"},
		{"backtick in a name", "a`b", []bot.MessageEntity{ent("text_mention", 0, 3)}, "a\\`b"},
		{"style in itself", "x\ny", []bot.MessageEntity{ent("strikethrough", 0, 1), ent("strikethrough", 0, 1)}, "~~x~~\\\ny"},
		{"pre after spaces", " *x*\n\n*y*", []bot.MessageEntity{ent("pre", 1, 8)}, "&#32;\n```\n*x*\n\n*y*\n```"},
		{"quote after a space", " x", []bot.MessageEntity{ent("blockquote", 1, 1)}, "&#32;\n> x"},
		{
			"exclamation mark before a link", "hi!x",
			[]bot.MessageEntity{{Type: "text_link", Offset: 3, Length: 1, URL: "https://example.com"}},
			"hi\\![x](<https://example.com>)",
		},
		{
			"exclamation mark ending an entity before a link", "hi!x",
			[]bot.MessageEntity{ent("spoiler", 0, 3), {Type: "text_link", Offset: 3, Length: 1, URL: "https://example.com"}},
			"hi\\![x](<https://example.com>)",
		},
		{
			"exclamation mark ending a name before a mention", "Bob!@some_bot",
			[]bot.MessageEntity{ent("text_mention", 0, 4), ent("mention", 4, 9)},
			"Bob\\![@some\\_bot](<https://t.me/some_bot>)",
		},
		{
			"exclamation mark ending a refused link before a url", "a!https://example.com",
			[]bot.MessageEntity{{Type: "text_link", Offset: 0, Length: 2, URL: "tg://user?id=1"}, ent("url", 2, 19)},
			"a\\![https://example.com](<https://example.com>)",
		},
		{
			"backslash and exclamation mark before an e-mail address", `\!a@example.com`,
			[]bot.MessageEntity{ent("email", 2, 13)},
			`\\\![a@example.com](<mailto:a@example.com>)`,
		},
		{
			"exclamation mark in bold before a link", "a!x",
			[]bot.MessageEntity{ent("bold", 0, 2), {Type: "text_link", Offset: 2, Length: 1, URL: "https://example.com"}},
			"**a!**[x](<https://example.com>)",
		},
		{
			"exclamation marks elsewhere", "!a! b!\nx!",
			[]bot.MessageEntity{{Type: "text_link", Offset: 7, Length: 2, URL: "https://example.com"}},
			"!a! b!\\\n[x!](<https://example.com>)",
		},
		{
			"mention after text", "x@some_bot",
			[]bot.MessageEntity{ent("mention", 1, 9)},
			"x[@some\\_bot](<https://t.me/some_bot>)",
		},
		{"list number in two runs", "1. # x", []bot.MessageEntity{ent("mention", 1, 5)}, "1\\. # x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := FromEntities(tc.text, tc.ents); got != tc.want {
				t.Fatalf("Markdown = %q\n           want %q", got, tc.want)
			}
		})
	}
}

func TestFromEntitiesMalformedEntities(t *testing.T) {
	t.Parallel()
	text := "hello 😀 world"
	for _, tc := range []struct {
		name string
		ents []bot.MessageEntity
		want string
	}{
		{"negative offset", []bot.MessageEntity{ent("bold", -1, 3)}, "hello 😀 world"},
		{"zero length", []bot.MessageEntity{ent("bold", 0, 0)}, "hello 😀 world"},
		{"negative length", []bot.MessageEntity{ent("bold", 2, -5)}, "hello 😀 world"},
		{"past the end", []bot.MessageEntity{ent("bold", 100, 3)}, "hello 😀 world"},
		{"length past the end", []bot.MessageEntity{ent("bold", 9, 100)}, "hello 😀 **world**"},
		{"huge length", []bot.MessageEntity{ent("bold", 0, 1<<62)}, "**hello 😀 world**"},
		{"start in a surrogate pair", []bot.MessageEntity{ent("bold", 7, 1)}, "hello **😀** world"},
		{"end in a surrogate pair", []bot.MessageEntity{ent("bold", 6, 1)}, "hello **😀** world"},
		{"overlap", []bot.MessageEntity{ent("bold", 0, 5), ent("italic", 3, 8)}, "**hello** 😀 world"},
		{"same range", []bot.MessageEntity{ent("bold", 0, 5), ent("italic", 0, 5)}, "***hello*** 😀 world"},
		{"code contains nothing", []bot.MessageEntity{ent("code", 0, 5), ent("bold", 1, 2)}, "`hello` 😀 world"},
		{
			"nested links",
			[]bot.MessageEntity{{Type: "text_link", Offset: 0, Length: 11, URL: "https://a.example"}, {Type: "text_link", Offset: 0, Length: 5, URL: "https://b.example"}},
			"[hello 😀 wo](<https://a.example>)rld",
		},
		{"quote in bold", []bot.MessageEntity{ent("bold", 0, 14), ent("blockquote", 0, 5)}, "**hello 😀 world**"},
		{"nested quotes", []bot.MessageEntity{ent("blockquote", 0, 14), ent("blockquote", 6, 2)}, "> hello 😀 world"},
		{"unknown type", []bot.MessageEntity{ent("future_thing", 0, 5)}, "hello 😀 world"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := FromEntities(text, tc.ents); got != tc.want {
				t.Fatalf("Markdown = %q, want %q", got, tc.want)
			}
		})
	}
	// Too many entities: only the first maxInboundEntities are read.
	many := make([]bot.MessageEntity, maxInboundEntities+100)
	long := strings.Repeat("ab", len(many))
	for i := range many {
		many[i] = ent("bold", 2*i, 1)
	}
	if got := FromEntities(long, many); strings.Count(got, "**") != 2*maxInboundEntities {
		t.Fatalf("%d bold markers", strings.Count(got, "**")/2)
	}
}

// TestFromEntitiesRoundTrip renders Markdown to entities, converts them back, and renders again: the text and entities
// must be the same. It runs over the goldens that convert cleanly. Lists and tables come back as their text (the
// entity form has no structure to give back); a code block inside a quote, and details (an expandable quote after a
// bold summary), come back with a blank line more and as a plain quote.
func TestFromEntitiesRoundTrip(t *testing.T) {
	t.Parallel()
	sources := []string{
		"plain *it* **bold** ~~st~~ `code` [link](https://example.com/x_y)",
		"Escapes \\* \\_ \\[x\\] <tag> & &amp; | ~ # not heading",
		"# Heading\n\npara one\nstill one\n\npara two",
		"> quoted **bold** text\n\nafter",
		"```go\nfunc() {\n\treturn\n}\n```\n\nafter code",
		"Emoji 😀 **bold 👍🏽** *ZWJ 👩\u200d💻* `𝒸ℴ𝒹ℯ` [🔗](https://example.com)",
		"1. not a list\n- not a list either",
		"x `a``b` y ``` `` ``` z",
		"a **b `c` d** e",
	}
	for _, name := range []string{"basic.md", "unicode.md", "html.md", "attachments.md", "footnotes.md", "links.md", "code.md"} {
		b, err := os.ReadFile(filepath.Join("testdata", "golden", name))
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, string(b))
	}
	for i, src := range sources {
		first := Parse(src).Render(Options{})
		if len(first.Parts) != 1 {
			t.Fatalf("source %d: %d parts", i, len(first.Parts))
		}
		p := first.Parts[0]
		md := FromEntities(p.Text, p.Entities)
		again := Parse(md).Render(Options{})
		if len(again.Parts) != 1 || again.Parts[0].Text != p.Text || !reflect.DeepEqual(again.Parts[0].Entities, p.Entities) {
			t.Errorf("source %d does not round-trip:\nfirst  %q %+v\nmd     %q\nsecond %+v", i, p.Text, p.Entities, md, again.Parts)
		}
	}
}
