package spa

import (
	"strings"
	"testing"
)

func TestParseShell(t *testing.T) {
	t.Parallel()
	const n = "N0nce"
	tests := []struct {
		name string
		meta string
		in   string
		want string
	}{
		{"no tags", "", "<p>hi</p>", "<p>hi</p>"},
		{"script", "", "<script src=a.js></script>", `<script nonce="N0nce" src=a.js></script>`},
		{"bare script", "", "<script>x()</script>", `<script nonce="N0nce">x()</script>`},
		{"upper case", "", "<SCRIPT>x()</SCRIPT>", `<SCRIPT nonce="N0nce">x()</SCRIPT>`},
		{
			"style and link", "", "<style>a{}</style><link rel=icon href=f.svg/>",
			`<style nonce="N0nce">a{}</style><link nonce="N0nce" rel=icon href=f.svg/>`,
		},
		{"similar names", "", "<scripts><linkx><styles>", "<scripts><linkx><styles>"},
		{"closing tags", "", "</script></style>", "</script></style>"},
		{
			"tag inside script text", "", `<script>document.write("<script>")</script>`,
			`<script nonce="N0nce">document.write("<script>")</script>`,
		},
		{"tag inside style text", "", "<style>/* <link> */</style>", `<style nonce="N0nce">/* <link> */</style>`},
		{"tag inside title", "", "<title><script></title><script>", `<title><script></title><script nonce="N0nce">`},
		{"tag inside textarea", "", "<textarea><style></textarea>", "<textarea><style></textarea>"},
		{"comment", "", "<!-- <script> --><script>", `<!-- <script> --><script nonce="N0nce">`},
		{"empty comment", "", "<!--><script>-->", "<!--><script nonce=\"N0nce\">-->"},
		{"dash empty comment", "", "<!---><script>-->", "<!---><script nonce=\"N0nce\">-->"},
		{"script end needs boundary", "", "<script>var s='</scripts><script>'</script><script>", "<script nonce=\"N0nce\">var s='</scripts><script>'</script><script nonce=\"N0nce\">"},
		{"style end needs boundary", "", "<style>a{}/*</styled><link>*/</style><link>", "<style nonce=\"N0nce\">a{}/*</styled><link>*/</style><link nonce=\"N0nce\">"},
		{"end tag with space", "", "<script>x</script ><script>", "<script nonce=\"N0nce\">x</script ><script nonce=\"N0nce\">"},
		{"xmp", "", "<xmp><script></xmp><script>", "<xmp><script></xmp><script nonce=\"N0nce\">"},
		{"iframe", "", "<iframe><link></iframe><link>", "<iframe><link></iframe><link nonce=\"N0nce\">"},
		{"noembed and noframes", "", "<noembed><style></noembed><noframes><style></noframes><style>", "<noembed><style></noembed><noframes><style></noframes><style nonce=\"N0nce\">"},
		{"plaintext", "", "<plaintext><script>", "<plaintext><script>"},
		{"noscript is markup", "", "<noscript><style></noscript>", "<noscript><style nonce=\"N0nce\"></noscript>"},
		{"unclosed comment", "", "<!-- <script>", "<!-- <script>"},
		{"unclosed script", "", "<script>x<link>", `<script nonce="N0nce">x<link>`},
		{"quoted greater-than", "", `<link title="a>b"><script>`, `<link nonce="N0nce" title="a>b"><script nonce="N0nce">`},
		{"single quotes", "", `<link title='a>b'>`, `<link nonce="N0nce" title='a>b'>`},
		{"unterminated quote", "", `<link title="a><script>`, `<link nonce="N0nce" title="a><script>`},
		{"name at end", "", "<script", "<script"},
		{"lone angle", "", "a < b <1 <", "a < b <1 <"},
		{
			"meta in head", "m", "<html><head lang=en><script></script></head>",
			`<html><head lang=en><meta name="m" content="N0nce"><script nonce="N0nce"></script></head>`,
		},
		{"meta in upper-case head", "m", "<HEAD><title>t</title>", `<HEAD><meta name="m" content="N0nce"><title>t</title>`},
		{
			"meta without head", "m", "<!doctype html><link rel=x><script>",
			`<!doctype html><meta name="m" content="N0nce"><link nonce="N0nce" rel=x><script nonce="N0nce">`,
		},
		{"meta without tags", "m", "<p>x</p>", `<p>x</p><meta name="m" content="N0nce">`},
		{"header is not head", "m", "<header><script>", `<header><meta name="m" content="N0nce"><script nonce="N0nce">`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := string(parseShell([]byte(tt.in), tt.meta).render(n)); got != tt.want {
				t.Errorf("render\n got %s\nwant %s", got, tt.want)
			}
		})
	}
}

func FuzzParseShell(f *testing.F) {
	for _, s := range []string{"", "<script>", "<head><link rel=stylesheet>", "<!--<style>-->", "<title>\"<", "<a b='>'>", "<!--><script>-->", "<!---><link>", "<script></scripts><style>", "<xmp><script>", "<plaintext><link>"} {
		f.Add(s, "m")
	}
	f.Fuzz(func(t *testing.T, doc, meta string) {
		const nonce = "Zz09"
		if strings.Contains(doc, nonce) {
			t.Skip()
		}
		if strings.ContainsFunc(meta, func(r rune) bool { return !isNameChar(r) }) {
			meta = ""
		}
		out := string(parseShell([]byte(doc), meta).render(nonce))
		// Removing what was inserted gives the original back.
		back := strings.ReplaceAll(out, ` nonce="`+nonce+`"`, "")
		if meta != "" {
			tag := `<meta name="` + meta + `" content="` + nonce + `">`
			if strings.Count(back, tag) != 1 {
				t.Fatalf("meta tag not inserted once: %q", out)
			}
			back = strings.Replace(back, tag, "", 1)
		}
		if back != doc {
			t.Fatalf("render changed the document beyond insertions:\n in %q\nout %q", doc, out)
		}
	})
}
